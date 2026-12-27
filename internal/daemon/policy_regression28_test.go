package daemon

import (
	"encoding/json"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL178LiveDeactivatedTGWSRouteRegression36(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, map[string]any{
			"service": "telegram", "path": "tgws",
			"policy": map[string]any{"strategies": []any{"tgws", "vpn"}},
		}),
	})
	target := "telegram.org:443"
	check := func(t *testing.T, session *AdaptiveSession, server *Server, active bool) {
		t.Helper()
		key, kerr := session.key(target, false)
		if kerr != nil {
			t.Fatal(kerr)
		}
		if session.probePathAllowed(key, domainreach.PathDirect) {
			t.Fatal("Telegram probe allowed direct")
		}
		if !session.probePathAllowed(key, domainreach.PathProxy) {
			t.Fatal("Telegram probe denied proxy")
		}
		p, allowed, reason := session.PlanFlow(1, target, false)
		if p != "proxy" || slices.Contains(allowed, "direct") {
			t.Fatalf("PlanFlow=%q/%v/%q want proxy without direct", p, allowed, reason)
		}
		if !active && reason != "policy_forced" {
			t.Fatalf("inactive PlanFlow reason=%q want policy_forced", reason)
		}
		if active && reason == "policy_forced" {
			t.Fatalf("active TGWS PlanFlow unexpectedly fell back to fixed policy_forced: %q", reason)
		}
		if session.UpstreamAuthorizedAttempt(1, target, "direct", false) {
			t.Fatal("pending authorization allowed direct for Telegram")
		}
		if !session.UpstreamAuthorizedAttempt(1, target, "proxy", false) {
			t.Fatal("pending authorization denied proxy for Telegram")
		}
		out, perr := server.dispatch("reachability.explain", map[string]any{
			"host": "telegram.org", "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != "proxy" {
			t.Fatalf("explain route=%v want proxy out=%v", out["route"], out)
		}
		if got, _ := out["allowed"].([]string); slices.Contains(got, "direct") {
			t.Fatalf("explain allowed=%v exposed direct", got)
		}
		if active {
			if out["decision_source"] != "profile_policy" || out["effective_policy"] == nil {
				t.Fatalf("active explain=%v want live profile_policy", out)
			}
		} else if out["decision_source"] != "policy" || out["effective_policy"] != nil {
			t.Fatalf("inactive explain=%v want legacy fixed policy", out)
		}
	}
	check(t, a, s, true)

	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol178-select-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{
			"ask_before_switch": false, "select_path": false,
		}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if effectiveBool(a.switches(), automation.SwitchSelectPath) {
		t.Fatal("select_path=false not applied live")
	}
	check(t, a, s, false)

	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol178-select-on", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{
			"ask_before_switch": false, "select_path": true,
		}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		t.Fatal("select_path=true not restored live")
	}
	check(t, a, s, true)

	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol178-select-off-rebuilt", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{
			"ask_before_switch": false, "select_path": false,
		}},
	}); perr != nil {
		t.Fatal(perr)
	}
	check(t, a, s, false)

	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	rebuilt := buildPolicySession(t, s, clk, nil)
	t.Cleanup(rebuilt.Retire)
	check(t, rebuilt, s, false)
}

func TestPOL178InactiveTGWSLeavesAutoAndBlockRoutesRegression36(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil,
			map[string]any{
				"domains": []any{"auto.example"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
			},
			map[string]any{"domains": []any{"blocked.example"}, "path": "block"},
			map[string]any{
				"domains": []any{"raw-direct.example"}, "path": "direct",
			},
		),
	})
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol178-controls-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{
			"ask_before_switch": false, "select_path": false,
		}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if route, meta, ok := a.matchExplicit("auto.example", "", 0); !ok || route.Path != "adaptive" || meta.RulePath != "auto" {
		t.Fatalf("inactive auto route=%+v meta=%+v ok=%v want adaptive", route, meta, ok)
	}
	if route, _, ok := a.matchExplicit("blocked.example", "", 0); !ok || route.Path != "block" {
		t.Fatalf("inactive block route=%+v ok=%v want block", route, ok)
	}
	if route, _, ok := a.matchExplicit("raw-direct.example", "", 0); !ok || route.Path != "direct" {
		t.Fatalf("inactive explicit direct route=%+v ok=%v want direct", route, ok)
	}
}

