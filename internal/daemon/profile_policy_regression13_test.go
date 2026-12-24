package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL109RawSuffixPrecedenceAndProtectedRulesRegression13(t *testing.T) {
	for _, related := range []bool{false, true} {
		name := "no-profile-selectors"
		if related {
			name = "unrelated-profile"
		}
		t.Run(name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["xray_routes"] = map[string]any{
					"example.org": "direct", "bank.example.org": "proxy",
					"api.telegram.org": "direct", "speed.cloudflare.com": "direct",
				}
				if related {
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
						map[string]any{"domains": []any{"work.example"}, "path": "vpn"},
					}}}
					st.Data["routing_active"] = "p"
				}
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			if got := builtFirstRuleOutbound(t, built.Config, "bank.example.org"); got != "proxy" {
				t.Fatalf("engine child route=%q want proxy rules=%+v", got, rules)
			}
			if got := builtFirstRuleOutbound(t, built.Config, "example.org"); got != "direct" {
				t.Fatalf("engine parent route=%q want direct rules=%+v", got, rules)
			}
			if got := builtFirstRuleOutbound(t, built.Config, "api.telegram.org"); got != "proxy" {
				t.Fatalf("protected Telegram API route=%q want proxy", got)
			}
			if got := builtFirstRuleOutbound(t, built.Config, config.VerifyHost); got != "proxy" {
				t.Fatalf("protected verify route=%q want proxy", got)
			}
			var apiIdx, verifyIdx, rawIdx = -1, -1, -1
			for i, r := range rules {
				raw, _ := json.Marshal(r)
				line := string(raw)
				if apiIdx < 0 && strings.Contains(line, "api.telegram.org") && strings.Contains(line, `"outboundTag":"proxy"`) {
					apiIdx = i
				}
				if verifyIdx < 0 && strings.Contains(line, config.VerifyHost) && strings.Contains(line, `"outboundTag":"proxy"`) {
					verifyIdx = i
				}
				if rawIdx < 0 && strings.Contains(line, "example.org") {
					rawIdx = i
				}
			}
			if apiIdx < 0 || verifyIdx < 0 || rawIdx < 0 || apiIdx > rawIdx || verifyIdx > rawIdx {
				t.Fatalf("protected rules not ahead of raw: api=%d verify=%d raw=%d rules=%+v", apiIdx, verifyIdx, rawIdx, rules)
			}
			hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
			if !hp.routeAllowed("bank.example.org", true) || hp.routeAllowed("bank.example.org", false) {
				t.Fatalf("health child route mismatch")
			}
			if !hp.routeAllowed("example.org", false) || hp.routeAllowed("example.org", true) {
				t.Fatalf("health parent route mismatch")
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			for host, want := range map[string]string{"bank.example.org": "proxy", "example.org": "direct"} {
				if p, _, _ := a.PlanFlow(1, host+":443", false); p != want {
					t.Fatalf("PlanFlow %s=%q want %s", host, p, want)
				}
				out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
				if perr != nil {
					t.Fatal(perr)
				}
				if out["route"] != want {
					t.Fatalf("explain %s=%v want %s out=%v", host, out["route"], want, out)
				}
			}
		})
	}
}

func TestPOL110ComparisonPermissionsGateSamplingAndUDPRegression13(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	var dns atomic.Int64
	qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		dns.Add(1)
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	auto, err := automation.Defaults().ApplyPatch(map[string]any{
		"pool":      map[string]any{"allow": []any{"backup"}, "max_ready": 2},
		"overrides": map[string]any{"ask_before_switch": false, "active_checks": "off"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["selection_mode"] = "auto"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "backup", "name": "backup", "endpoint": "external:backup-alias", "protocols": []any{"tcp", "udp"}, "udp": true},
		}}
		st.Data[settingQualityProfile] = p1Profile(0)
		st.Data[settingQualityUDPTarget] = "quality.example:3478"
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
		t.Fatal("session not created")
	}
	a.clock = clk.now
	a.qualityNoLoop = true
	a.Counts = func() (int64, int64) { return 0, 0 }
	a.Ready()
	defer a.Retire()
	exits, _ := a.AlternateExits()
	var configured []AlternateExit
	for _, x := range exits {
		if x.ID == "backup" {
			x.Tag = "alt-backup"
			configured = append(configured, x)
		}
	}
	if len(configured) != 1 {
		t.Fatalf("backup exit not exposed: %+v", exits)
	}
	var dials atomic.Int64
	dial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
		dials.Add(1)
		return nil, context.Canceled
	}
	a.ConfigureExitsWithUDP(configured, dial, dial)
	if p, allowed, reason := a.PlanFlow(1, "auto.example:443", false); p != "alt-backup" || len(allowed) == 0 || allowed[0] != "alt-backup" || reason != "policy_primary" {
		t.Fatalf("node:backup unavailable with active_checks off: %s %v %s", p, allowed, reason)
	}
	a.Flows = func() []ConnectionInfo {
		return []ConnectionInfo{{FlowID: 7, Epoch: a.Epoch(), UDP: true, Target: "game.example:3478", Upstream: "proxy", RX: 100, TX: 100}}
	}
	a.sampleQualityFlows(clk.now())
	k, ok := a.qualityKey("game.example:3478", "proxy", true)
	if !ok {
		t.Fatal("key")
	}
	a.compareUDPExits(context.Background(), k, false)
	if dns.Load() != 0 || dials.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
		t.Fatalf("comparison disabled but activity happened: dns=%d dials=%d budget=%d", dns.Load(), dials.Load(), s.qualityTestManager().budget.Used())
	}
}

