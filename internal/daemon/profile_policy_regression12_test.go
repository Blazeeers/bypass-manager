package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL105InheritedGameProcessRawRestrictionRegression12(t *testing.T) {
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
				st.Data["xray_routes"] = map[string]any{"play.example": "proxy"}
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
			rawIdx, selectorIdx := -1, -1
			for i, r := range in.ProfileRoutes {
				if r.Target == "play.example" && r.Raw {
					rawIdx = i
					if r.Path != "proxy" {
						t.Fatalf("raw route=%+v want proxy", r)
					}
				}
				if r.GamePort == 24900 || r.Process == "game.exe" {
					selectorIdx = i
					if r.Path != "direct" {
						t.Fatalf("selector route=%+v want direct", r)
					}
				}
			}
			if rawIdx < 0 || selectorIdx < 0 || rawIdx > selectorIdx {
				t.Fatalf("raw=%d selector=%d routes=%+v", rawIdx, selectorIdx, in.ProfileRoutes)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			xrayRaw, xraySelector := -1, -1
			for i, r := range rules {
				raw, _ := json.Marshal(r)
				line := string(raw)
				if xrayRaw < 0 && strings.Contains(line, "play.example") && strings.Contains(line, `"outboundTag":"proxy"`) {
					xrayRaw = i
				}
				if xraySelector < 0 {
					if selector == "game" && strings.Contains(line, "game-24900") {
						xraySelector = i
					}
					if selector == "process" && strings.Contains(line, "game.exe") {
						xraySelector = i
					}
				}
			}
			if xrayRaw < 0 || xraySelector < 0 || xrayRaw > xraySelector {
				t.Fatalf("xray raw=%d selector=%d rules=%+v", xrayRaw, xraySelector, rules)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			ctx := map[string]any{"port": json.Number("443"), "transport": "tcp"}
			if selector == "game" {
				ctx["game_port"] = json.Number("24900")
			} else {
				ctx["process"] = "game.exe"
			}
			play := map[string]any{"host": "play.example"}
			for k, v := range ctx {
				play[k] = v
			}
			out, perr := s.dispatch("reachability.explain", play)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" {
				t.Fatalf("play selector explain=%v want proxy", out)
			}
			unrelated := map[string]any{"host": "unrelated.example"}
			for k, v := range ctx {
				unrelated[k] = v
			}
			out, perr = s.dispatch("reachability.explain", unrelated)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "direct" {
				t.Fatalf("unrelated selector explain=%v want direct", out)
			}
		})
	}
}

func TestPOL106HealthCycleFailsClosedOnLoadErrorRegression12(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{autoRule("www.youtube.com")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.store.Path(), []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	prober := &fakeHealthProber{}
	s.SetHealthProber(prober)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}, {"probe": "zapret"}})
	prober.mu.Lock()
	defer prober.mu.Unlock()
	if len(prober.items) != 0 {
		t.Fatalf("load failure passed network items to prober: %v", prober.items)
	}
	for _, id := range prober.items {
		if id == "youtube" {
			t.Fatal("load failure allowed YouTube network probe")
		}
	}
}

func TestPOL108ProductionSessionWiresPolicyNodeWithoutComparisonGatesRegression12(t *testing.T) {
	cases := []struct {
		name  string
		patch map[string]any
	}{
		{"active_checks_off", map[string]any{"overrides": map[string]any{"ask_before_switch": false, "active_checks": "off"}}},
		{"passive_false", map[string]any{"overrides": map[string]any{"ask_before_switch": false, "passive": false}}},
		{"goodput_false", map[string]any{"overrides": map[string]any{"ask_before_switch": false, "goodput": false}}},
		{"passive_budget", map[string]any{"budget": "passive", "overrides": map[string]any{"ask_before_switch": false}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			auto, err := automation.Defaults().ApplyPatch(map[string]any{
				"pool": map[string]any{"allow": []any{"backup"}, "max_ready": 2},
			})
			if err != nil {
				t.Fatal(err)
			}
			auto, err = auto.ApplyPatch(tc.patch)
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["selection_mode"] = "auto"
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
					map[string]any{"id": "A", "name": "A", "endpoint": "external:alias-a", "protocols": []any{"tcp"}},
					map[string]any{"id": "backup", "name": "backup", "endpoint": "external:backup-alias", "protocols": []any{"tcp", "udp"}, "udp": true},
				}}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"node:backup", "vpn"}},
					"rules":  []any{autoRule("auto.example")},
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
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := s.newAdaptive(st, "A", in)
			if a == nil {
				t.Fatal("adaptive session not created")
			}
			a.clock = clk.now
			a.qualityNoLoop = true
			a.Counts = func() (int64, int64) { return 0, 0 }
			a.Ready()
			defer a.Retire()
			exits, _ := a.AlternateExits()
			found := false
			var configured []AlternateExit
			for _, x := range exits {
				if x.ID != "backup" {
					continue
				}
				found = true
				if x.Alias != "backup-alias" {
					t.Fatalf("backup alias=%q want backup-alias", x.Alias)
				}
				x.Tag = "alt-backup"
				configured = append(configured, x)
			}
			if !found {
				t.Fatalf("initAlternates did not expose policy node backup: %+v", exits)
			}
			dial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
				return nil, context.Canceled
			}
			a.ConfigureExitsWithUDP(configured, dial, dial)
			primary, allowed, reason := a.PlanFlow(1, "auto.example:443", false)
			if primary != "alt-backup" || len(allowed) == 0 || allowed[0] != "alt-backup" || reason != "policy_primary" {
				t.Fatalf("PlanFlow primary=%q allowed=%v reason=%q, want alt-backup/policy_primary", primary, allowed, reason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "auto.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			view, _ := out["effective_policy"].(map[string]any)
			if out["route"] != "alt-backup" || skippedReason(view, "node:backup") == "node_unavailable" {
				t.Fatalf("explain reported node backup unavailable: %v", out)
			}
		})
	}
}

