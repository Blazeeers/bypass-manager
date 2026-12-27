package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func firstMatchingProfileRoute(routes []config.ProfileRoute, host string) (config.ProfileRoute, bool) {
	for _, route := range routes {
		if route.Process != "" || route.GamePort != 0 || route.Target == "" {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(route.Target, host); matched {
			return route, true
		}
	}
	return config.ProfileRoute{}, false
}

func TestPOL23LegacyOrderProbeAuthorizationMatchesEngineRegression11(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	vpnRule := map[string]any{"domains": []any{"deepseek.com"}, "path": "vpn"}
	directRule := map[string]any{"domains": []any{"api.deepseek.com"}, "path": "direct"}
	for _, tc := range []struct {
		name    string
		rules   []any
		want    string
		quality bool
	}{
		{"vpn-first", []any{vpnRule, directRule}, "proxy", false},
		{"direct-first", []any{directRule, vpnRule}, "direct", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			ts, tlsCfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Length", "8192")
				_, _ = w.Write(make([]byte, 8192))
			})
			parsed, err := url.Parse(ts.URL)
			if err != nil {
				t.Fatal(err)
			}
			targetURL := "https://api.deepseek.com:" + parsed.Port() + "/probe.bin"
			qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host != "api.deepseek.com" {
					return nil, &net.DNSError{Err: "unexpected", Name: host, IsNotFound: true}
				}
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			}
			auto := degradeSwitchAuto(t)
			s := qServer(t, "", ts, tlsCfg, auto, func(a *QualityTestAdapter) {
				a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
			}, targetURL)
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": tc.rules}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if got := firstRoutePath(in.ProfileRoutes, "api.deepseek.com"); got != tc.want {
				t.Fatalf("engine first route=%q want %s routes=%+v", got, tc.want, in.ProfileRoutes)
			}
			env := s.healthEnv()
			if env.ProbeDirectAllowed["deepseek"] != (tc.want == "direct") ||
				!env.ProbeProxyAllowed["deepseek"] {
				t.Fatalf("health env direct=%v proxy=%v for engine %s",
					env.ProbeDirectAllowed["deepseek"], env.ProbeProxyAllowed["deepseek"], tc.want)
			}
			out, perr := qStart(s, "op-pol23-"+tc.name, map[string]any{"bytes": json.Number("8192")})
			if !tc.quality {
				if perr == nil || qReasonCode(perr) != "path_forbidden" {
					t.Fatalf("quality test authorized VPN-only direct probe: %v", perr)
				}
				if hits.Load() != 0 {
					t.Fatalf("forbidden direct quality dial count=%d", hits.Load())
				}
			} else {
				if perr != nil {
					t.Fatalf("quality test denied declared direct rule: %v", perr)
				}
				final := qWait(t, s, "op-pol23-"+tc.name)
				if final["state"] != "done" || hits.Load() == 0 {
					t.Fatalf("declared direct quality result=%v hits=%d", final, hits.Load())
				}
			}
			_ = out
		})
	}
	t.Run("raw-promotion-preserves-legacy-order", testPOL23RawPromotionPreservesLegacySelectorOrder)
}

func testPOL23RawPromotionPreservesLegacySelectorOrder(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	var hits atomic.Int64
	ts, tlsCfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "8192")
		_, _ = w.Write(make([]byte, 8192))
	})
	parsed, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	targetURL := "https://api.deepseek.com:" + parsed.Port() + "/probe.bin"
	qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host != "api.deepseek.com" {
			return nil, &net.DNSError{Err: "unexpected", Name: host, IsNotFound: true}
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	auto := degradeSwitchAuto(t)
	s := qServer(t, "", ts, tlsCfg, auto, func(a *QualityTestAdapter) {
		a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	}, targetURL)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{"cdn.example.org": "proxy"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"deepseek.com"}, "path": "direct"},
			map[string]any{"domains": []any{"api.deepseek.com"}, "path": "vpn"},
			map[string]any{"domains": []any{"example.org"}, "path": "auto"},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(in.ProfileRoutes, "api.deepseek.com"); got != "direct" {
		t.Fatalf("raw promotion reordered unrelated legacy selectors: api route=%q routes=%+v", got, in.ProfileRoutes)
	}
	if got := firstRoutePath(in.ProfileRoutes, "cdn.example.org"); got != "proxy" {
		t.Fatalf("promoted raw override route=%q want proxy routes=%+v", got, in.ProfileRoutes)
	}
	env := s.healthEnv()
	if !env.ProbeDirectAllowed["deepseek"] {
		t.Fatalf("health denied direct although engine selects direct: %+v", env)
	}
	if _, perr := qStart(s, "op-pol23-raw-promotion", map[string]any{"bytes": json.Number("8192")}); perr != nil {
		t.Fatalf("quality test denied direct matching engine winner: %v", perr)
	}
	final := qWait(t, s, "op-pol23-raw-promotion")
	if final["state"] != "done" || hits.Load() != 1 {
		t.Fatalf("quality dial result=%v hits=%d, want one direct dial", final, hits.Load())
	}
}

