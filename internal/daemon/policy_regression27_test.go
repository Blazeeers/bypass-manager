package daemon

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL175NativeProxyBeforeExhaustionRegression35(t *testing.T) {
	for _, strategies := range [][]any{
		{"direct", "vpn"},
		{"vpn", "direct"},
	} {
		name := strategies[0].(string) + "-first"
		t.Run(name, func(t *testing.T) {
			start := time.Unix(degradeBaseUnix, 0).UTC()
			clk := newFakeQualityClock(start)
			s, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: policyProfile(map[string]any{
					"strategies": strategies, "failure_threshold": 1, "cooldown_seconds": 30,
					"return": true, "exhaustion": "last",
				}, autoRule("policy-last.example")),
			})
			a.SetNativePolicyRules([]NativePolicyRule{{Action: "proxy", ExactDomains: []string{"policy-last.example"}}})
			target := "policy-last.example:443"
			a.ObserveAt(a.Epoch(), target, "proxy", false, false)
			clk.set(start.Add(time.Second))

			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "policy-last.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" || out["reason"] != "policy_exhausted_last" {
				t.Fatalf("explain before plan=%v want proxy/policy_exhausted_last", out)
			}
			if allowed, _ := out["allowed"].([]string); !slices.Equal(allowed, []string{"proxy"}) {
				t.Fatalf("explain allowed=%v want [proxy]", out["allowed"])
			}
			view, _ := out["effective_policy"].(map[string]any)
			if skippedReason(view, "direct") != "direct_forbidden" {
				t.Fatalf("native proxy did not exclude direct before evaluator: %v", view)
			}
			if skippedReason(view, "vpn") != "cooldown" {
				t.Fatalf("failed VPN trial skip=%q want cooldown view=%v", skippedReason(view, "vpn"), view)
			}

			p, allowed, reason := a.PlanFlow(1, target, false)
			if p != "proxy" || !slices.Equal(allowed, []string{"proxy"}) || reason != "policy_exhausted_last" {
				t.Fatalf("owner PlanFlow=%q/%v/%q want proxy/[proxy]/policy_exhausted_last", p, allowed, reason)
			}
			if p2, allowed2, reason2 := a.PlanFlow(2, target, false); p2 != "" || len(allowed2) != 0 || reason2 != "policy_exhausted" {
				t.Fatalf("competing flow=%q/%v/%q want policy_exhausted block", p2, allowed2, reason2)
			}
			if !a.UpstreamAuthorizedAttempt(1, target, "proxy", false) {
				t.Fatal("active trial owner was denied proxy authorization")
			}
			if a.UpstreamAuthorizedAttempt(2, target, "proxy", false) {
				t.Fatal("competing flow was authorized into active trial")
			}
		})
	}
}

func TestPOL176TrialPinnedLRUEvictionRegression35(t *testing.T) {
	policy := routing.ProfilePolicy{
		Strategies: []string{"direct", "vpn"}, FailureThreshold: 1, CooldownSeconds: 5,
	}
	opts := routing.PolicyOptions{AllowFallback: true, UseState: true}
	caps := routing.PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}

	t.Run("max2-oldest-pinned-trial-survives", func(t *testing.T) {
		m := newPolicyMemory()
		m.max = 2
		now := time.Unix(1000, 0).UTC()
		m.record("A", "direct", false, now, policy, opts)
		now = now.Add(6 * time.Second)
		dec := m.evaluateFlow(1, "A", policy, caps, opts, now, true)
		if dec.Primary != "direct" || dec.Reason != "policy_recovering" {
			t.Fatalf("initial trial=%q/%q want direct/policy_recovering", dec.Primary, dec.Reason)
		}
		if decB := m.evaluateFlow(2, "B", policy, caps, opts, now, true); decB.Primary != "direct" {
			t.Fatalf("B evaluation=%q want direct", decB.Primary)
		}
		if decC := m.evaluateFlow(3, "C", policy, caps, opts, now, true); decC.Primary != "direct" {
			t.Fatalf("C evaluation=%q want direct", decC.Primary)
		}
		m.mu.Lock()
		aState, aOK := m.entries["A"]
		_, bOK := m.entries["B"]
		_, cOK := m.entries["C"]
		m.mu.Unlock()
		if !aOK || !cOK || bOK {
			t.Fatalf("entries after pressure A=%v B=%v C=%v want A+C", aOK, bOK, cOK)
		}
		if !aState.Candidates["direct"].TrialUntil.After(now) {
			t.Fatalf("pinned trial lost under pressure: %+v", aState.Candidates["direct"])
		}
		competing := m.evaluateFlow(4, "A", policy, caps, opts, now, true)
		if competing.Primary != "proxy" || slices.Contains(competing.Allowed, "direct") {
			t.Fatalf("competing flow during pinned trial=%q/%v want proxy only", competing.Primary, competing.Allowed)
		}
		owner := m.evaluateFlowDetached(1, "A", policy, caps, opts, now)
		if owner.Primary != "direct" || !slices.Contains(owner.Allowed, "direct") {
			t.Fatalf("trial owner detached=%q/%v want direct permitted", owner.Primary, owner.Allowed)
		}
	})

	t.Run("max1-all-pinned-evaluate-record-and-expiry-equality", func(t *testing.T) {
		m := newPolicyMemory()
		m.max = 1
		now := time.Unix(2000, 0).UTC()
		m.record("A", "direct", false, now, policy, opts)
		now = now.Add(6 * time.Second)
		if dec := m.evaluateFlow(1, "A", policy, caps, opts, now, true); dec.Primary != "direct" {
			t.Fatalf("A trial=%q want direct", dec.Primary)
		}
		if decB := m.evaluateFlow(2, "B", policy, caps, opts, now, true); decB.Primary != "direct" {
			t.Fatalf("all-pinned new key B=%q want direct without storing", decB.Primary)
		}
		m.mu.Lock()
		entryCount := len(m.entries)
		_, bStored := m.entries["B"]
		m.mu.Unlock()
		if entryCount != 1 || bStored {
			t.Fatalf("all-pinned evaluation exceeded bound: count=%d B=%v", entryCount, bStored)
		}
		m.record("C", "direct", false, now, policy, opts)
		m.mu.Lock()
		entryCount = len(m.entries)
		_, cStored := m.entries["C"]
		aState := m.entries["A"]
		m.mu.Unlock()
		if entryCount != 1 || cStored || aState == nil {
			t.Fatalf("all-pinned record changed bound or victim: count=%d C=%v A=%v", entryCount, cStored, aState != nil)
		}
		if !aState.Candidates["direct"].TrialUntil.After(now) {
			t.Fatalf("all-pinned record cleared active trial: %+v", aState.Candidates["direct"])
		}
		expiry := now.Add(5 * time.Second)
		if decC := m.evaluateFlow(3, "C", policy, caps, opts, expiry, true); decC.Primary != "direct" {
			t.Fatalf("expiry-equality new key C=%q want direct", decC.Primary)
		}
		m.mu.Lock()
		_, aStored := m.entries["A"]
		_, cStored = m.entries["C"]
		entryCount = len(m.entries)
		m.mu.Unlock()
		if entryCount != 1 || aStored || !cStored {
			t.Fatalf("expiry equality did not admit next key: count=%d A=%v C=%v", entryCount, aStored, cStored)
		}
	})
}

