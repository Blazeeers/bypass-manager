package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL75LegacyForcedVPNExceptionStaysPerDestination(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["youtube_via_vpn"] = true
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules": []any{
				map[string]any{"domains": []any{"ytimg.com"}, "path": "direct"},
				map[string]any{"domains": []any{"youtube.com"}, "path": "auto"},
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	env := s.healthEnv()
	if env.ProbeDirectAllowed["youtube"] {
		t.Fatalf("single ytimg.com exception opened direct YouTube probe: %+v", env)
	}
	if !env.ProbeProxyAllowed["youtube"] || !env.YouTubeViaProxy {
		t.Fatalf("forced YouTube not proxy-only: %+v", env)
	}
	if env.HostAllowed("www.youtube.com", false) {
		t.Fatal("HostAllowed permitted direct www.youtube.com despite forced VPN")
	}
	if !env.HostAllowed("ytimg.com", false) {
		t.Fatal("ytimg.com explicit direct exception was not effective")
	}
	rec := &policyHealthRecorder{}
	s.SetHealthProber(rec)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for i, env := range rec.envs {
		if len(rec.items) > i && slicesContains(rec.items[i], "youtube") && !env.YouTubeViaProxy {
			t.Fatalf("health attempted direct YouTube watch page: %+v", env)
		}
	}
}

func TestPOL77NoProfileRawRoutesKeepLegacyPlacement(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_mode"] = "blocked"
		st.Data["xray_routes"] = map[string]any{"telegram.org": "direct"}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if len(in.ProfileRoutes) != 0 {
		t.Fatalf("no-profile raw routes promoted into profile rules: %+v", in.ProfileRoutes)
	}
	if in.UserRoutes["telegram.org"] != "direct" {
		t.Fatalf("raw user route lost: %v", in.UserRoutes)
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
	apiProxy, telegramDirect := -1, -1
	for i, r := range rules {
		raw, _ := json.Marshal(r)
		line := string(raw)
		if apiProxy < 0 && strings.Contains(line, "api.telegram.org") && strings.Contains(line, `"outboundTag":"proxy"`) {
			apiProxy = i
		}
		if telegramDirect < 0 && strings.Contains(line, "domain:telegram.org") && strings.Contains(line, `"outboundTag":"direct"`) {
			telegramDirect = i
		}
	}
	if apiProxy < 0 || telegramDirect < 0 || apiProxy > telegramDirect {
		t.Fatalf("protected api.telegram.org proxy not before raw telegram.org direct: api=%d raw=%d rules=%+v", apiProxy, telegramDirect, rules)
	}
}

func TestPOL78TGWSProbePolicyNotWidened(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategies []any
		fallback   bool
		rawDirect  bool
		want       bool
	}{
		{"tgws-only", []any{"tgws"}, true, false, false},
		{"tgws-raw-direct", []any{"tgws"}, true, true, false},
		{"tgws-vpn-fallback-off", []any{"tgws", "vpn"}, false, false, false},
		{"tgws-vpn-fallback-on", []any{"tgws", "vpn"}, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := routingTestServer(t)
			auto := degradeSwitchAuto(t)
			if !tc.fallback {
				auto, _ = auto.ApplyPatch(map[string]any{"overrides": map[string]any{"fallback": false}})
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				if tc.rawDirect {
					st.Data["xray_routes"] = map[string]any{"api.telegram.org": "direct"}
				}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"rules": []any{map[string]any{
						"service": "telegram", "path": "tgws",
						"policy": map[string]any{"strategies": tc.strategies},
					}},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			rec := &policyHealthRecorder{}
			s.SetHealthProber(rec)
			s.runHealthCycle(context.Background(), []map[string]any{{"probe": "telegram"}})
			rec.mu.Lock()
			defer rec.mu.Unlock()
			scheduled := false
			for i, items := range rec.items {
				if slicesContains(items, "telegram") {
					scheduled = true
					if tc.want && !rec.envs[i].ProbeProxyAllowed["telegram"] {
						t.Fatalf("control did not permit proxy probe: %+v", rec.envs[i])
					}
				}
			}
			if scheduled != tc.want {
				t.Fatalf("telegram proxy scheduled=%v want %v: envs=%+v items=%v", scheduled, tc.want, rec.envs, rec.items)
			}
		})
	}
}

func TestPOL79RuleOnlyPolicyUnknownGateMatchesPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"block", "block"},
		{"proxy", "proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
				"default_path": tc.path,
				"overrides":    map[string]any{"unknown_destinations": "default_path"},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, a, _ := policySession(t, policyOpts{
				auto:  auto,
				reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: map[string]any{"rules": []any{
					map[string]any{"domains": []any{"known.example"}, "path": "auto", "policy": map[string]any{"strategies": []any{"direct"}}},
				}},
			})
			p, _, planReason := a.PlanFlow(1, "unknown.example:443", false)
			out, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if tc.path == "block" {
				if p != "" || planReason != "blocked" || out["route"] != "" || out["reason"] != "blocked" {
					t.Fatalf("block mismatch: plan=%q/%q explain=%v", p, planReason, out)
				}
			} else {
				if p != "proxy" || planReason != reasonDefaultPath || out["route"] != "proxy" || out["reason"] != reasonDefaultPath {
					t.Fatalf("proxy mismatch: plan=%q/%q explain=%v", p, planReason, out)
				}
			}
			if out["decision_source"] != "automation" {
				t.Fatalf("explain source mismatch: %v", out)
			}
		})
	}
}

func TestPOL81FullTunnelValidationAndCompileGuard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    map[string]any
		wantErr bool
	}{
		{
			name: "capture_tun_full_rejected",
			data: map[string]any{
				"capture_mode": "tun_full", "routing_active": "p",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
				}}},
			},
			wantErr: true,
		},
		{
			name: "existing_proxy_stale_tun_enabled_accepted",
			data: map[string]any{
				"capture_mode": "existing_proxy", "tun_enabled": true, "routing_active": "p",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
				}}},
			},
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := routing.ResolveProfiles(tc.data)
			if tc.wantErr && err == nil {
				t.Fatal("invalid full-tunnel direct profile accepted")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("valid existing-proxy direct profile rejected: %v", err)
			}
		})
	}
	sel := routing.Selection{Rules: []routing.ProfileRule{
		{Domains: []string{"direct.example"}, Path: "direct"},
		{Domains: []string{"zapret.example"}, Path: "zapret"},
		{Domains: []string{"vpn.example"}, Path: "vpn"},
		{Process: "game.exe", Path: "direct"},
	}}
	routes := sel.CompileWithOptions(routing.Layers{}, true, true, routing.CompileOptions{SelectPath: true})
	for _, r := range routes {
		if r.Path == "direct" {
			t.Fatalf("CompileWithOptions(full=true) emitted direct: %+v", r)
		}
	}
	// Effective capture mode is also used by buildRoutingInput.
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["capture_mode"] = "tun_full"
		st.Data["routing_active"] = "p"
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
		}}}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	if _, err := s.buildRoutingInput(st, initialRouting(st)); err == nil {
		t.Fatal("buildRoutingInput accepted direct rule in effective full tunnel")
	}
}
