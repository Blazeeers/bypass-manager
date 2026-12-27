package daemon

import (
	"testing"
	"time"
)

func TestPOL174CatalogUpdatePreservesUnrelatedPolicyEvidenceRegression34(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	nodesA := []any{
		map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
	}
	nodesAC := append(append([]any{}, nodesA...),
		map[string]any{"id": "C", "name": "C", "endpoint": "127.0.0.1:2"})

	t.Run("disabled-recovery-survives-unrelated-add", func(t *testing.T) {
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes:        nodesA,
			profile: policyProfile(map[string]any{
				"strategies": []any{"direct", "vpn"}, "failure_threshold": 1,
				"cooldown_seconds": 5, "return": false,
			}, autoRule("catalog-direct.example")),
		})
		target := "catalog-direct.example:443"
		a.ObserveAt(a.Epoch(), target, "direct", false, false)
		key, err := a.key(target, false)
		if err != nil {
			t.Fatal(err)
		}
		before := a.policyMemo.snapshot(key.String())
		if before == nil || !before.Candidates["direct"].Down {
			t.Fatalf("precondition direct failure not recorded: %+v", before)
		}
		if p, allowed, _ := a.PlanFlow(1, target, false); p != "proxy" || slicesContains(allowed, "direct") {
			t.Fatalf("before catalog update PlanFlow=%q/%v want proxy", p, allowed)
		}
		patchCatalogNodesRegression30(t, s, nodesAC)
		if p, allowed, _ := a.PlanFlow(2, target, false); p != "proxy" || slicesContains(allowed, "direct") {
			t.Fatalf("after unrelated catalog add PlanFlow=%q/%v want proxy", p, allowed)
		}
		after := a.policyMemo.snapshot(key.String())
		if after == nil || !after.Candidates["direct"].Down || after.Candidates["direct"].Failures != before.Candidates["direct"].Failures {
			t.Fatalf("unrelated catalog update cleared direct evidence before=%+v after=%+v", before, after)
		}
	})

	t.Run("active-trial-owner-survives-unrelated-add", func(t *testing.T) {
		start := time.Unix(degradeBaseUnix, 0).UTC()
		trialClk := newFakeQualityClock(start)
		s, a, _ := policySession(t, policyOpts{
			qualityClock: trialClk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes:        nodesA,
			profile: policyProfile(map[string]any{
				"strategies": []any{"direct", "vpn"}, "failure_threshold": 1,
				"cooldown_seconds": 5, "return": true, "recovery_successes": 2,
			}, autoRule("catalog-trial.example")),
		})
		target := "catalog-trial.example:443"
		trialClk.set(start.Add(time.Second))
		a.ObserveAt(a.Epoch(), target, "direct", false, false)
		trialClk.set(start.Add(7 * time.Second))
		p, allowed, reason := a.PlanFlow(1, target, false)
		if p != "direct" || !slicesContains(allowed, "direct") || reason != "policy_recovering" {
			t.Fatalf("trial precondition PlanFlow=%q/%v/%q want direct recovering", p, allowed, reason)
		}
		patchCatalogNodesRegression30(t, s, nodesAC)
		p2, allowed2, _ := a.PlanFlow(2, target, false)
		if p2 != "proxy" || slicesContains(allowed2, "direct") {
			t.Fatalf("competitor flow after catalog add PlanFlow=%q/%v want proxy without direct", p2, allowed2)
		}
		if !a.UpstreamAuthorizedAttempt(1, target, "direct", false) {
			t.Fatal("catalog update revoked active trial owner authorization")
		}
		if a.UpstreamAuthorizedAttempt(2, target, "direct", false) {
			t.Fatal("catalog update allowed competitor into active trial")
		}
		a.policyMemo.mu.Lock()
		flows, owners := len(a.policyMemo.flows), len(a.policyMemo.owners)
		a.policyMemo.mu.Unlock()
		if flows == 0 || owners == 0 {
			t.Fatalf("active trial reservation lost: flows=%d owners=%d", flows, owners)
		}
	})

	t.Run("changed-exit-invalidates-only-its-tag", func(t *testing.T) {
		nodeB := func(protocols []any) map[string]any {
			return map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": protocols, "udp": true}
		}
		s, a, _ := policySession(t, policyOpts{
			qualityClock: newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()),
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes:        []any{nodesA[0], nodeB([]any{"tcp", "udp"})},
			profile:      policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("catalog-exit.example")),
			exits:        []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
		})
		target := "catalog-exit.example:443"
		a.ObserveAt(a.Epoch(), target, "proxy", false, false)
		a.ObserveAt(a.Epoch(), target, "alt-b", false, false)
		key, err := a.key(target, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := a.policyMemo.candidateSnapshot(key.String()); len(got) != 2 || got["proxy"] == nil || got["alt-b"] == nil {
			t.Fatalf("precondition candidate evidence=%+v want proxy+alt-b", got)
		}
		patchCatalogNodesRegression30(t, s, []any{nodesA[0], nodeB([]any{"udp"})})
		got := a.policyMemo.candidateSnapshot(key.String())
		if got["alt-b"] != nil {
			t.Fatalf("changed exit B evidence not invalidated: %+v", got)
		}
		if got["proxy"] == nil {
			t.Fatalf("unrelated main VPN proxy evidence was cleared: %+v", got)
		}
	})
}