func assertMainNotInPool(t *testing.T, a *AdaptiveSession) {
	t.Helper()
	a.nr.mu.Lock()
	order := append([]string(nil), a.nr.order...)
	metas := make(map[string]bool, len(a.nr.metas))
	for id := range a.nr.metas {
		metas[id] = true
	}
	a.nr.mu.Unlock()
	if slices.Contains(order, "A") || metas["A"] {
		t.Fatalf("main node A entered selectable pool: order=%v metas=%v", order, metas)
	}
	for _, x := range a.altSnapshot().candidates {
		if x.ID == "A" {
			t.Fatalf("main node A exposed as alternate exit: %+v", x)
		}
	}
}

func TestPOL171PoolAllowMainUDPDisabledRegression36(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto.Pool.Allow = []string{"B"}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	nodeA := func(udp bool) map[string]any {
		return map[string]any{
			"id": "A", "name": "A", "endpoint": "127.0.0.1:1",
			"protocols": []any{"tcp"}, "udp": udp,
		}
	}
	for _, tc := range []struct {
		name string
		udp  bool
	}{
		{"explicit-false", false},
		{"explicit-true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := func(udp bool) []any {
				return []any{
					nodeA(udp),
					map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
				}
			}
			s, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				auto:         auto,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				nodes:        nodes(tc.udp),
				profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "node:B"}}, autoRule("pool-main-udp.example")),
				exits:        []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
			})
			if p, allowed, reason := a.PlanFlow(1, "pool-main-udp.example:443", false); p != "proxy" || !slices.Contains(allowed, "proxy") {
				t.Fatalf("TCP PlanFlow=%q/%v/%q want proxy", p, allowed, reason)
			}
			if !a.UpstreamAuthorizedAttempt(1, "pool-main-udp.example:443", "proxy", false) {
				t.Fatal("TCP main proxy authorization denied with pool.allow only B")
			}
			assertMainNotInPool(t, a)
			p, allowed, reason := a.PlanFlow(2, "pool-main-udp.example:443", true)
			if tc.udp {
				if p != "proxy" || !slices.Contains(allowed, "proxy") || reason != "policy_primary" {
					t.Fatalf("UDP PlanFlow=%q/%v/%q want proxy/policy_primary", p, allowed, reason)
				}
				if !a.UpstreamAuthorizedAttempt(2, "pool-main-udp.example:443", "proxy", true) {
					t.Fatal("UDP main proxy denied after explicit udp=true")
				}
			} else {
				if p != "alt-b" || slicesContains(allowed, "proxy") {
					t.Fatalf("UDP PlanFlow=%q/%v/%q want alt-b without proxy", p, allowed, reason)
				}
				if a.UpstreamAuthorizedAttempt(2, "pool-main-udp.example:443", "proxy", true) {
					t.Fatal("UDP main proxy authorized with explicit udp=false")
				}
				if !a.UpstreamAuthorizedAttempt(2, "pool-main-udp.example:443", "alt-b", true) {
					t.Fatal("UDP alternate B denied")
				}
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "pool-main-udp.example", "port": json.Number("443"), "transport": "udp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if tc.udp {
				if out["route"] != "proxy" {
					t.Fatalf("UDP explain=%v want proxy", out)
				}
			} else {
				if out["route"] != "alt-b" {
					t.Fatalf("UDP explain=%v want alt-b", out)
				}
				view, _ := out["effective_policy"].(map[string]any)
				if skippedReason(view, "vpn") != "vpn_forbidden" {
					t.Fatalf("UDP explain skip=%q want vpn_forbidden view=%v", skippedReason(view, "vpn"), view)
				}
			}
		})
	}

	t.Run("sync-false-true-false", func(t *testing.T) {
		nodes := func(udp bool) []any {
			return []any{
				nodeA(udp),
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
			}
		}
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			auto:         auto,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes:        nodes(false),
			profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "node:B"}}, autoRule("pool-sync-udp.example")),
			exits:        []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
		})
		target := "pool-sync-udp.example:443"
		if p, _, _ := a.PlanFlow(1, target, true); p != "alt-b" {
			t.Fatalf("initial sync UDP PlanFlow=%q want alt-b", p)
		}
		assertMainNotInPool(t, a)
		patchCatalogNodesRegression30(t, s, nodes(true))
		assertMainNotInPool(t, a)
		if p, _, _ := a.PlanFlow(2, target, true); p != "proxy" {
			t.Fatalf("sync udp=true UDP PlanFlow=%q want proxy", p)
		}
		patchCatalogNodesRegression30(t, s, nodes(false))
		if p, allowed, _ := a.PlanFlow(3, target, true); p != "alt-b" || slicesContains(allowed, "proxy") {
			t.Fatalf("sync udp=false UDP PlanFlow=%q/%v want alt-b", p, allowed)
		}
	})

	t.Run("main-udp-sync-preserves-unrelated-trial", func(t *testing.T) {
		start := time.Unix(degradeBaseUnix, 0).UTC()
		trialClk := newFakeQualityClock(start)
		nodes := func(udp bool) []any {
			return []any{
				nodeA(udp),
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
			}
		}
		s, a, _ := policySession(t, policyOpts{
			qualityClock: trialClk,
			auto:         auto,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes:        nodes(false),
			profile: policyProfile(map[string]any{
				"strategies": []any{"node:B", "vpn"}, "failure_threshold": 1,
				"cooldown_seconds": 30, "return": true,
			}, autoRule("pool-trial.example")),
			exits: []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
		})
		target := "pool-trial.example:443"
		a.ObserveAt(a.Epoch(), target, "alt-b", true, false)
		trialClk.set(start.Add(31 * time.Second))
		if p, _, reason := a.PlanFlow(1, target, true); p != "alt-b" || reason != "policy_recovering" {
			t.Fatalf("initial trial PlanFlow=%q/%q want alt-b/policy_recovering", p, reason)
		}
		key, kerr := a.key(target, true)
		if kerr != nil {
			t.Fatal(kerr)
		}
		before := a.policyMemo.candidateSnapshot(key.String())["alt-b"].(map[string]any)["trial_until_ms"]
		if before == nil {
			t.Fatal("precondition missing alt-b trial reservation")
		}
		// The target policy uses node:B before VPN; make the catalog row for main A
		// change udp=false -> true. Only the main transport flag changes; the
		// unrelated alt-b recovery trial must remain pinned to flow 1.
		patchCatalogNodesRegression30(t, s, nodes(true))
		if a.mainOutboundUDPDisabled() {
			t.Fatal("main udp=true was not synchronized")
		}
		after := a.policyMemo.candidateSnapshot(key.String())["alt-b"].(map[string]any)["trial_until_ms"]
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("main udp sync changed unrelated trial before=%v after=%v", before, after)
		}
		if !a.UpstreamAuthorizedAttempt(1, target, "alt-b", true) {
			t.Fatal("main udp sync revoked active alt-b trial owner")
		}
		if a.UpstreamAuthorizedAttempt(2, target, "alt-b", true) {
			t.Fatal("main udp sync allowed competing flow into active alt-b trial")
		}
	})
}

