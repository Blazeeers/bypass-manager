package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL1CanonicalHostPolicyMatching(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			map[string]any{"domains": []any{"bank.example"}, "path": "vpn"},
			map[string]any{"domains": []any{"blocked.example"}, "path": "block"},
			map[string]any{"domains": []any{"vpnonly.example"}, "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}}),
	})
	primary, allowed, reason := a.PlanFlow(1, "BANK.EXAMPLE.:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_forced" {
		t.Fatalf("mixed-case fixed VPN bypassed: %s %v %s", primary, allowed, reason)
	}
	primary, allowed, reason = a.PlanFlow(2, "BLOCKED.EXAMPLE.:443", false)
	if primary != "" || len(allowed) != 0 || reason != "blocked" {
		t.Fatalf("mixed-case block bypassed: %s %v %s", primary, allowed, reason)
	}
	primary, allowed, reason = a.PlanFlow(3, "VPNONLY.EXAMPLE.:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_primary" {
		t.Fatalf("mixed-case vpn-only auto bypassed: %s %v %s", primary, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "VPNONLY.EXAMPLE.", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_primary" || !reflect.DeepEqual(out["allowed"], []string{"proxy"}) {
		t.Fatalf("explain canonical host mismatch: %v", out)
	}
}

func TestPOL2NestedAutoRulePrecedenceBothOrders(t *testing.T) {
	parent := map[string]any{"domains": []any{"example.org"}, "path": "auto"}
	child := map[string]any{
		"domains": []any{"private.example.org"}, "path": "auto",
		"policy": map[string]any{"strategies": []any{"vpn"}},
	}
	for name, rules := range map[string][]any{
		"parent-first": {parent, child},
		"child-first":  {child, parent},
	} {
		t.Run(name, func(t *testing.T) {
			_, a, _ := policySession(t, policyOpts{
				profile: policyProfile(map[string]any{"strategies": []any{"direct"}}, rules...),
			})
			primary, allowed, _ := a.PlanFlow(1, "private.example.org:443", false)
			if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
				t.Fatalf("narrow rule lost: %s %v", primary, allowed)
			}
			route, perr := a.owner.dispatch("reachability.explain", map[string]any{
				"host": "private.example.org", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if route["route"] != "proxy" || !reflect.DeepEqual(route["allowed"], []string{"proxy"}) {
				t.Fatalf("diagnostics lost narrow rule: %v", route)
			}
		})
	}
}

func TestPOL3ProcessGamePolicyUsesSafeStaticRoute(t *testing.T) {
	reach := map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
	_, a, _ := policySession(t, policyOpts{
		reach: reach,
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			map[string]any{"game_port": 24900, "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}},
			map[string]any{"process": "game.exe", "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}}),
	})
	st, _ := a.owner.store.Load()
	in, err := a.owner.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	var gamePath, processPath string
	for _, r := range in.ProfileRoutes {
		if r.GamePort == 24900 {
			gamePath = r.Path
		}
		if r.Process == "game.exe" {
			processPath = r.Path
		}
	}
	if gamePath != "proxy" || processPath != "proxy" {
		t.Fatalf("process/game policy not static-safe: game=%q process=%q", gamePath, processPath)
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{
		"host": "absent.example", "port": json.Number("443"), "transport": "tcp", "game_port": json.Number("24900"),
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || !reflect.DeepEqual(out["allowed"], []string{"proxy"}) {
		t.Fatalf("game scope diagnostics mismatch: %v", out)
	}
}

func TestPOL4AllCapturedUnknownGateHonorsDefaultPath(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto, err := auto.ApplyPatch(map[string]any{"default_path": "block", "overrides": map[string]any{
		"ask_before_switch": false, "unknown_destinations": "default_path",
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:  auto,
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			map[string]any{"domains": []any{"auto.example"}, "path": "auto"}),
	})
	if p, allowed, _ := a.PlanFlow(1, "unknown.example:443", false); p != "" || len(allowed) != 0 {
		t.Fatalf("unknown destination bypassed default_path block: %s %v", p, allowed)
	}
	if p, _, r := a.PlanFlow(2, "auto.example:443", false); p != "direct" || r != "policy_primary" {
		t.Fatalf("explicit auto rule blocked by unknown gate: %s %s", p, r)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "blocked" {
		t.Fatalf("unknown explain bypassed default_path: %v", out)
	}
	autoProxy, err := auto.ApplyPatch(map[string]any{"default_path": "proxy"})
	if err != nil {
		t.Fatal(err)
	}
	_, b, _ := policySession(t, policyOpts{
		auto:  autoProxy,
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			map[string]any{"domains": []any{"auto.example"}, "path": "auto"}),
	})
	if p, allowed, r := b.PlanFlow(1, "unknown.example:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || r != reasonDefaultPath {
		t.Fatalf("unknown destination ignored default_path proxy: %s %v %s", p, allowed, r)
	}
}

func TestPOL5ManualStaticCompileDoesNotApplyPolicy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]any{
		"automation":           map[string]any{"preset": "manual", "default_path": "direct", "reset_overrides": true},
		"xray_stream_fallback": false,
		"routing_profiles": map[string]any{
			"p": map[string]any{"rules": []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto"}}},
		},
		"routing_active": "p",
	}
	if _, perr := patchSettings(t, s, "pol5-init", 0, base); perr != nil {
		t.Fatal(perr)
	}
	before, err := routingInputForTest(s)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	patched := map[string]any{
		"routing_profiles": map[string]any{
			"p": map[string]any{
				"policy": map[string]any{"strategies": []any{"vpn"}},
				"rules":  []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto"}},
			},
		},
	}
	if _, perr := patchSettings(t, s, "pol5-policy", st.Revision, patched); perr != nil {
		t.Fatal(perr)
	}
	after, err := routingInputForTest(s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(routePaths(before), routePaths(after)) {
		t.Fatalf("manual static compile changed with policy: before=%v after=%v", routePaths(before), routePaths(after))
	}
}

func routingInputForTest(s *Server) (map[string]string, error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, err
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range in.ProfileRoutes {
		key := r.Target + "|" + r.Process + "|" + strconv.Itoa(r.GamePort)
		out[key] = r.Path
	}
	return out, nil
}

func routePaths(m map[string]string) map[string]string { return m }

func TestPOL7TGWSRulePolicyCompilesToEvaluatorAndExhausts(t *testing.T) {
	rules := []any{map[string]any{
		"service": "telegram", "path": "tgws",
		"policy": map[string]any{"strategies": []any{"tgws"}},
	}}
	_, a, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, rules...),
	})
	st, _ := a.owner.store.Load()
	in, err := a.owner.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range in.ProfileRoutes {
		if r.Target == "telegram.org" {
			found = true
			if r.Path != "adaptive" {
				t.Fatalf("tgws policy rule not routed through evaluator: %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("telegram route missing: %+v", in.ProfileRoutes)
	}
	if p, allowed, reason := a.PlanFlow(1, "telegram.org:443", false); p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("tgws-only unavailable module leaked path: %s %v %s", p, allowed, reason)
	}
	// Explicit vpn fallback is allowed; exhausted VPN blocks.
	rules2 := []any{map[string]any{
		"service": "telegram", "path": "tgws",
		"policy": map[string]any{"strategies": []any{"tgws", "vpn"}, "failure_threshold": 1, "return": false},
	}}
	_, b, clk := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, rules2...),
	})
	if p, allowed, _ := b.PlanFlow(1, "telegram.org:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("tgws explicit vpn fallback: %s %v", p, allowed)
	}
	b.ObserveAt(b.Epoch(), "telegram.org:443", "proxy", false, false)
	clk.set(clk.now().Add(31 * time.Second))
	if p, allowed, reason := b.PlanFlow(2, "telegram.org:443", false); p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("exhausted vpn fallback leaked: %s %v %s", p, allowed, reason)
	}
}

func TestPOL8AuditProbesHonorVPNOnlyPolicy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{map[string]any{"domains": []any{"vpn-only.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	direct, proxy := 0, 0
	prober := domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		if domain == "vpn-only.example" {
			mu.Lock()
			if viaProxy {
				proxy++
			} else {
				direct++
			}
			mu.Unlock()
		}
		return true, ""
	})
	s.SetDomainProber(prober)
	if _, perr := s.runRoutesAudit(context.Background(), "profile-routing-audit-1", false, false); perr != nil {
		t.Fatal(perr)
	}
	if direct != 0 || proxy != 0 {
		t.Fatalf("scheduled audit probed VPN-only target: direct=%d proxy=%d", direct, proxy)
	}
	// Manual audit also must not direct-probe the VPN-only policy target.
	if _, perr := s.runRoutesAudit(context.Background(), "manual-audit-1", true, false); perr != nil {
		t.Fatal(perr)
	}
	if direct != 0 {
		t.Fatalf("manual audit direct-probed VPN-only target: direct=%d", direct)
	}
}

func TestPOL9FallbackFalseNoSwitchAfterFailure(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto, err := auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "fallback": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, a, clk := policySession(t, policyOpts{
		auto: auto,
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}, "failure_threshold": 1},
			autoRule("nofallback.example")),
	})
	if p, allowed, _ := a.PlanFlow(1, "nofallback.example:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("initial no-fallback: %s %v", p, allowed)
	}
	a.ObserveAt(a.Epoch(), "nofallback.example:443", "proxy", false, false)
	clk.set(clk.now().Add(31 * time.Second))
	primary, allowed, _ := a.PlanFlow(2, "nofallback.example:443", false)
	if primary == "direct" || reflect.DeepEqual(allowed, []string{"direct"}) {
		t.Fatalf("fallback=false switched after failure: %s %v", primary, allowed)
	}
}