func TestPOL111ExplicitNodeExclusionRealRegression13(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 128<<10))
	})
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false}
		st.Data["selection_mode"] = "auto"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "explicit": true, "protocols": []any{"tcp", "udp"}, "udp": true},
			map[string]any{"id": "C", "name": "C", "endpoint": "external:alias-c", "protocols": []any{"tcp", "udp"}, "udp": true},
		}}
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
		st.Data[settingQualityProfile] = p1Profile(1e8)
		st.Data[settingQualityUDPTarget] = startP1Responder(t, udpresponder.Policy{})
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"node:B", "vpn"}},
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
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("session not created")
	}
	a.clock = clk.now
	a.qualityNoLoop = true
	a.Counts = func() (int64, int64) { return 0, 0 }
	a.Ready()
	defer a.Retire()
	// Requested node:B may use the explicit catalog node in its strategy.
	exits, _ := a.AlternateExits()
	byID := map[string]AlternateExit{}
	for _, x := range exits {
		byID[x.ID] = x
	}
	if _, ok := byID["B"]; !ok {
		t.Fatalf("requested explicit node not exposed: %+v", exits)
	}
	byID["B"] = AlternateExit{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}
	byID["C"] = AlternateExit{ID: "C", Alias: "alias-c", Tag: "alt-c", Protocols: []string{"tcp", "udp"}}
	a.ConfigureExitsWithUDP([]AlternateExit{byID["B"], byID["C"]}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	})
	if p, _, reason := a.PlanFlow(1, "auto.example:443", false); p != "alt-b" || reason != "policy_primary" {
		t.Fatalf("explicit node strategy unavailable: %s %s", p, reason)
	}
	// General comparison must not dial explicit B, and legacy auto selection
	// cannot pick it.
	d := &p1UDPDial{tcpDelay: map[string]time.Duration{"proxy": 150 * time.Millisecond}}
	a.ConfigureExits([]AlternateExit{byID["B"], byID["C"]}, d.dial)
	k, _ := a.qualityKey("general.example:443", "proxy", false)
	for i := 0; i < 3; i++ {
		a.compareExitsMode(context.Background(), k, i == 2)
		clk.set(clk.now().Add(2 * time.Second))
	}
	if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-b" }); n != 0 {
		t.Fatalf("explicit B received %d general dials", n)
	}
	if a.selectedExit("general.example:443", false) == "alt-b" {
		t.Fatal("explicit B won legacy auto flow")
	}
}

func TestPOL111ExplicitExcludedFromGeneralAlternatesRegression13(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["selection_mode"] = "auto"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "external:alias-a"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "explicit": true},
			map[string]any{"id": "C", "name": "C", "endpoint": "external:alias-c"},
		}}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{autoRule("auto.example")}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("session not created")
	}
	exits, _ := a.AlternateExits()
	for _, x := range exits {
		if x.ID == "B" {
			t.Fatalf("explicit B entered general alternate pool: %+v", exits)
		}
	}
	if len(exits) != 1 || exits[0].ID != "C" {
		t.Fatalf("general alternates=%+v want [C]", exits)
	}
}

