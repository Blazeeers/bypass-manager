package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

type policyOpts struct {
	profile      map[string]any
	active       string
	auto         automation.Settings
	reach        map[string]any
	dpi          string
	tgws         string
	exits        []AlternateExit
	catalog      map[string]any
	nodes        []any
	qualityClock *fakeQualityClock
}

func policySession(t *testing.T, o policyOpts) (*Server, *AdaptiveSession, *fakeQualityClock) {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if o.reach == nil {
		o.reach = map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}
	}
	if o.auto.Preset == "" {
		o.auto = degradeSwitchAuto(t)
	}
	if o.active == "" {
		o.active = "p"
	}
	_, err = s.store.Save(func(st *storage.State) {
		st.Data["automation"] = o.auto.ToMap()
		st.Data["reachability"] = o.reach
		st.Data["routing_profiles"] = map[string]any{o.active: o.profile}
		st.Data["routing_active"] = o.active
		if o.catalog != nil {
			st.Data["routing_catalog"] = o.catalog
		}
		if o.nodes != nil {
			st.Data["catalog"] = map[string]any{"rev": 1, "nodes": o.nodes}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if o.dpi != "" {
		s.SetDPIController(&fakeDPI{observed: o.dpi})
	}
	if o.tgws != "" {
		s.SetTgwsController(fakeTgws{observed: o.tgws})
	}
	clk := o.qualityClock
	if clk == nil {
		clk = newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	}
	a := buildPolicySession(t, s, clk, o.exits)
	t.Cleanup(a.Retire)
	return s, a, clk
}

func buildPolicySession(t *testing.T, s *Server, clk *fakeQualityClock, exits []AlternateExit) *AdaptiveSession {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("adaptive session not created")
	}
	a.clock = clk.now
	a.qualityNoLoop = true
	if a.Counts == nil {
		a.Counts = func() (int64, int64) { return 0, 0 }
	}
	if len(exits) > 0 {
		a.ConfigureExits(exits, nil)
	}
	a.Ready()
	return a
}

func policyProfile(policy map[string]any, rules ...any) map[string]any {
	p := map[string]any{"rules": rules}
	if policy != nil {
		p["policy"] = policy
	}
	return p
}

func autoRule(domains ...string) map[string]any {
	list := make([]any, 0, len(domains))
	for _, d := range domains {
		list = append(list, d)
	}
	return map[string]any{"domains": list, "path": "auto"}
}

func skippedReason(dec map[string]any, strategy string) string {
	skipped, _ := dec["skipped"].([]any)
	for _, raw := range skipped {
		item, _ := raw.(map[string]any)
		if item["strategy"] == strategy {
			s, _ := item["reason"].(string)
			return s
		}
	}
	return ""
}

func TestProfilePolicyEditableDefaultInheritance(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeSwitchAuto(t)
	initial := map[string]any{
		"automation":      auto.ToMap(),
		"reachability":    map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		"routing_catalog": map[string]any{"svc": []any{"svc.example"}},
		"routing_profiles": map[string]any{
			"default": policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}}, map[string]any{"service": "svc", "path": "auto"}),
			"other":   policyProfile(map[string]any{"strategies": []any{"vpn"}}, map[string]any{"domains": []any{"other.example"}, "path": "auto"}),
		},
		"routing_active": "default",
	}
	if _, perr := patchSettings(t, s, "pp-init", 0, initial); perr != nil {
		t.Fatal(perr)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	primary, allowed, reason := a.PlanFlow(1, "svc.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) || reason != "policy_primary" {
		t.Fatalf("initial auto service: %s %v %s", primary, allowed, reason)
	}
	a.Retire()

	// Add a new auto service to the same default profile without per-service policy.
	st, _ := s.store.Load()
	update := map[string]any{
		"routing_catalog": map[string]any{"svc": []any{"svc.example"}, "newsvc": []any{"new.example"}},
		"routing_profiles": map[string]any{
			"default": policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}},
				map[string]any{"service": "svc", "path": "auto"},
				map[string]any{"service": "newsvc", "path": "auto"}),
			"other": policyProfile(map[string]any{"strategies": []any{"vpn"}}, map[string]any{"domains": []any{"other.example"}, "path": "auto"}),
		},
	}
	if _, perr := patchSettings(t, s, "pp-add", st.Revision, update); perr != nil {
		t.Fatal(perr)
	}
	a = buildPolicySession(t, s, clk, nil)
	if primary, _, reason = a.PlanFlow(2, "new.example:443", false); primary != "direct" || reason != "policy_primary" {
		t.Fatalf("new auto service inherited old policy: %s %s", primary, reason)
	}
	a.Retire()

	// Change only the default profile policy; the rule and other profile stay untouched.
	st, _ = s.store.Load()
	update["routing_profiles"] = map[string]any{
		"default": policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}},
			map[string]any{"service": "svc", "path": "auto"},
			map[string]any{"service": "newsvc", "path": "auto"}),
		"other": policyProfile(map[string]any{"strategies": []any{"vpn"}}, map[string]any{"domains": []any{"other.example"}, "path": "auto"}),
	}
	if _, perr := patchSettings(t, s, "pp-change", st.Revision, update); perr != nil {
		t.Fatal(perr)
	}
	a = buildPolicySession(t, s, clk, nil)
	primary, allowed, reason = a.PlanFlow(3, "new.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy", "direct"}) || reason != "policy_primary" {
		t.Fatalf("changed policy not inherited: %s %v %s", primary, allowed, reason)
	}
	a.Retire()
	// Other profile policy remained unchanged.
	st, _ = s.store.Load()
	raw := st.Data["routing_profiles"].(map[string]any)["other"].(map[string]any)["policy"].(map[string]any)
	if !reflect.DeepEqual(raw["strategies"], []any{"vpn"}) {
		t.Fatalf("other profile changed: %v", raw)
	}

	// Invalid policy in an inactive profile is rejected before persistence.
	st, _ = s.store.Load()
	bad := map[string]any{"routing_profiles": map[string]any{
		"default":  update["routing_profiles"].(map[string]any)["default"],
		"inactive": map[string]any{"rules": []any{}, "policy": map[string]any{"strategies": []any{"bogus"}}},
	}}
	if _, perr := patchSettings(t, s, "pp-bad", st.Revision, bad); perr == nil {
		t.Fatal("invalid inactive profile policy accepted")
	}
}