func TestPOL96StaticExplainUsesWinningGameSelectorPolicyRegression12(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{
				"domains": []any{"game.example"}, "game_port": 24900, "path": "auto",
				"policy": map[string]any{"strategies": []any{"direct"}},
			},
			map[string]any{
				"domains": []any{"host.example"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"vpn"}},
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
	gameIdx, hostIdx := -1, -1
	for i, r := range in.ProfileRoutes {
		if r.GamePort == 24900 {
			gameIdx = i
			if r.Path != "direct" {
				t.Fatalf("engine game route=%+v want direct", r)
			}
		}
		if r.Target == "host.example" {
			hostIdx = i
		}
	}
	if gameIdx < 0 || hostIdx < 0 || gameIdx > hostIdx {
		t.Fatalf("engine order game=%d host=%d routes=%+v", gameIdx, hostIdx, in.ProfileRoutes)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "host.example", "port": json.Number("443"), "transport": "tcp", "game_port": json.Number("24900"),
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "direct" || out["reason"] != "policy_primary" {
		t.Fatalf("game-context explain route=%v reason=%v want direct/policy_primary out=%v", out["route"], out["reason"], out)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if !strings.Contains(jsonString(view), `"direct"`) || strings.Contains(jsonString(view), `"vpn"`) {
		t.Fatalf("game-context explain inherited unrelated VPN policy: %v", out)
	}
	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "host.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_primary" {
		t.Fatalf("plain explain route=%v reason=%v want proxy/policy_primary out=%v", out["route"], out["reason"], out)
	}
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestPOL107SplitTunnelStaticPolicyExplainSkippedRegression12(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_split"
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"node:missing"}},
			"rules":  []any{autoRule("auto.example")},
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
	if got := firstRoutePath(in.ProfileRoutes, "auto.example"); got != "block" {
		t.Fatalf("static engine route=%q want block routes=%+v", got, in.ProfileRoutes)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	if p, allowed, reason := a.PlanFlow(1, "auto.example:443", false); p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("split PlanFlow=%q/%v/%q want blocked/policy_exhausted", p, allowed, reason)
	}
	params := map[string]any{"host": "auto.example", "port": json.Number("443"), "transport": "tcp"}
	live, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	liveView, _ := live["effective_policy"].(map[string]any)
	if skippedReason(liveView, "node:missing") != "node_unavailable" {
		t.Fatalf("split explain skipped missing node reason: %v", live)
	}
	if live["route"] != "" || live["reason"] != "policy_exhausted" {
		t.Fatalf("split explain decision route=%v reason=%v", live["route"], live["reason"])
	}
	a.Retire()
	static, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	staticView, _ := static["effective_policy"].(map[string]any)
	if skippedReason(staticView, "node:missing") != "node_unavailable" {
		t.Fatalf("static explain skipped missing node reason: %v", static)
	}
	if live["route"] != static["route"] || live["reason"] != static["reason"] || !pol107JSONEqual(liveView["skipped"], staticView["skipped"]) {
		t.Fatalf("split and static explanations differ: live=%v static=%v", live, static)
	}
}

func pol107JSONEqual(a, b any) bool {
	rawA, _ := json.Marshal(a)
	rawB, _ := json.Marshal(b)
	return string(rawA) == string(rawB)
}