func TestPOL179StaticExplainPolicyVPNFallbackRegression36(t *testing.T) {
	t.Run("nested-native-intersections", testPOL179StaticExplainNestedNativeProxy)
	fallbackPolicy := map[string]any{"strategies": []any{"direct", "vpn"}}
	profile := map[string]any{
		"policy": fallbackPolicy,
		"rules": []any{
			autoRule("bank.example", "sibling.example", "nativeblock.example"),
			map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
			map[string]any{"domains": []any{"blocked.example"}, "path": "block"},
			map[string]any{"process": "game.exe", "path": "direct"},
			map[string]any{"game_port": 24900, "path": "direct"},
		},
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": profile}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	native := []NativePolicyRule{
		{Action: "proxy", ExactDomains: []string{"bank.example"}},
		{Action: "proxy", ExactDomains: []string{"fixed.example"}},
		{Action: "block", ExactDomains: []string{"blocked.example"}},
		{Action: "block", ExactDomains: []string{"nativeblock.example"}},
	}
	s.publishExecutorOutboundCapabilitiesWithNative(false, nil, native)
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	allowed, _ := out["allowed"].([]string)
	if out["route"] != "proxy" || out["reason"] != "policy_failover" || !slices.Equal(allowed, []string{"proxy"}) {
		t.Fatalf("bank explain=%v want proxy/policy_failover/[proxy]", out)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "direct") != "direct_forbidden" || skippedReason(view, "vpn") != "" {
		t.Fatalf("bank effective_policy=%v want direct_forbidden only", view)
	}
	sibling, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "sibling.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if sibling["route"] != "direct" || sibling["reason"] != "policy_primary" {
		t.Fatalf("sibling explain=%v want direct/policy_primary", sibling)
	}
	fixed, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "fixed.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if fixed["route"] != "" {
		t.Fatalf("fixed direct under native proxy=%v want blocked", fixed)
	}
	nativeBlock, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "nativeblock.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if nativeBlock["route"] != "" || nativeBlock["reason"] != "blocked" {
		t.Fatalf("native block policy route=%v want blocked", nativeBlock)
	}
	for _, params := range []map[string]any{
		{"host": "bank.example", "port": json.Number("443"), "transport": "tcp", "process": "game.exe"},
		{"host": "bank.example", "port": json.Number("443"), "transport": "tcp", "game_port": json.Number("24900")},
	} {
		selector, perr := s.dispatch("reachability.explain", params)
		if perr != nil {
			t.Fatal(perr)
		}
		if selector["route"] != "" {
			t.Fatalf("process/game direct selector under native proxy=%v want blocked", selector)
		}
	}

	// Direct-only main cannot satisfy the VPN fallback.
	s.publishExecutorOutboundCapabilitiesWithNative(true, nil, native)
	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("direct-only main explain=%v want policy_exhausted", out)
	}
}