func TestPOL10LiveConfirmationGateDisablesAlternateExit(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"node:b", "vpn"}},
			autoRule("confirm.example")),
		exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	if p, _, _ := a.PlanFlow(1, "confirm.example:443", false); p != "alt-b" {
		t.Fatalf("precondition alternate not primary: %s", p)
	}
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol10-ask", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": true}},
	}); perr != nil {
		t.Fatal(perr)
	}
	primary, allowed, _ := a.PlanFlow(2, "confirm.example:443", false)
	if primary == "alt-b" || slicesContains(allowed, "alt-b") || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("confirmation gate ignored live: %s %v", primary, allowed)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "confirm.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "node:b") != "node_selection_disabled" {
		t.Fatalf("node gate reason missing: %v", out)
	}
	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol10-ask-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if p, _, _ := a.PlanFlow(3, "confirm.example:443", false); p != "alt-b" {
		t.Fatalf("alternate did not return after permission restore: %s", p)
	}
}

func TestPOL11TransportMatchingForAlternateExits(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		profile: policyProfile(map[string]any{"strategies": []any{"node:b", "vpn"}}, autoRule("transport.example")),
		exits:   []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"udp"}}},
	})
	// TCP must skip the UDP-only exit and use explicit VPN fallback.
	primary, allowed, _ := a.PlanFlow(1, "transport.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("TCP accepted UDP-only exit: %s %v", primary, allowed)
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "transport.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "node:b") != "node_unavailable" {
		t.Fatalf("UDP-only exit skip reason: %v", out)
	}
	if p, allowed, _ := a.PlanFlow(2, "transport.example:443", true); p != "alt-b" || !reflect.DeepEqual(allowed, []string{"alt-b", "proxy"}) {
		t.Fatalf("UDP rejected UDP-only exit: %s %v", p, allowed)
	}
	_, b, _ := policySession(t, policyOpts{
		profile: policyProfile(map[string]any{"strategies": []any{"node:b", "vpn"}}, autoRule("transport.example")),
		exits:   []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	if p, allowed, _ := b.PlanFlow(1, "transport.example:443", true); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("UDP accepted TCP-only exit: %s %v", p, allowed)
	}
}