func TestPOL65ForcedVPNProtectsAgainstAutoGameAndProcessRegression11(t *testing.T) {
	for _, selector := range []string{"game", "process"} {
		t.Run(selector, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rule := map[string]any{"path": "auto"}
			if selector == "game" {
				rule["game_port"] = 24900
			} else {
				rule["process"] = "game.exe"
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["youtube_via_vpn"] = true
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct"}},
					"rules":  []any{rule},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if got := firstRoutePath(in.ProfileRoutes, "www.youtube.com"); got != "proxy" {
				t.Fatalf("forced YouTube first route=%q want proxy routes=%+v", got, in.ProfileRoutes)
			}
			selectorIdx, forcedIdx := -1, -1
			for i, route := range in.ProfileRoutes {
				if route.GamePort == 24900 || route.Process == "game.exe" {
					selectorIdx = i
					if route.Path != "direct" {
						t.Fatalf("auto selector route=%+v want direct", route)
					}
				}
				if route.Target != "" && route.Forced && forcedIdx < 0 {
					forcedIdx = i
				}
			}
			if forcedIdx < 0 || selectorIdx < 0 || forcedIdx > selectorIdx {
				t.Fatalf("forced entries not before auto selector: forced=%d selector=%d routes=%+v", forcedIdx, selectorIdx, in.ProfileRoutes)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			youtubeRule, selectorRule := -1, -1
			for i, r := range rules {
				raw, _ := json.Marshal(r)
				line := string(raw)
				if youtubeRule < 0 && strings.Contains(line, "youtube.com") && strings.Contains(line, `"outboundTag":"proxy"`) {
					youtubeRule = i
				}
				if selectorRule < 0 {
					if selector == "game" && strings.Contains(line, "game-24900") {
						selectorRule = i
					}
					if selector == "process" && strings.Contains(line, "game.exe") {
						selectorRule = i
					}
				}
			}
			if youtubeRule < 0 || selectorRule < 0 || youtubeRule > selectorRule {
				t.Fatalf("xray forced rule=%d selector=%d rules=%+v", youtubeRule, selectorRule, rules)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			params := map[string]any{"host": "www.youtube.com", "port": json.Number("443"), "transport": "tcp"}
			unrelated := map[string]any{"host": "unrelated.example", "port": json.Number("443"), "transport": "tcp"}
			if selector == "game" {
				params["game_port"] = json.Number("24900")
				unrelated["game_port"] = json.Number("24900")
			} else {
				params["process"] = "game.exe"
				unrelated["process"] = "game.exe"
			}
			out, perr := s.dispatch("reachability.explain", params)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" {
				t.Fatalf("forced YouTube explain=%v want proxy", out)
			}
			out, perr = s.dispatch("reachability.explain", unrelated)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "direct" {
				t.Fatalf("unrelated same-selector explain=%v want direct", out)
			}
		})
	}
}

func TestPOL90NestedConflictKeepsSiblingRawProxyRegression11(t *testing.T) {
	for _, mode := range []string{"off", "all_captured"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			reach := map[string]any{"mode": "off"}
			if mode == "all_captured" {
				reach = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = reach
				st.Data["xray_routes"] = map[string]any{"corp.example.org": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"example.org"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
					},
					map[string]any{
						"domains": []any{"chat.corp.example.org"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct"}},
					},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			chatIdx, rawIdx, broadIdx := -1, -1, -1
			for i, r := range in.ProfileRoutes {
				switch r.Target {
				case "chat.corp.example.org":
					chatIdx = i
				case "corp.example.org":
					if r.Raw {
						rawIdx = i
					}
				case "example.org":
					broadIdx = i
				}
			}
			if chatIdx < 0 || rawIdx < 0 || broadIdx < 0 || chatIdx > rawIdx || rawIdx > broadIdx {
				t.Fatalf("compiled order chat=%d raw=%d broad=%d routes=%+v", chatIdx, rawIdx, broadIdx, in.ProfileRoutes)
			}
			if got := firstRoutePath(in.ProfileRoutes, "mail.corp.example.org"); got != "proxy" {
				t.Fatalf("mail first route=%q want proxy routes=%+v", got, in.ProfileRoutes)
			}
			wantChat := "direct"
			if mode == "all_captured" {
				wantChat = "adaptive"
			}
			if got := firstRoutePath(in.ProfileRoutes, "chat.corp.example.org"); got != wantChat {
				t.Fatalf("chat first route=%q want %s routes=%+v", got, wantChat, in.ProfileRoutes)
			}
			hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
			if !hp.routeAllowed("chat.corp.example.org", false) || hp.routeAllowed("chat.corp.example.org", true) {
				t.Fatalf("chat probe permissions direct=%v proxy=%v",
					hp.routeAllowed("chat.corp.example.org", false), hp.routeAllowed("chat.corp.example.org", true))
			}
			if hp.routeAllowed("mail.corp.example.org", false) || !hp.routeAllowed("mail.corp.example.org", true) {
				t.Fatalf("mail probe permissions direct=%v proxy=%v",
					hp.routeAllowed("mail.corp.example.org", false), hp.routeAllowed("mail.corp.example.org", true))
			}
			if got := firstRoutePath(in.ProfileRoutes, "corp.example.org"); got != "proxy" {
				t.Fatalf("raw parent engine route=%q want proxy routes=%+v", got, in.ProfileRoutes)
			}
			if hp.routeAllowed("corp.example.org", false) || !hp.routeAllowed("corp.example.org", true) {
				t.Fatalf("raw parent probe permissions direct=%v proxy=%v",
					hp.routeAllowed("corp.example.org", false), hp.routeAllowed("corp.example.org", true))
			}
			if mode == "all_captured" {
				clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
				a := buildPolicySession(t, s, clk, nil)
				defer a.Retire()
				if p, _, reason := a.PlanFlow(1, "chat.corp.example.org:443", false); p != "direct" || reason != "policy_primary" {
					t.Fatalf("chat PlanFlow=%q/%q want direct/policy_primary", p, reason)
				}
				if p, _, reason := a.PlanFlow(2, "mail.corp.example.org:443", false); p != "proxy" || reason != "policy_forced" {
					t.Fatalf("mail PlanFlow=%q/%q want proxy/policy_forced", p, reason)
				}
			}
			for host, want := range map[string]string{
				"chat.corp.example.org": "direct",
				"mail.corp.example.org": "proxy",
			} {
				out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
				if perr != nil {
					t.Fatal(perr)
				}
				if out["route"] != want {
					t.Fatalf("explain %s route=%v want %s out=%v", host, out["route"], want, out)
				}
			}
		})
	}
	t.Run("raw-parent-direct-quality-blocked", testPOL90RawParentBlocksDirectQualityProbe)
}

func testPOL90RawParentBlocksDirectQualityProbe(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	for _, mode := range []string{"off", "all_captured"} {
		t.Run(mode, func(t *testing.T) {
			var hits atomic.Int64
			ts, tlsCfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Length", "8192")
				_, _ = w.Write(make([]byte, 8192))
			})
			parsed, err := url.Parse(ts.URL)
			if err != nil {
				t.Fatal(err)
			}
			targetURL := "https://api.deepseek.com:" + parsed.Port() + "/probe.bin"
			qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host != "api.deepseek.com" {
					return nil, &net.DNSError{Err: "unexpected", Name: host, IsNotFound: true}
				}
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			}
			auto := degradeSwitchAuto(t)
			s := qServer(t, "", ts, tlsCfg, auto, func(a *QualityTestAdapter) {
				a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
			}, targetURL)
			reach := map[string]any{"mode": "off"}
			if mode == "all_captured" {
				reach = map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false}
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["reachability"] = reach
				st.Data["xray_routes"] = map[string]any{"api.deepseek.com": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"deepseek.com"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
					},
					map[string]any{
						"domains": []any{"chat.api.deepseek.com"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct"}},
					},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
			if hp.routeAllowed("api.deepseek.com", false) || !hp.routeAllowed("api.deepseek.com", true) {
				t.Fatalf("raw parent probe permissions direct=%v proxy=%v",
					hp.routeAllowed("api.deepseek.com", false), hp.routeAllowed("api.deepseek.com", true))
			}
			if _, perr := qStart(s, "op-pol90-"+mode, map[string]any{"bytes": json.Number("8192")}); perr == nil || qReasonCode(perr) != "path_forbidden" {
				t.Fatalf("quality test authorized direct on raw parent: %v", perr)
			}
			if hits.Load() != 0 {
				t.Fatalf("direct quality dial count=%d want 0", hits.Load())
			}
		})
	}
}