func TestPOL180SkippedPrimaryTrialReleasedRegression36(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	auto := degradeSwitchAuto(t)
	auto.Pool.Allow = []string{"A", "B"}
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		auto:         auto,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		},
		profile: policyProfile(map[string]any{
			"strategies": []any{"node:B", "vpn"}, "failure_threshold": 1,
			"cooldown_seconds": 30, "return": true,
		}, autoRule("pol180.example")),
		exits: []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
	})
	target := "pol180.example:443"
	a.ObserveAt(a.Epoch(), target, "alt-b", false, false)
	clk.set(start.Add(31 * time.Second))
	p, allowed, reason := a.PlanFlow(1, target, false)
	if p != "alt-b" || !slices.Contains(allowed, "alt-b") || reason != "policy_recovering" {
		t.Fatalf("initial trial PlanFlow=%q/%v/%q want alt-b recovering", p, allowed, reason)
	}
	key, err := a.key(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if state := a.policyMemo.candidateSnapshot(key.String())["alt-b"].(map[string]any); state == nil {
		t.Fatal("missing alt-b trial state")
	}

	// Revoke B before the relay dials; the flowproxy would emit ConnectSkipped.
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol180-revoke", st.Revision, map[string]any{
		"automation": map[string]any{"pool": map[string]any{"allow": []any{"A"}, "max_ready": 2}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if a.UpstreamAuthorizedAttempt(1, target, "alt-b", false) {
		t.Fatal("revoked alt-b was still authorized")
	}
	a.ReleaseUpstreamReservation(1, "alt-b")
	if got := a.policyMemo.candidateSnapshot(key.String()); got["alt-b"] != nil {
		if down, _ := got["alt-b"].(map[string]any)["trial_until_ms"]; down != nil {
			t.Fatalf("skipped primary trial kept TrialUntil: %+v", got["alt-b"])
		}
	}
	a.policyMemo.mu.Lock()
	_, ownerStill := a.policyMemo.owners[policyTrialKey{key: key.String(), tag: "alt-b"}]
	_, flowStill := a.policyMemo.flows[1]
	a.policyMemo.mu.Unlock()
	if ownerStill || flowStill {
		t.Fatalf("skipped primary reservation owner/flow retained: owner=%v flow=%v", ownerStill, flowStill)
	}

	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol180-restore", st.Revision, map[string]any{
		"automation": map[string]any{"pool": map[string]any{"allow": []any{"A", "B"}, "max_ready": 2}},
	}); perr != nil {
		t.Fatal(perr)
	}
	p, allowed, reason = a.PlanFlow(2, target, false)
	if p != "alt-b" || !slices.Contains(allowed, "alt-b") || reason != "policy_recovering" {
		t.Fatalf("restored primary PlanFlow=%q/%v/%q want immediate alt-b recovery trial", p, allowed, reason)
	}
}

func TestPOL180OrdinaryCloseKeepsPrimaryTrialPinnedRegression36(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	auto := degradeSwitchAuto(t)
	auto.Pool.Allow = []string{"A", "B"}
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		auto:         auto,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		},
		profile: policyProfile(map[string]any{
			"strategies": []any{"node:B", "vpn"}, "failure_threshold": 1,
			"cooldown_seconds": 30, "return": true,
		}, autoRule("pol180-close.example")),
		exits: []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
	})
	target := "pol180-close.example:443"
	a.ObserveAt(a.Epoch(), target, "alt-b", false, false)
	clk.set(start.Add(31 * time.Second))
	if p, _, reason := a.PlanFlow(1, target, false); p != "alt-b" || reason != "policy_recovering" {
		t.Fatalf("initial trial PlanFlow=%q/%q want alt-b/policy_recovering", p, reason)
	}
	key, err := a.key(target, false)
	if err != nil {
		t.Fatal(err)
	}
	a.ReleaseFlow(1)
	if got := a.policyMemo.candidateSnapshot(key.String())["alt-b"].(map[string]any)["trial_until_ms"]; got == nil {
		t.Fatal("ordinary close cleared used primary trial reservation")
	}
	if p, allowed, reason := a.PlanFlow(2, target, false); p == "alt-b" || slices.Contains(allowed, "alt-b") || p != "proxy" {
		t.Fatalf("competing flow during pinned primary trial=%q/%v/%q want proxy without alt-b", p, allowed, reason)
	}
}

