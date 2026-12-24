package daemon

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL12RecoveryTrialSurvivesFlowReleaseRegression30(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	for _, tc := range []struct {
		name       string
		partial    bool
		zeroTarget bool
	}{
		{name: "zero-success", zeroTarget: true},
		{name: "partial-success", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(start)
			_, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				profile: policyProfile(map[string]any{
					"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5,
					"return": true, "recovery_successes": 2,
				}, autoRule("retain-trial.example", "zero-trial.example")),
			})
			target := "retain-trial.example:443"
			if tc.zeroTarget {
				target = "zero-trial.example:443"
			}
			a.ObserveAt(a.Epoch(), target, "direct", false, false)
			clk.set(start.Add(6 * time.Second))
			if p, allowed, _ := a.PlanFlow(1, target, false); p != "direct" || !slicesContains(allowed, "direct") {
				t.Fatalf("initial recovery plan=%q/%v want direct trial", p, allowed)
			}
			if tc.partial {
				a.BindFlowUpstream(1, "direct")
				a.ObserveAt(a.Epoch(), target, "direct", false, true)
			}
			a.ReleaseFlow(1)
			clk.set(start.Add(7 * time.Second))
			if p, allowed, _ := a.PlanFlow(2, target, false); p != "proxy" || slicesContains(allowed, "direct") {
				t.Fatalf("after close=%q/%v want proxy with active trial retained", p, allowed)
			}
			a.ReleaseFlow(2)
			clk.set(start.Add(12 * time.Second))
			p, allowed, reason := a.PlanFlow(3, target, false)
			if p != "direct" || !slicesContains(allowed, "direct") || reason != "policy_recovering" {
				t.Fatalf("after trial expiry=%q/%v/%q want new bounded direct trial", p, allowed, reason)
			}
			if tc.partial {
				a.BindFlowUpstream(3, "direct")
				a.ObserveAt(a.Epoch(), target, "direct", false, true)
				a.ReleaseFlow(3)
				if p, allowed, reason := a.PlanFlow(4, target, false); p != "direct" || !slicesContains(allowed, "direct") || reason != "policy_primary" {
					t.Fatalf("after recovery threshold=%q/%v/%q want direct/policy_primary", p, allowed, reason)
				}
			}
		})
	}
}

func TestPOL12UsedSecondaryTrialSurvivesFlowReleaseRegression30(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5,
			"return": true, "recovery_successes": 2,
		}, autoRule("used-secondary.example")),
	})
	target := "used-secondary.example:443"
	a.ObserveAt(a.Epoch(), target, "proxy", false, false)
	clk.set(start.Add(6 * time.Second))
	p, allowed, _ := a.PlanFlow(1, target, false)
	if p != "direct" || !slicesContains(allowed, "proxy") {
		t.Fatalf("initial secondary trial=%q/%v want direct with recovering proxy", p, allowed)
	}
	a.BindFlowUpstream(1, "proxy")
	a.ObserveAt(a.Epoch(), target, "proxy", false, true)
	a.ReleaseFlow(1)

	clk.set(start.Add(7 * time.Second))
	p, allowed, _ = a.PlanFlow(2, target, false)
	if p != "direct" || slicesContains(allowed, "proxy") {
		t.Fatalf("used secondary after close=%q/%v want direct until trial expiry", p, allowed)
	}
	clk.set(start.Add(12 * time.Second))
	if _, allowed, _ := a.PlanFlow(3, target, false); !slicesContains(allowed, "proxy") {
		t.Fatalf("used secondary after expiry=%v want new proxy trial", allowed)
	}
}