func TestPOL12RecoveryTrialAtomicAndRestoreDirect(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5,
			"return": true, "recovery_successes": 2,
		}, autoRule("trial.example")),
	})
	a.ObserveAt(a.Epoch(), "trial.example:443", "direct", false, false)
	clk.set(start.Add(6 * time.Second))
	var wg sync.WaitGroup
	results := make(chan string, 32)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			p, _, _ := a.PlanFlow(id+1, "trial.example:443", false)
			results <- p
		}(uint64(i))
	}
	wg.Wait()
	close(results)
	direct, proxy := 0, 0
	for p := range results {
		switch p {
		case "direct":
			direct++
		case "proxy":
			proxy++
		}
	}
	if direct != 1 || proxy != 23 {
		t.Fatalf("trial not atomic/bounded: direct=%d proxy=%d", direct, proxy)
	}
	// Without a trial result, after timeout one new bounded trial is allowed.
	clk.set(clk.now().Add(6 * time.Second))
	if p, _, _ := a.PlanFlow(100, "trial.example:443", false); p != "direct" {
		t.Fatalf("trial timeout did not release bound: %s", p)
	}
	if p, _, _ := a.PlanFlow(101, "trial.example:443", false); p != "proxy" {
		t.Fatalf("second concurrent trial promoted: %s", p)
	}
	a.ObserveAt(a.Epoch(), "trial.example:443", "direct", false, true)
	a.ObserveAt(a.Epoch(), "trial.example:443", "direct", false, true)
	if p, _, r := a.PlanFlow(102, "trial.example:443", false); p != "direct" || r != "policy_primary" {
		t.Fatalf("confirmation threshold not honored: %s %s", p, r)
	}
	// restore_direct=false blocks returning to direct.
	auto := degradeSwitchAuto(t)
	auto, err := auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "restore_direct": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, b, clk2 := policySession(t, policyOpts{
		auto: auto, qualityClock: newFakeQualityClock(start),
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true,
		}, autoRule("restore.example")),
	})
	b.ObserveAt(b.Epoch(), "restore.example:443", "direct", false, false)
	clk2.set(start.Add(6 * time.Second))
	if p, allowed, _ := b.PlanFlow(1, "restore.example:443", false); p != "proxy" || slicesContains(allowed, "direct") {
		t.Fatalf("restore_direct=false promoted direct: %s %v", p, allowed)
	}
}