func testPOL179StaticExplainNestedNativeProxy(t *testing.T) {
	server := func(t *testing.T, auto automation.Settings) *Server {
		t.Helper()
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		policy := map[string]any{"strategies": []any{"direct", "vpn"}}
		profile := map[string]any{
			"policy": policy,
			"rules": []any{
				map[string]any{"domains": []any{"example.org", "192.0.2.0/24"}, "path": "auto"},
			},
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = auto.ToMap()
			st.Data["reachability"] = map[string]any{"mode": "off"}
			st.Data["routing_profiles"] = map[string]any{"p": profile}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	explain := func(t *testing.T, s *Server, host string) map[string]any {
		t.Helper()
		out, perr := s.dispatch("reachability.explain", map[string]any{
			"host": host, "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		return out
	}
	assertRoute := func(t *testing.T, s *Server, host, route, reason string) {
		t.Helper()
		out := explain(t, s, host)
		if out["route"] != route || out["reason"] != reason {
			t.Fatalf("host=%s explain=%v want route=%q reason=%q", host, out, route, reason)
		}
	}
	narrow := []NativePolicyRule{
		{Action: "proxy", Prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.7/32")}},
		{Action: "proxy", ExactDomains: []string{"bank.example.org"}},
	}
	priority := []NativePolicyRule{
		{Action: "block", Prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")}},
		{Action: "proxy", Prefixes: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/25")}},
	}
	enabled := server(t, degradeSwitchAuto(t))
	enabled.publishExecutorOutboundCapabilitiesWithNative(false, nil, narrow)
	assertRoute(t, enabled, "bank.example.org", "proxy", "policy_failover")
	assertRoute(t, enabled, "www.example.org", "direct", "policy_primary")
	assertRoute(t, enabled, "192.0.2.7", "proxy", "policy_failover")
	assertRoute(t, enabled, "192.0.2.8", "direct", "policy_primary")
	bank := explain(t, enabled, "bank.example.org")
	if view, _ := bank["effective_policy"].(map[string]any); skippedReason(view, "direct") != "direct_forbidden" || skippedReason(view, "vpn") != "" {
		t.Fatalf("nested bank effective_policy=%v want direct_forbidden only", bank)
	}
	enabled.publishExecutorOutboundCapabilitiesWithNative(false, nil, priority)
	assertRoute(t, enabled, "192.0.2.1", "", "blocked")
	assertRoute(t, enabled, "192.0.2.2", "proxy", "policy_failover")
	assertRoute(t, enabled, "192.0.2.200", "direct", "policy_primary")

	noFallback := server(t, degradeAuto(t, map[string]any{"ask_before_switch": false, "fallback": false}))
	noFallback.publishExecutorOutboundCapabilitiesWithNative(false, nil, narrow)
	assertRoute(t, noFallback, "bank.example.org", "", "policy_exhausted")
	assertRoute(t, noFallback, "www.example.org", "direct", "policy_primary")
	assertRoute(t, noFallback, "192.0.2.7", "", "policy_exhausted")
	assertRoute(t, noFallback, "192.0.2.8", "direct", "policy_primary")
	noFallback.publishExecutorOutboundCapabilitiesWithNative(false, nil, priority)
	assertRoute(t, noFallback, "192.0.2.1", "", "blocked")
	assertRoute(t, noFallback, "192.0.2.2", "", "policy_exhausted")
	assertRoute(t, noFallback, "192.0.2.200", "direct", "policy_primary")

	directOnly := server(t, degradeSwitchAuto(t))
	directOnly.publishExecutorOutboundCapabilitiesWithNative(true, nil, narrow)
	assertRoute(t, directOnly, "bank.example.org", "", "policy_exhausted")
	assertRoute(t, directOnly, "www.example.org", "direct", "policy_primary")
	assertRoute(t, directOnly, "192.0.2.7", "", "policy_exhausted")
	assertRoute(t, directOnly, "192.0.2.8", "direct", "policy_primary")
}