func TestPOL112RequestedPolicyNodesAllocatedBeforeGeneralAndSkipIneligibleRegression13(t *testing.T) {
	for _, order := range []string{"B-C", "C-B"} {
		for _, expired := range []bool{false, true} {
			name := order
			if expired {
				name += "-expired-requested"
			}
			t.Run(name, func(t *testing.T) {
				catalog := []any{
					map[string]any{"id": "A", "name": "A", "endpoint": "external:alias-a"},
					map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b"},
					map[string]any{"id": "C", "name": "C", "endpoint": "external:alias-c"},
				}
				if order == "C-B" {
					catalog[1], catalog[2] = catalog[2], catalog[1]
				}
				if expired {
					for _, item := range catalog {
						node := item.(map[string]any)
						if node["id"] == "C" {
							node["package_expires_at"] = "2000-01-01T00:00:00Z"
						}
					}
				}
				s, err := NewServer(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.Save(func(st *storage.State) {
					st.Data["automation"] = degradeSwitchAuto(t).ToMap()
					st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
					st.Data["selection_mode"] = "auto"
					st.Data["catalog"] = map[string]any{"rev": 1, "nodes": catalog}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
						"policy": map[string]any{"strategies": []any{"node:C", "vpn"}},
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
					t.Fatal("session not created")
				}
				a.clock = clk.now
				a.qualityNoLoop = true
				a.Counts = func() (int64, int64) { return 0, 0 }
				a.Ready()
				defer a.Retire()
				exits, limit := a.AlternateExits()
				if limit != 1 {
					t.Fatalf("limit=%d want 1", limit)
				}
				want := "C"
				if expired {
					want = "B"
				}
				if len(exits) == 0 || exits[0].ID != want {
					t.Fatalf("alternate order=%+v want first %s", exits, want)
				}
				var configured []AlternateExit
				for _, x := range exits {
					if len(configured) >= limit {
						break
					}
					x.Tag = "alt-" + x.ID
					configured = append(configured, x)
				}
				a.ConfigureExits(configured, func(ctx context.Context, tag, addr string) (net.Conn, error) {
					return nil, context.Canceled
				})
				p, allowed, _ := a.PlanFlow(1, "auto.example:443", false)
				wantPath := "alt-C"
				if expired {
					wantPath = "proxy"
				}
				if p != wantPath {
					t.Fatalf("PlanFlow primary=%q want %q allowed=%v exits=%+v", p, wantPath, allowed, exits)
				}
				if !expired && (len(allowed) == 0 || allowed[0] != "alt-C") {
					t.Fatalf("requested node not selected: %v", allowed)
				}
			})
		}
	}
}

func TestPOL113LiveAutomationPatchGrantsRevokesNodeExitRegression13(t *testing.T) {
	cases := []struct {
		name string
		auto automation.Settings
	}{
		{"default-ask-true", automation.Defaults()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = tc.auto.ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["selection_mode"] = "auto"
				st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
					map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
					map[string]any{"id": "backup", "name": "backup", "endpoint": "external:backup-alias", "protocols": []any{"tcp"}},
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
				t.Fatal("session not created")
			}
			a.clock = clk.now
			a.qualityNoLoop = true
			a.Counts = func() (int64, int64) { return 0, 0 }
			a.Ready()
			defer a.Retire()
			// Requested node is preloaded even before the live grant, but the
			// strategy stays disabled until ask_before_switch is cleared.
			exits, _ := a.AlternateExits()
			var configured []AlternateExit
			for _, x := range exits {
				if x.ID == "backup" {
					x.Tag = "alt-backup"
					configured = append(configured, x)
				}
			}
			if len(configured) != 1 {
				t.Fatalf("requested node not preloaded for live patch: %+v", exits)
			}
			a.ConfigureExits(configured, func(ctx context.Context, tag, addr string) (net.Conn, error) {
				return nil, context.Canceled
			})
			if p, allowed, reason := a.PlanFlow(1, "auto.example:443", false); p != "proxy" || len(allowed) != 1 || reason != "policy_failover" {
				t.Fatalf("ask_before_switch=true did not gate node: %s %v %s", p, allowed, reason)
			}
			epoch := a.Epoch()
			rev := st.Revision
			if _, perr := patchSettings(t, s, "pol113-off", rev, map[string]any{
				"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false}},
			}); perr != nil {
				t.Fatal(perr)
			}
			if p, allowed, reason := a.PlanFlow(2, "auto.example:443", false); p != "alt-backup" || len(allowed) == 0 || allowed[0] != "alt-backup" || reason != "policy_primary" {
				t.Fatalf("live grant did not enable node: %s %v %s", p, allowed, reason)
			}
			if a.Epoch() != epoch {
				t.Fatal("live patch restarted session epoch")
			}
			st, _ = s.store.Load()
			if _, perr := patchSettings(t, s, "pol113-on", st.Revision, map[string]any{
				"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": true}},
			}); perr != nil {
				t.Fatal(perr)
			}
			if p, allowed, _ := a.PlanFlow(3, "auto.example:443", false); p != "proxy" || len(allowed) != 1 {
				t.Fatalf("live revoke did not disable node: %s %v", p, allowed)
			}
		})
	}

	t.Run("pool-limit-blocks-node", func(t *testing.T) {
		auto, err := automation.Defaults().ApplyPatch(map[string]any{
			"pool":      map[string]any{"allow": []any{"backup"}, "max_ready": 1},
			"overrides": map[string]any{"ask_before_switch": false},
		})
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = auto.ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["selection_mode"] = "auto"
			st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
				map[string]any{"id": "backup", "name": "backup", "endpoint": "external:backup-alias"},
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
		a := s.newAdaptive(st, "A", in)
		if a == nil {
			t.Fatal("session not created")
		}
		a.clock = newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()).now
		a.qualityNoLoop = true
		a.Counts = func() (int64, int64) { return 0, 0 }
		a.Ready()
		defer a.Retire()
		if exits, limit := a.AlternateExits(); len(exits) != 0 || limit != 0 {
			t.Fatalf("max_ready=1 exposed alternates exits=%+v limit=%d", exits, limit)
		}
	})
}