func TestPOL15ExplainConfidenceFromCandidateEvidence(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true,
		}, autoRule("confidence.example")),
	})
	explain := func() map[string]any {
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "confidence.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		return out
	}
	out := explain()
	if out["confidence"] == "confirmed" || out["state"] != "unknown" {
		t.Fatalf("before observation claimed validated: %v", out)
	}
	a.ObserveAt(a.Epoch(), "confidence.example:443", "direct", false, true)
	out = explain()
	if out["confidence"] != "confirmed" || out["state"] != "direct_ok" {
		t.Fatalf("after first reply not confirmed: %v", out)
	}
	a.ObserveAt(a.Epoch(), "confidence.example:443", "direct", false, false)
	out = explain()
	if out["confidence"] == "confirmed" {
		t.Fatalf("cooldown fallback claimed confirmed: %v", out)
	}
	clk.set(start.Add(6 * time.Second))
	// Unconfirmed recovery trial: ordinary flows stay on healthy fallback and
	// neither the trial nor a sub-threshold success is reported confirmed.
	if p, _, _ := a.PlanFlow(1, "confidence.example:443", false); p != "direct" {
		t.Fatalf("precondition trial primary: %s", p)
	}
	out = explain()
	if out["confidence"] == "confirmed" || out["state"] == "direct_ok" {
		t.Fatalf("outstanding trial claimed confirmed: %v", out)
	}
	a.ObserveAt(a.Epoch(), "confidence.example:443", "direct", false, true)
	out = explain()
	if out["confidence"] == "confirmed" || out["state"] == "direct_ok" {
		t.Fatalf("unconfirmed trial claimed confirmed: %v", out)
	}
}