func TestPOL64AutoGameAndProcessPolicyBeatsRawDirectRegression11(t *testing.T) {
	for _, selector := range []string{"game", "process"} {
		t.Run(selector, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rule := map[string]any{
				"path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}},
			}
			if selector == "game" {
				rule["game_port"] = 24900
			} else {
				rule["process"] = "game.exe"
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["xray_routes"] = map[string]any{"play.example": "direct"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{rule}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			params := map[string]any{"host": "play.example", "port": json.Number("443"), "transport": "tcp"}
			without := map[string]any{"host": "play.example", "port": json.Number("443"), "transport": "tcp"}
			if selector == "game" {
				params["game_port"] = json.Number("24900")
			} else {
				params["process"] = "game.exe"
			}
			out, perr := s.dispatch("reachability.explain", params)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" {
				t.Fatalf("selector-context explain=%v want proxy", out)
			}
			out, perr = s.dispatch("reachability.explain", without)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "direct" {
				t.Fatalf("plain-context explain=%v want direct raw route", out)
			}
			_ = in
		})
	}
}

func TestPOL91ManualInactivePolicyKeepsStaticOrderRegression11(t *testing.T) {
	for _, order := range []string{"vpn-first", "direct-first"} {
		t.Run(order, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			vpn := map[string]any{"domains": []any{"example.org"}, "path": "vpn"}
			direct := map[string]any{"domains": []any{"public.example.org"}, "path": "direct"}
			rules := []any{vpn, direct}
			want := "proxy"
			if order == "direct-first" {
				rules = []any{direct, vpn}
				want = "direct"
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = map[string]any{"preset": "manual", "default_path": "direct", "reset_overrides": true}
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": rules}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			build := func() []config.ProfileRoute {
				t.Helper()
				st, _ := s.store.Load()
				in, err := s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
				return in.ProfileRoutes
			}
			before := build()
			if got := firstRoutePath(before, "public.example.org"); got != want {
				t.Fatalf("before policy first route=%q want %s routes=%+v", got, want, before)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct"}},
					"rules":  rules,
				}}
			}); err != nil {
				t.Fatal(err)
			}
			after := build()
			if got := firstRoutePath(after, "public.example.org"); got != want {
				t.Fatalf("after inactive policy first route=%q want %s routes=%+v", got, want, after)
			}
		})
	}
}