func TestProfilePolicyUnknownExclusionAndCapture(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}},
			map[string]any{"domains": []any{"excluded.example"}, "path": "block"},
			map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"}),
	})
	primary, allowed, reason := a.PlanFlow(1, "unmatched.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy", "direct"}) || reason != "policy_primary" {
		t.Fatalf("unknown destination policy: %s %v %s", primary, allowed, reason)
	}
	primary, allowed, reason = a.PlanFlow(2, "fixed.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_forced" {
		t.Fatalf("fixed vpn overridden: %s %v %s", primary, allowed, reason)
	}
	primary, allowed, reason = a.PlanFlow(3, "excluded.example:443", false)
	if primary != "" || len(allowed) != 0 || reason != "blocked" {
		t.Fatalf("exclusion overridden: %s %v %s", primary, allowed, reason)
	}
	// Policy never widens capture: all_captured is the existing reachability
	// mode, no capture field or exclusion was added by the policy.
	st, _ := a.owner.store.Load()
	if st.Data["reachability"].(map[string]any)["mode"] != "all_captured" {
		t.Fatal("capture mode changed")
	}
}

func TestProfilePolicyPerDestinationFailoverRecoveryExhaustion(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies":         []any{"direct", "vpn", "node:b"},
			"failure_threshold":  2,
			"cooldown_seconds":   30,
			"return":             true,
			"recovery_successes": 2,
			"exhaustion":         "block",
		}, autoRule("site-a.example", "site-b.example")),
		exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	primary, allowed, _ := a.PlanFlow(1, "site-a.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy", "alt-b"}) {
		t.Fatalf("initial ordered policy: %s %v", primary, allowed)
	}
	for i := 0; i < 2; i++ {
		clk.set(start.Add(time.Duration(i+1) * time.Second))
		a.ObserveAt(a.Epoch(), "site-a.example:443", "direct", false, false)
	}
	primary, allowed, reason := a.PlanFlow(2, "site-a.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy", "alt-b"}) || reason != "policy_failover" {
		t.Fatalf("destination-specific failover: %s %v %s", primary, allowed, reason)
	}
	// Other destination and same host on UDP stay on direct.
	if p, _, _ := a.PlanFlow(3, "site-b.example:443", false); p != "direct" {
		t.Fatalf("other site affected: %s", p)
	}
	if p, _, _ := a.PlanFlow(4, "site-a.example:443", true); p != "direct" {
		t.Fatalf("UDP evidence crossed destination: %s", p)
	}
	for i := 0; i < 2; i++ {
		clk.set(start.Add(time.Duration(i+3) * time.Second))
		a.ObserveAt(a.Epoch(), "site-a.example:443", "proxy", false, false)
	}
	if p, allowed, _ := a.PlanFlow(5, "site-a.example:443", false); p != "alt-b" || !reflect.DeepEqual(allowed, []string{"alt-b"}) {
		t.Fatalf("alternate exit not next: %s %v", p, allowed)
	}
	// Stale epoch observations are discarded.
	oldEpoch := a.Epoch()
	a.epoch.Add(1)
	a.ObserveAt(oldEpoch, "site-b.example:443", "direct", false, false)
	if p, _, _ := a.PlanFlow(6, "site-b.example:443", false); p != "direct" {
		t.Fatalf("stale epoch changed destination: %s", p)
	}
	for i := 0; i < 2; i++ {
		now := clk.now().Add(time.Duration(i+1) * time.Second)
		clk.set(now)
		a.ObserveAt(a.Epoch(), "site-a.example:443", "alt-b", false, false)
	}
	primary, allowed, reason = a.PlanFlow(7, "site-a.example:443", false)
	if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("exhaustion block: %s %v %s", primary, allowed, reason)
	}
	// After cooldown, return uses a bounded retry; two successes restore direct.
	clk.set(clk.now().Add(31 * time.Second))
	primary, _, reason = a.PlanFlow(8, "site-a.example:443", false)
	if primary != "direct" || reason != "policy_recovering" {
		t.Fatalf("recovery trial: %s %s", primary, reason)
	}
	a.ObserveAt(a.Epoch(), "site-a.example:443", "direct", false, true)
	if p, allowed, _ := a.PlanFlow(9, "site-a.example:443", false); p == "direct" || slicesContains(allowed, "direct") {
		t.Fatalf("ordinary flow promoted before confirmation threshold: %s %v", p, allowed)
	}
	a.ObserveAt(a.Epoch(), "site-a.example:443", "direct", false, true)
	if p, _, r := a.PlanFlow(10, "site-a.example:443", false); p != "direct" || r != "policy_primary" {
		t.Fatalf("recovered path not preferred: %s %s", p, r)
	}

	// Exhaustion "last" retries only a listed route.
	_, b, _ := policySession(t, policyOpts{
		qualityClock: newFakeQualityClock(start),
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "exhaustion": "last",
		}, autoRule("last.example")),
	})
	for i := 0; i < 2; i++ {
		b.ObserveAt(b.Epoch(), "last.example:443", []string{"direct", "proxy"}[i], false, false)
	}
	primary, allowed, reason = b.PlanFlow(1, "last.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_exhausted_last" {
		t.Fatalf("exhaustion last: %s %v %s", primary, allowed, reason)
	}
}