func TestPOL16SettingsPatchRejectsExplicitZeroNullWithoutRevisionChange(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, perr := patchSettings(t, s, "pol16-init", 0, map[string]any{
		"routing_profiles": map[string]any{
			"p": map[string]any{
				"rules":  []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto"}},
				"policy": map[string]any{"strategies": []any{"vpn"}},
			},
		},
		"routing_active": "p",
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ := s.store.Load()
	rev := st.Revision
	badPatches := []map[string]any{
		{"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{}, "policy": map[string]any{"strategies": []any{"vpn"}, "failure_threshold": 0}}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"rules": []any{}, "policy": map[string]any{"strategies": []any{"vpn"}, "cooldown_seconds": nil}}}},
		{"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}, "recovery_successes": 0}}}}}},
	}
	for i, patch := range badPatches {
		if _, perr := patchSettings(t, s, "pol16-bad-"+strconv.Itoa(i), int(rev), patch); perr == nil {
			t.Fatalf("bad patch %d accepted", i)
		}
		cur, _ := s.store.Load()
		if cur.Revision != rev {
			t.Fatalf("revision changed on rejected patch %d: %d != %d", i, cur.Revision, rev)
		}
	}
}

func TestPOL13ExplainAndPlanDoNotQueryUnrelatedModules(t *testing.T) {
	// VPN-only policy must not call a TGWS controller Status at all.
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tg := &countingTgws{}
	s.SetTgwsController(tg)
	_, err = s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  []any{map[string]any{"domains": []any{"vpn.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	tg.statusCalls = 0
	if p, _, _ := a.PlanFlow(1, "vpn.example:443", false); p != "proxy" {
		t.Fatalf("plan: %s", p)
	}
	if _, perr := s.dispatch("reachability.explain", map[string]any{"host": "vpn.example", "port": json.Number("443"), "transport": "tcp"}); perr != nil {
		t.Fatal(perr)
	}
	if tg.statusCalls != 0 {
		t.Fatalf("VPN-only policy queried TGWS status %d times", tg.statusCalls)
	}
}

type countingTgws struct{ statusCalls int }

func (c *countingTgws) Status(ctx context.Context) TgwsState {
	c.statusCalls++
	return TgwsState{Observed: "stopped"}
}
func (c *countingTgws) Start(ctx context.Context) error   { return nil }
func (c *countingTgws) Stop(ctx context.Context) error    { return nil }
func (c *countingTgws) Restart(ctx context.Context) error { return nil }

func TestPOL19ProfileSwitchRebuildsPolicyAndDigest(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rulesA := []any{map[string]any{"domains": []any{"switch.example"}, "path": "auto"}}
	profiles := map[string]any{
		"direct-profile": map[string]any{"policy": map[string]any{"strategies": []any{"direct"}}, "rules": rulesA},
		"vpn-profile":    map[string]any{"policy": map[string]any{"strategies": []any{"vpn"}}, "rules": rulesA},
	}
	if _, perr := patchSettings(t, s, "pol19-init", 0, map[string]any{
		"automation":       degradeSwitchAuto(t).ToMap(),
		"reachability":     map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		"routing_profiles": profiles,
		"routing_active":   "direct-profile",
	}); perr != nil {
		t.Fatal(perr)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	st1, _ := s.store.Load()
	key1 := s.routingSettingsKey(st1)
	if p, _, _ := a.PlanFlow(1, "switch.example:443", false); p != "direct" {
		t.Fatalf("initial profile route: %s", p)
	}
	a.ObserveAt(a.Epoch(), "switch.example:443", "direct", false, false)
	a.Retire()
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol19-switch", st.Revision, map[string]any{"routing_active": "vpn-profile"}); perr != nil {
		t.Fatal(perr)
	}
	st2, _ := s.store.Load()
	if key2 := s.routingSettingsKey(st2); key2 == key1 {
		t.Fatalf("profile switch did not change policy digest")
	}
	b := buildPolicySession(t, s, clk, nil)
	defer b.Retire()
	if p, allowed, r := b.PlanFlow(1, "switch.example:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || r != "policy_primary" {
		t.Fatalf("new profile policy not active/fresh: %s %v %s", p, allowed, r)
	}
}

func TestPOL13ManagedTGWSNoReadinessSocketFromPolicy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	ad := tgwsproxy.New(nil, nil)
	ad.SetDetectOverride("managed")
	work := t.TempDir()
	ad.SetWorkDir(work)
	if err := os.WriteFile(filepath.Join(work, "ready"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int64
	ad.SetDialSeam(func(network, addr string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("no socket expected")
	})
	s.moduleRT.Register(ad)
	st := s.moduleRT.state(tgwsproxy.ID)
	st.observed = ModRTRunning
	st.proc = &modulehost.Process{}
	st.workDir = work
	tgwsState := s.moduleRT.state(tgwsproxy.ID)
	tgwsState.observed = ModRTRunning
	_, err = s.store.Save(func(state *storage.State) {
		state.Data["automation"] = degradeSwitchAuto(t).ToMap()
		state.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		state.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules": []any{
				map[string]any{"domains": []any{"vpn.example"}, "path": "auto"},
				map[string]any{"service": "telegram", "path": "tgws", "policy": map[string]any{"strategies": []any{"tgws", "vpn"}}},
			},
		}}
		state.Data["routing_active"] = "p"
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, _ := a.PlanFlow(1, "vpn.example:443", false); p != "proxy" {
		t.Fatalf("vpn plan: %s", p)
	}
	if p, _, _ := a.PlanFlow(2, "telegram.org:443", false); p != "proxy" {
		t.Fatalf("tgws fallback plan: %s", p)
	}
	if _, perr := s.dispatch("reachability.explain", map[string]any{"host": "telegram.org", "port": json.Number("443"), "transport": "tcp"}); perr != nil {
		t.Fatal(perr)
	}
	if dials.Load() != 0 {
		t.Fatalf("policy planning/explain opened TGWS readiness socket %d times", dials.Load())
	}
}