func TestPOL177LegacyFallbackPatchRefreshesLiveAutomationRegression35(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		// Legacy state: no automation key yet.
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 30},
			"rules":  []any{autoRule("legacy-fallback.example")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	if _, ok := st.Data["automation"]; ok {
		t.Fatal("precondition automation key present")
	}
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if !effectiveBool(a.switches(), automation.SwitchFallback) {
		t.Fatal("precondition live fallback false, want legacy default true")
	}
	if _, perr := patchSettings(t, s, "pol177-fallback-off", st.Revision, map[string]any{"xray_stream_fallback": false}); perr != nil {
		t.Fatal(perr)
	}
	if effectiveBool(a.switches(), automation.SwitchFallback) {
		t.Fatal("live session did not refresh migrated fallback=false switch")
	}
	stAfter, _ := s.store.Load()
	if _, ok := stAfter.Data["automation"]; !ok {
		t.Fatal("migration did not persist automation object")
	}
	target := "legacy-fallback.example:443"
	a.ObserveAt(a.Epoch(), target, "direct", false, false)
	p, allowed, reason := a.PlanFlow(1, target, false)
	if p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("fallback=false PlanFlow=%q/%v/%q want policy_exhausted", p, allowed, reason)
	}
	if a.UpstreamAuthorizedAttempt(1, target, "proxy", false) {
		t.Fatal("fallback=false still authorized proxy promotion")
	}
}

func TestPOL78InactiveTGWSProbePermissionsRegression35(t *testing.T) {
	rule := func(withPolicy bool) map[string]any {
		r := map[string]any{"service": "telegram", "path": "tgws"}
		if withPolicy {
			r["policy"] = map[string]any{"strategies": []any{"tgws", "vpn"}}
		}
		return r
	}
	autoOff, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "select_path": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, withPolicy := range []bool{false, true} {
		name := "fresh/no-policy"
		if withPolicy {
			name = "fresh/rule-policy"
		}
		t.Run(name, func(t *testing.T) {
			s, a, _ := policySession(t, policyOpts{
				auto:    autoOff,
				reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: policyProfile(nil, rule(withPolicy)),
			})
			key, kerr := a.key("telegram.org:443", false)
			if kerr != nil {
				t.Fatal(kerr)
			}
			if a.probePathAllowed(key, domainreach.PathDirect) {
				t.Fatal("inactive/fresh TGWS allowed direct probe")
			}
			if !a.probePathAllowed(key, domainreach.PathProxy) {
				t.Fatal("inactive/fresh TGWS denied proxy probe")
			}
			st, _ := s.store.Load()
			hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
			if hp.routeAllowed("telegram.org", false) {
				t.Fatal("health/audit authorized direct probe for TGWS")
			}
			if !hp.routeAllowed("telegram.org", true) {
				t.Fatal("health/audit denied proxy probe for TGWS")
			}
		})
	}

	t.Run("live-select-path-off", func(t *testing.T) {
		s, a, _ := policySession(t, policyOpts{
			reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile: policyProfile(nil, rule(true)),
		})
		key, kerr := a.key("telegram.org:443", false)
		if kerr != nil {
			t.Fatal(kerr)
		}
		if a.probePathAllowed(key, domainreach.PathDirect) {
			t.Fatal("active TGWS allowed direct before deactivation")
		}
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, "pol78-select-off", st.Revision, map[string]any{
			"automation": map[string]any{"overrides": map[string]any{
				"ask_before_switch": false, "select_path": false,
			}},
		}); perr != nil {
			t.Fatal(perr)
		}
		if effectiveBool(a.switches(), automation.SwitchSelectPath) {
			t.Fatal("live select_path=false patch not applied")
		}
		if a.probePathAllowed(key, domainreach.PathDirect) {
			t.Fatal("deactivated adaptive TGWS retained direct probe permission")
		}
		if !a.probePathAllowed(key, domainreach.PathProxy) {
			t.Fatal("deactivated adaptive TGWS denied legacy proxy probe")
		}
	})
}