func TestProfilePolicyFixedVPNAndManualGates(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}},
			map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"}),
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
	})
	checks := 0
	a.Check = func(ctx context.Context, h, p string) (bool, bool) { checks++; return true, true }
	primary, allowed, _ := a.PlanFlow(1, "fixed.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("fixed vpn path: %s %v", primary, allowed)
	}
	key, err := a.key("fixed.example:443", false)
	if err != nil {
		t.Fatal(err)
	}
	a.Probe(context.Background(), key, domainreach.PathDirect)
	if checks != 0 {
		t.Fatalf("direct probe ran for fixed VPN destination: %d", checks)
	}
	// Losing VPN permission must still not fall back to direct or a direct probe.
	a.policy.ProxyAllowed = false
	primary, allowed, reason := a.PlanFlow(2, "fixed.example:443", false)
	if primary != "" || len(allowed) != 0 || reason != "proxy_forbidden" {
		t.Fatalf("fixed vpn loss leaked path: %s %v %s", primary, allowed, reason)
	}
	a.Probe(context.Background(), key, domainreach.PathDirect)
	if checks != 0 {
		t.Fatalf("direct probe ran after fixed VPN loss: %d", checks)
	}

	// Manual automation disables the policy: no policy failover or switch.
	manual := automation.Defaults()
	manual.Preset = automation.PresetManual
	manual.DefaultPath = automation.PathDirect
	if err := manual.Validate(); err != nil {
		t.Fatal(err)
	}
	_, m, _ := policySession(t, policyOpts{
		auto:    manual,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}}, autoRule("manual.example")),
	})
	primary, allowed, reason = m.PlanFlow(1, "manual.example:443", false)
	if primary != "direct" || len(allowed) != 1 || allowed[0] != "direct" || reason == "policy_failover" || reason == "policy_primary" {
		t.Fatalf("manual policy switched: %s %v %s", primary, allowed, reason)
	}
	for i := 0; i < 2; i++ {
		m.ObserveAt(m.Epoch(), "manual.example:443", "direct", false, false)
	}
	primary, allowed, _ = m.PlanFlow(2, "manual.example:443", false)
	if primary != "direct" || len(allowed) != 1 || allowed[0] != "direct" {
		t.Fatalf("manual policy changed after observations: %s %v", primary, allowed)
	}
}