func TestPOL162BroaderRawProxyProtectsVPNChildRegression30(t *testing.T) {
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
				st.Data["xray_routes"] = map[string]any{"example.org": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules":  []any{autoRule("bank.example.org")},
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
			var bank *config.ProfileRoute
			var rawParent *config.ProfileRoute
			for i := range in.ProfileRoutes {
				r := &in.ProfileRoutes[i]
				if r.Target == "bank.example.org" && !r.Raw {
					bank = r
				}
				if r.Target == "example.org" && r.Raw {
					rawParent = r
				}
			}
			if bank == nil || rawParent == nil {
				t.Fatalf("missing resolved routes bank=%v raw=%v routes=%+v", bank, rawParent, in.ProfileRoutes)
			}
			if rawParent.RequiresVPN || rawParent.FallbackDirect {
				t.Fatalf("broader raw proxy widened/fallback=%+v", *rawParent)
			}
			if bank.Path != "proxy" || !bank.RequiresVPN || bank.FallbackDirect {
				t.Fatalf("child=%+v want proxy RequiresVPN without fallback", *bank)
			}
			if got := firstRoutePath(in.ProfileRoutes, "mail.example.org"); got != "proxy" {
				t.Fatalf("sibling first route=%q want proxy routes=%+v", got, in.ProfileRoutes)
			}
			if mode == "off" {
				return
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			if p, _, reason := a.PlanFlow(1, "bank.example.org:443", false); p != "proxy" || reason != "policy_primary" {
				t.Fatalf("bank PlanFlow=%q/%q want proxy/policy_primary", p, reason)
			}
			if p, _, reason := a.PlanFlow(2, "mail.example.org:443", false); p != "proxy" || reason != "policy_forced" {
				t.Fatalf("sibling PlanFlow=%q/%q want proxy/policy_forced", p, reason)
			}
		})
	}
}

func patchCatalogNodesRegression30(t *testing.T, s *Server, nodes []any) {
	t.Helper()
	saved, err := s.store.Save(func(st *storage.State) {
		st.Data["catalog"] = map[string]any{"rev": json.Number("2"), "nodes": nodes}
	})
	if err != nil {
		t.Fatal(err)
	}
	s.syncLiveCatalog(saved)
}

func alternateExitByIDRegression30(a *AdaptiveSession, id string) (AlternateExit, bool) {
	for _, x := range a.altSnapshot().candidates {
		if x.ID == id {
			return x, true
		}
	}
	return AlternateExit{}, false
}