func TestPOL98NamedServerPreservedThroughCompatibleRawOverrideRegression11(t *testing.T) {
	cases := []struct {
		name       string
		rawDomain  string
		ruleDomain string
	}{
		{"exact", "corp.example.org", "corp.example.org"},
		{"parent", "corp.example.org", "secure.corp.example.org"},
	}
	for _, mode := range []string{"off", "all_captured"} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				s, err := NewServer(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				reach := map[string]any{"mode": "off"}
				if mode == "all_captured" {
					reach = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				}
				if _, err := s.store.Save(func(st *storage.State) {
					st.Data["automation"] = degradeSwitchAuto(t).ToMap()
					st.Data["reachability"] = reach
					st.Data["xray_routes"] = map[string]any{tc.rawDomain: map[string]any{"route": "proxy", "server": "B"}}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
						map[string]any{
							"domains": []any{tc.ruleDomain}, "path": "auto",
							"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
						},
					}}}
					st.Data["routing_active"] = "p"
				}); err != nil {
					t.Fatal(err)
				}
				st, _ := s.store.Load()
				in, err := s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
				first, ok := firstMatchingProfileRoute(in.ProfileRoutes, tc.ruleDomain)
				if !ok {
					t.Fatalf("missing first route for %s: %+v", tc.ruleDomain, in.ProfileRoutes)
				}
				if first.Path != "proxy" || first.Server != "B" {
					t.Fatalf("first route=%+v want proxy server B routes=%+v", first, in.ProfileRoutes)
				}
			})
		}
	}
}

func TestPOL100LegacyCheckProbeDoesNotResolveDNSRegression11(t *testing.T) {
	oldLookup := adaptiveProbeLookupIP
	t.Cleanup(func() { adaptiveProbeLookupIP = oldLookup })
	var lookups atomic.Int64
	adaptiveProbeLookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		lookups.Add(1)
		return nil, errors.New("unexpected DNS lookup")
	}
	_, a, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}}, autoRule("no-dns.example")),
	})
	var checks atomic.Int64
	a.Check = func(ctx context.Context, h, p string) (bool, bool) {
		checks.Add(1)
		return true, true
	}
	key, err := a.key("no-dns.example:443", false)
	if err != nil {
		t.Fatal(err)
	}
	res := a.Probe(context.Background(), key, domainreach.PathDirect)
	if !res.OK || checks.Load() != 1 || lookups.Load() != 0 {
		t.Fatalf("legacy probe result=%+v checks=%d lookups=%d", res, checks.Load(), lookups.Load())
	}
}