func TestProfilePolicyCapabilityStrategiesAndReplaceableProfiles(t *testing.T) {
	t.Run("optional modules and alternate exits", func(t *testing.T) {
		s, a, _ := policySession(t, policyOpts{
			dpi: "running",
			profile: policyProfile(map[string]any{"strategies": []any{"direct", "zapret", "vpn", "node:b"}},
				autoRule("caps.example")),
			exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		primary, allowed, _ := a.PlanFlow(1, "caps.example:443", false)
		if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy", "alt-b"}) {
			t.Fatalf("ordered candidates: %s %v", primary, allowed)
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{
			"host": "caps.example", "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		view, _ := out["effective_policy"].(map[string]any)
		if view == nil || skippedReason(view, "zapret") != "same_transport_interceptor" {
			t.Fatalf("interceptor duplicate not explained: %v", out)
		}
		// Authorization is actual: an unlisted node is unauthorized.
		_, b, _ := policySession(t, policyOpts{
			profile: policyProfile(map[string]any{"strategies": []any{"node:z"}}, autoRule("node.example")),
			nodes:   routerCatalog("A"),
		})
		primary, allowed, reason := b.PlanFlow(1, "node.example:443", false)
		if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" {
			t.Fatalf("unauthorized node: %s %v %s", primary, allowed, reason)
		}
		out, perr = b.owner.dispatch("reachability.explain", map[string]any{
			"host": "node.example", "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		if view, _ := out["effective_policy"].(map[string]any); skippedReason(view, "node:z") != "node_unauthorized" {
			t.Fatalf("unauthorized node reason: %v", out)
		}
		// Authorized node without a configured runtime exit is unavailable, not silently direct.
		_, c, _ := policySession(t, policyOpts{
			profile: policyProfile(map[string]any{"strategies": []any{"node:c"}}, autoRule("node.example")),
			nodes:   routerCatalog("A", "c"),
		})
		primary, allowed, reason = c.PlanFlow(1, "node.example:443", false)
		if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" {
			t.Fatalf("unavailable node: %s %v %s", primary, allowed, reason)
		}
		out, perr = c.owner.dispatch("reachability.explain", map[string]any{
			"host": "node.example", "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		if view, _ := out["effective_policy"].(map[string]any); skippedReason(view, "node:c") != "node_unavailable" {
			t.Fatalf("unavailable node reason: %v", out)
		}
		// An automation gate that disables alternate-node selection wins.
		autoNoNode, err := automation.Defaults().ApplyPatch(map[string]any{"overrides": map[string]any{
			"ask_before_switch": false, "select_node": false,
		}})
		if err != nil {
			t.Fatal(err)
		}
		_, g, _ := policySession(t, policyOpts{
			auto:    autoNoNode,
			profile: policyProfile(map[string]any{"strategies": []any{"node:b", "vpn"}}, autoRule("gate.example")),
			exits:   []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		primary, allowed, reason = g.PlanFlow(1, "gate.example:443", false)
		if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_failover" {
			t.Fatalf("node gate ignored: %s %v %s", primary, allowed, reason)
		}
	})
	t.Run("zapret unavailable and no vpn", func(t *testing.T) {
		_, a, _ := policySession(t, policyOpts{
			dpi: "stopped",
			profile: policyProfile(map[string]any{"strategies": []any{"zapret", "direct"}},
				autoRule("local.example")),
			exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		primary, allowed, reason := a.PlanFlow(1, "local.example:443", false)
		if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) || reason != "policy_failover" {
			t.Fatalf("no-vpn local policy: %s %v %s", primary, allowed, reason)
		}
		// VPN-only policy with authorized alternate node only exposes those choices.
		_, b, _ := policySession(t, policyOpts{
			dpi: "running",
			profile: policyProfile(map[string]any{"strategies": []any{"vpn", "node:b"}},
				autoRule("vpn.example")),
			exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		primary, allowed, _ = b.PlanFlow(1, "vpn.example:443", false)
		if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy", "alt-b"}) {
			t.Fatalf("vpn-only alternate: %s %v", primary, allowed)
		}
		// Local-only profile exposes neither VPN nor an alternate exit.
		_, local, _ := policySession(t, policyOpts{
			profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
				autoRule("local-only.example")),
			exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		primary, allowed, reason = local.PlanFlow(1, "local-only.example:443", false)
		if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) || reason != "policy_primary" {
			t.Fatalf("local-only policy: %s %v %s", primary, allowed, reason)
		}
	})
}

func TestProfilePolicyTelegramException(t *testing.T) {
	rule := map[string]any{
		"service": "telegram", "path": "tgws",
		"policy": map[string]any{"strategies": []any{"tgws", "vpn"}},
	}
	_, a, _ := policySession(t, policyOpts{
		tgws:    "running",
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, rule),
	})
	primary, allowed, reason := a.PlanFlow(1, "telegram.org:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_failover" {
		t.Fatalf("telegram captured fallback: %s %v %s", primary, allowed, reason)
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{
		"host": "telegram.org", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if view == nil || skippedReason(view, "tgws") != "tgws_client_scoped" {
		t.Fatalf("tgws client context not explained: %v", out)
	}
	// Without a running module the reason is the missing module; VPN remains
	// the captured-traffic fallback.
	_, b, _ := policySession(t, policyOpts{
		tgws:    "stopped",
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, rule),
	})
	primary, _, _ = b.PlanFlow(1, "telegram.org:443", false)
	out, _ = b.owner.dispatch("reachability.explain", map[string]any{
		"host": "telegram.org", "port": json.Number("443"), "transport": "tcp",
	})
	view, _ = out["effective_policy"].(map[string]any)
	if primary != "proxy" || skippedReason(view, "tgws") != "tgws_module_unavailable" {
		t.Fatalf("tgws module unavailable: %s %v", primary, out)
	}
}

func TestProfilePolicyDiagnosticsConsistencyAndSwitchIsolation(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile:      policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}, "failure_threshold": 2}, autoRule("diag.example")),
	})
	before, beforeAllowed, beforeReason := a.PlanFlow(1, "diag.example:443", false)
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "diag.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != before || out["reason"] != beforeReason || !reflect.DeepEqual(out["allowed"], beforeAllowed) {
		t.Fatalf("diagnostics differ from planning: out=%v plan=%s %v %s", out, before, beforeAllowed, beforeReason)
	}
	if out["decision_source"] != "profile_policy" || out["effective_policy"] == nil {
		t.Fatalf("diagnostics missing effective policy: %v", out)
	}
	for i := 0; i < 2; i++ {
		clk.set(start.Add(time.Duration(i+1) * time.Second))
		a.ObserveAt(a.Epoch(), "diag.example:443", "direct", false, false)
	}
	after, afterAllowed, afterReason := a.PlanFlow(2, "diag.example:443", false)
	out, perr = s.dispatch("reachability.explain", map[string]any{"host": "diag.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if after != "proxy" || out["route"] != after || out["reason"] != afterReason || !reflect.DeepEqual(out["allowed"], afterAllowed) {
		t.Fatalf("post-failover diagnostics differ: out=%v plan=%s %v %s", out, after, afterAllowed, afterReason)
	}
	rs, perr := s.dispatch("routing.state", map[string]any{})
	if perr != nil {
		t.Fatal(perr)
	}
	if rs["profile_policy"] == nil {
		t.Fatalf("routing.state missing profile policy: %v", rs)
	}
	// Network change / explicit reset clears per-destination evidence.
	a.resetPolicyState()
	if p, _, r := a.PlanFlow(3, "diag.example:443", false); p != "direct" || r != "policy_primary" {
		t.Fatalf("state not cleared: %s %s", p, r)
	}
}

func TestPolicyMemoryBoundedAndSynchronized(t *testing.T) {
	m := newPolicyMemory()
	m.max = 2
	p := routing.ProfilePolicy{Strategies: []string{"direct"}, FailureThreshold: 1}
	now := time.Unix(1, 0)
	m.record("a", "direct", false, now, p, routing.PolicyOptions{})
	m.record("b", "direct", false, now, p, routing.PolicyOptions{})
	m.record("c", "direct", false, now, p, routing.PolicyOptions{})
	if m.snapshot("a") != nil || m.snapshot("b") == nil || m.snapshot("c") == nil {
		t.Fatalf("bounded eviction failed: a=%v b=%v c=%v", m.snapshot("a"), m.snapshot("b"), m.snapshot("c"))
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 100; j++ {
				m.record("shared", "direct", j%2 == 0, now, p, routing.PolicyOptions{})
				_ = m.snapshot("shared")
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