func TestPOL164CatalogSyncRebuildsEligibleExitsRegression30(t *testing.T) {
	noDial := func(context.Context, string, string) (net.Conn, error) {
		return nil, context.Canceled
	}

	t.Run("absent-added-requested-uninstalled", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("added.example")),
		})
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || x.Alias != "alias-b" || x.Tag != "" || !slicesContains(x.Protocols, "udp") {
			t.Fatalf("added requested exit=%+v ok=%v want uninstalled alias-b tcp/udp", x, ok)
		}
		p, allowed, reason := a.PlanFlow(1, "added.example:443", false)
		if p != "proxy" || slicesContains(allowed, "alt-b") {
			t.Fatalf("uninstalled new exit selected=%q/%v/%q", p, allowed, reason)
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "added.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		view, _ := out["effective_policy"].(map[string]any)
		if got := skippedReason(view, "node:B"); got != "node_unavailable" {
			t.Fatalf("added uninstalled skipped=%q want node_unavailable out=%v", got, out)
		}
		if _, ok := alternateExitByIDRegression30(a, "B"); !ok {
			t.Fatal("new uninstalled exit disappeared before explicit configure")
		}
		x.Tag = "alt-b"
		a.ConfigureExits([]AlternateExit{x}, noDial)
		if p, _, reason := a.PlanFlow(2, "added.example:443", false); p != "alt-b" || reason != "policy_primary" {
			t.Fatalf("explicitly configured added exit=%q/%q want alt-b/policy_primary", p, reason)
		}
	})

	t.Run("absent-added-configured-owned", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("restore-added.example")),
			exits:   []AlternateExit{{ID: "B", Tag: "alt-backup", Protocols: []string{"tcp", "udp"}}},
		})
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || x.Tag != "alt-backup" || x.Alias != "alias-b" || !slicesContains(x.Protocols, "udp") {
			t.Fatalf("configured newly added exit=%+v ok=%v want alt-backup/alias-b", x, ok)
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "restore-added.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		view, _ := out["effective_policy"].(map[string]any)
		if got := skippedReason(view, "node:B"); got == "node_unauthorized" || got == "node_unavailable" {
			t.Fatalf("configured added exit still skipped=%q out=%v", got, out)
		}
		if p, _, reason := a.PlanFlow(1, "restore-added.example:443", false); p != "alt-backup" || reason != "policy_primary" {
			t.Fatalf("configured added exit PlanFlow=%q/%q want alt-backup/policy_primary", p, reason)
		}
	})

	t.Run("owned-removed-then-restored", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("owned.example")),
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, noDial)
		if p, _, _ := a.PlanFlow(1, "owned.example:443", false); p != "alt-b" {
			t.Fatalf("precondition owned exit=%q want alt-b", p)
		}
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
		})
		if _, ok := alternateExitByIDRegression30(a, "B"); ok {
			t.Fatal("removed owned exit remained active")
		}
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || x.Tag != "alt-b" || x.Alias != "alias-b" || !slicesContains(x.Protocols, "udp") {
			t.Fatalf("restored owned exit=%+v ok=%v want tagged alt-b/alias-b", x, ok)
		}
		if p, _, reason := a.PlanFlow(2, "owned.example:443", false); p != "alt-b" || reason != "policy_primary" {
			t.Fatalf("restored owned exit PlanFlow=%q/%q want alt-b/policy_primary", p, reason)
		}
	})

	t.Run("package-restored", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true, "package_ok": true},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("package.example")),
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, noDial)
		nodeB := func(packageOK bool) map[string]any {
			return map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true, "package_ok": packageOK}
		}
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"}, nodeB(false),
		})
		if _, ok := alternateExitByIDRegression30(a, "B"); ok {
			t.Fatal("package_ok=false exit remained active")
		}
		if p, _, _ := a.PlanFlow(1, "package.example:443", false); p != "proxy" {
			t.Fatalf("package_ok=false PlanFlow=%q want proxy", p)
		}
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"}, nodeB(true),
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || x.Tag != "alt-b" || x.Alias != "alias-b" {
			t.Fatalf("package_ok=true restored exit=%+v ok=%v", x, ok)
		}
		if p, _, reason := a.PlanFlow(2, "package.example:443", false); p != "alt-b" || reason != "policy_primary" {
			t.Fatalf("package restored PlanFlow=%q/%q want alt-b/policy_primary", p, reason)
		}
	})

	t.Run("expiry-expanded", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp"},
					"package_expires_at": "2030-01-01T00:00:00Z"},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("expiry.example")),
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp"}}}, noDial)
		expanded := time.Date(2099, 6, 1, 0, 0, 0, 0, time.UTC)
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp"},
				"package_expires_at": expanded.Format(time.RFC3339)},
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || x.Tag != "alt-b" || !x.expires.Equal(expanded) {
			t.Fatalf("expanded expiry exit=%+v ok=%v want expires=%v", x, ok, expanded)
		}
		if p, _, reason := a.PlanFlow(1, "expiry.example:443", false); p != "alt-b" || reason != "policy_primary" {
			t.Fatalf("expanded expiry PlanFlow=%q/%q want alt-b/policy_primary", p, reason)
		}
	})

	t.Run("transport-revalidated", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			nodes: []any{
				map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
				map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
			},
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("transport.example")),
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, noDial)
		patchCatalogNodesRegression30(t, s, []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"udp"}, "udp": true},
		})
		x, ok := alternateExitByIDRegression30(a, "B")
		if !ok || len(x.Protocols) != 1 || x.Protocols[0] != "udp" {
			t.Fatalf("transport-updated exit=%+v ok=%v want udp-only", x, ok)
		}
		if p, allowed, _ := a.PlanFlow(1, "transport.example:443", false); p != "proxy" || slicesContains(allowed, "alt-b") {
			t.Fatalf("TCP flow used UDP-only exit: %q/%v", p, allowed)
		}
		if p, _, reason := a.PlanFlow(2, "transport.example:443", true); p != "alt-b" || reason != "policy_primary" {
			t.Fatalf("UDP flow PlanFlow=%q/%q want alt-b/policy_primary", p, reason)
		}
	})
}