func TestPOL114DocumentedPolicyExampleEnablesBackupNodeRegression13(t *testing.T) {
	raw, err := os.ReadFile("../../docs/routing-profiles.md")
	if err != nil {
		t.Skip("docs/routing-profiles.md unavailable:", err)
	}
	text := string(raw)
	start := strings.Index(text, `"operation_id": "policy-default-1"`)
	if start < 0 {
		t.Fatal("documented first policy example missing")
	}
	open := strings.LastIndex(text[:start], "```json")
	close := strings.Index(text[start:], "```")
	if open < 0 || close < 0 {
		t.Fatal("documented example code block malformed")
	}
	blockStart := open + len("```json")
	blockEnd := start + close
	var doc map[string]any
	if err := json.Unmarshal([]byte(text[blockStart:blockEnd]), &doc); err != nil {
		t.Fatalf("documented patch is not valid JSON: %v", err)
	}
	patch, _ := doc["patch"].(map[string]any)
	if patch == nil {
		t.Fatal("documented patch missing")
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, perr := patchSettings(t, s, "doc-pol114", 0, patch); perr != nil {
		t.Fatal(perr)
	}
	st, _ := s.store.Load()
	settings := routing.SettingsFrom(st.Data)
	if v := automation.FromLegacy(st.Data).Effective()[automation.SwitchAskBeforeSwitch].Effective; v != false {
		t.Fatalf("documented patch did not clear ask_before_switch: %v (%v)", v, settings)
	}
	// A configured backup exit outside the catalog is enough for explain to
	// observe that the declared node:backup strategy is not selection-disabled.
	a := buildPolicySession(t, s, newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()), nil)
	defer a.Retire()
	a.ConfigureExits([]AlternateExit{{ID: "backup", Tag: "alt-backup", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	})
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "unknown-doc.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if view == nil {
		t.Fatalf("explain missing policy: %v", out)
	}
	if skippedReason(view, "node:backup") == "node_selection_disabled" {
		t.Fatalf("documented example still disables node:backup: %v", out)
	}
	if p, allowed, reason := a.PlanFlow(1, "auto.unknown.example:443", false); p != "direct" || len(allowed) == 0 || reason != "policy_primary" {
		t.Fatalf("documented policy primary mismatch: %s %v %s", p, allowed, reason)
	}
}

func TestPOL107StaticRawOverrideReasonConsistentRegression13(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategies []string
		raw        string
		rulePolicy bool
	}{
		{"profile-vpn-direct-raw-direct", []string{"vpn", "direct"}, "direct", false},
		{"profile-direct-vpn-raw-proxy", []string{"direct", "vpn"}, "proxy", false},
		{"rule-vpn-direct-raw-direct", []string{"vpn", "direct"}, "direct", true},
		{"rule-direct-vpn-raw-proxy", []string{"direct", "vpn"}, "proxy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["xray_routes"] = map[string]any{"auto.example": tc.raw}
				rule := autoRule("auto.example")
				profile := map[string]any{"rules": []any{rule}}
				if tc.rulePolicy {
					rule["policy"] = map[string]any{"strategies": toAnySlice(tc.strategies)}
				} else {
					profile["policy"] = map[string]any{"strategies": toAnySlice(tc.strategies)}
				}
				st.Data["routing_profiles"] = map[string]any{"p": profile}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			primary, allowed, reason := a.PlanFlow(1, "auto.example:443", false)
			if primary != tc.raw || len(allowed) != 1 || allowed[0] != tc.raw {
				t.Fatalf("PlanFlow=%q/%v want raw %q", primary, allowed, tc.raw)
			}
			if reason == "policy_primary" {
				t.Fatalf("raw override claimed policy_primary: %q", reason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "auto.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != tc.raw || out["reason"] != reason {
				t.Fatalf("explain route=%v reason=%v want %q/%q out=%v", out["route"], out["reason"], tc.raw, reason, out)
			}
			if !reflect.DeepEqual(out["allowed"], []string{tc.raw}) {
				t.Fatalf("explain allowed=%#v want [%s] out=%#v", out["allowed"], tc.raw, out)
			}
		})
	}
}

func toAnySlice(items []string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}