func TestPOL101ExplicitFixedRuleBeatsForcedAutoChildRegression11(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["youtube_via_vpn"] = true
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"www.youtube.com"}, "path": "auto"},
			map[string]any{"domains": []any{"youtube.com"}, "path": "direct"},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(in.ProfileRoutes, "www.youtube.com"); got != "direct" {
		t.Fatalf("engine first route=%q want direct routes=%+v", got, in.ProfileRoutes)
	}
	explicitIdx, forcedIdx := -1, -1
	for i, route := range in.ProfileRoutes {
		if route.Target == "youtube.com" && !route.Forced && route.Path == "direct" {
			explicitIdx = i
		}
		if route.Forced {
			forcedIdx = i
		}
	}
	if explicitIdx < 0 || forcedIdx < 0 || explicitIdx > forcedIdx {
		t.Fatalf("explicit fixed rule not before forced child: explicit=%d forced=%d routes=%+v", explicitIdx, forcedIdx, in.ProfileRoutes)
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	if got := builtFirstRuleOutbound(t, built.Config, "www.youtube.com"); got != "direct" {
		t.Fatalf("generated engine outbound=%q want direct", got)
	}
	hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
	if !hp.routeAllowed("www.youtube.com", false) {
		t.Fatal("health denied direct for destination engine routes direct")
	}
}

func TestPOL99ManagedTGWSReadyConcurrentSnapshotRegression11(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	ad := tgwsproxy.New(nil, nil)
	ad.SetDetectOverride("managed")
	work1, work2 := t.TempDir(), t.TempDir()
	for _, dir := range []string{work1, work2} {
		if err := os.WriteFile(filepath.Join(dir, "ready"), []byte("ok\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ad.SetWorkDir(work1)
	ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": 1443})
	s.moduleRT.Register(ad)
	rt := s.moduleRT
	st := rt.state(tgwsproxy.ID)
	rt.mu.Lock()
	st.observed = ModRTRunning
	st.proc = &modulehost.Process{}
	rt.mu.Unlock()
	m, ok := s.tgwsController().(*managedTG)
	if !ok {
		t.Fatal("managed TGWS controller not wired")
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			_ = s.managedTGWSReady(m)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			rt.mu.Lock()
			st.proc = &modulehost.Process{}
			ad.SetWorkDir(work1)
			ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": 1443})
			ad.SetWorkDir(work2)
			ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": 1444})
			rt.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 400; i++ {
			ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": 1443})
			ad.SetWorkDir(work1)
			ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": 1445})
			ad.SetWorkDir(work2)
		}
	}()
	wg.Wait()
}

func TestPOL102SweepPreflightUsesBaselineURLHostRegression11(t *testing.T) {
	oldURL := sweepBaselineURL
	t.Cleanup(func() { sweepBaselineURL = oldURL })
	sweepBaselineURL = "http://127.0.0.1:18080/"
	for _, tc := range []struct {
		name        string
		blocked     string
		wantBlocked bool
	}{
		{"baseline-host-blocked", "127.0.0.1", true},
		{"old-literal-blocked", "ya.ru", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{tc.blocked}, "path": "block"},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			dpi := &fakeSweepDPI{strategies: []string{"fast"}}
			s.SetDPIController(dpi)
			rec := &sweepRecorder{}
			s.SetStreamProbe(rec)
			zeroSweepWait(t)
			_, perr := s.runZapretSweep(context.Background(), []string{"fast"}, &jobs.Job{ID: "pol102"})
			if tc.wantBlocked {
				if perr == nil {
					t.Fatal("sweep allowed when overridden baseline host is blocked")
				}
				if rec.baseline != 0 || len(dpi.trials) != 0 {
					t.Fatalf("blocked baseline still probed: rec=%+v trials=%v", rec, dpi.trials)
				}
				return
			}
			if perr != nil {
				t.Fatalf("sweep rejected when only old literal host is blocked: %v", perr)
			}
			if len(dpi.trials) != 1 {
				t.Fatalf("sweep trials=%v want one", dpi.trials)
			}
		})
	}
}
