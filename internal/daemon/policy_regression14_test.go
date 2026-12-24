package daemon

import (
	"context"
	"encoding/json"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/service/zapret2"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL107StaticBlockPolicyReasonRegression14(t *testing.T) {
	for _, mode := range []string{"live", "static"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"auto.example"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct"}},
					},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			s.saveLayers(routing.Layers{User: map[string]routing.Path{"auto.example": routing.PathBlock}})
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if got := firstRoutePath(in.ProfileRoutes, "auto.example"); got != "block" {
				t.Fatalf("engine route=%q want block routes=%+v", got, in.ProfileRoutes)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			primary, allowed, reason := a.PlanFlow(1, "auto.example:443", false)
			if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" {
				t.Fatalf("PlanFlow=%q/%v/%q want empty/policy_exhausted", primary, allowed, reason)
			}
			if mode == "static" {
				a.Retire()
			} else {
				defer a.Retire()
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "auto.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "" || out["reason"] != "policy_exhausted" {
				t.Fatalf("explain route=%v reason=%v want empty/policy_exhausted out=%v", out["route"], out["reason"], out)
			}
			if mode == "live" {
				view, _ := out["effective_policy"].(map[string]any)
				if view == nil || view["primary"] != "" || view["reason"] != "policy_exhausted" {
					t.Fatalf("live effective_policy=%v", out)
				}
			}
		})
	}
}

func TestPOL38VPNFirstQualityNoOpRegression14(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}}, autoRule("vpnfirst.example")),
	})
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "vpnfirst.example:443")
	tr := a.qualityTracker()
	t0 := warmAndDegradeDirect(t, clk, a, key)
	if p, allowed, reason := a.PlanFlow(1, "vpnfirst.example:443", false); p != "proxy" || len(allowed) == 0 || reason != "policy_primary" {
		t.Fatalf("before recovery PlanFlow=%q/%v/%q", p, allowed, reason)
	}
	if a.switchBud.SwitchCount(clk.now()) != 0 {
		t.Fatalf("degradation charged switch budget: %d", a.switchBud.SwitchCount(clk.now()))
	}
	t1 := feedDownload(t, clk, tr, key, t0.Add(qualityDegradeHold-15*time.Second), 15, degradeGoodRate, true)
	a.evaluateQuality(t1)
	t2 := feedDownload(t, clk, tr, key, t0.Add(qualityDegradeHold), 15, degradeGoodRate, true)
	a.evaluateQuality(t2)
	if got := eventsOfType(busEvents(sub), "quality.recovered"); len(got) != 0 {
		t.Fatalf("VPN-first policy emitted quality.recovered: %v", got)
	}
	if a.switchBud.SwitchCount(clk.now()) != 0 {
		t.Fatalf("recovery charged switch budget: %d", a.switchBud.SwitchCount(clk.now()))
	}
	if p, _, reason := a.PlanFlow(2, "vpnfirst.example:443", false); p != "proxy" || reason != "policy_primary" {
		t.Fatalf("after recovery PlanFlow=%q/%q", p, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "vpnfirst.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_primary" {
		t.Fatalf("after recovery explain=%v", out)
	}
}

func TestPOL95DynamicTGWSPolicyIgnoresPersistedProxyRegression14(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy := map[string]any{
		"strategies": []any{"tgws", "vpn", "node:backup"}, "failure_threshold": 1,
		"cooldown_seconds": 5, "return": true, "recovery_successes": 1,
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"service": "telegram", "path": "tgws", "policy": policy},
			map[string]any{"domains": []any{"other.example"}, "path": "auto", "policy": policy},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{Audit: []routing.Override{{Domain: "telegram.org", Path: routing.PathProxy, Source: routing.SourceAudit}}})
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(in.ProfileRoutes, "telegram.org"); got != "adaptive" {
		t.Fatalf("compiled telegram route=%q want adaptive routes=%+v", got, in.ProfileRoutes)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	a.ConfigureExits([]AlternateExit{{ID: "backup", Tag: "alt-backup", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	})
	// Wait: tcp dial fail would not matter for PlanFlow; no actual dial here.
	if p, _, reason := a.PlanFlow(1, "telegram.org:443", false); p != "proxy" || reason != "policy_failover" {
		t.Fatalf("initial telegram PlanFlow=%q/%q want proxy/policy_failover", p, reason)
	}
	if p, _, _ := a.PlanFlow(2, "other.example:443", false); p != "proxy" {
		t.Fatalf("initial other PlanFlow=%q want proxy", p)
	}
	a.ObserveAt(a.Epoch(), "telegram.org:443", "proxy", false, false)
	if p, allowed, _ := a.PlanFlow(3, "telegram.org:443", false); p != "alt-backup" || len(allowed) == 0 || allowed[0] != "alt-backup" {
		t.Fatalf("telegram failover=%q/%v want alt-backup", p, allowed)
	}
	if p, _, _ := a.PlanFlow(4, "other.example:443", false); p != "proxy" {
		t.Fatalf("sibling affected by telegram failure: %q", p)
	}
}

func TestPOL117CatalogCommitInvalidatesStaleExitsRegression14(t *testing.T) {
	run := func(t *testing.T, replaceBackup bool) (*AdaptiveSession, *Server, *storage.State) {
		t.Helper()
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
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
		exits, _ := a.AlternateExits()
		var configured []AlternateExit
		for _, x := range exits {
			if x.ID == "backup" {
				x.Tag = "alt-backup"
				configured = append(configured, x)
			}
		}
		if len(configured) != 1 {
			t.Fatalf("backup not configured: %+v", exits)
		}
		a.ConfigureExits(configured, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			return nil, context.Canceled
		})
		if p, _, _ := a.PlanFlow(1, "auto.example:443", false); p != "alt-backup" {
			t.Fatalf("precondition primary=%q want alt-backup", p)
		}
		// Catalog commit: remove backup or remap its endpoint.
		nodes := `[{"id":"A","name":"A","endpoint":"127.0.0.1:1"}]`
		if replaceBackup {
			nodes = `[{"id":"A","name":"A","endpoint":"127.0.0.1:1"},{"id":"backup","name":"backup","endpoint":"external:backup-new-alias"}]`
		}
		src := writeCatalogSource(t, `{"rev":2,"nodes":`+nodes+`}`)
		jobID, _ := startCatalogUpdate(t, s, "pol117-"+map[bool]string{true: "remap", false: "remove"}[replaceBackup], src, int(st.Revision))
		if job := waitJob(t, s, jobID); job["state"] != "succeeded" {
			t.Fatalf("catalog.update job=%v", job)
		}
		st2, _ := s.store.Load()
		return a, s, st2
	}

	for _, replace := range []bool{false, true} {
		name := "removal"
		if replace {
			name = "endpoint-reassignment"
		}
		t.Run(name, func(t *testing.T) {
			a, s, _ := run(t, replace)
			defer a.Retire()
			p, allowed, reason := a.PlanFlow(2, "auto.example:443", false)
			if p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_failover" {
				t.Fatalf("after catalog update PlanFlow=%q/%v/%q want proxy fallback", p, allowed, reason)
			}
			if got := a.selectedExit("auto.example:443", false); got != "" {
				t.Fatalf("stale selected exit survived catalog update: %q", got)
			}
			exits, _ := a.AlternateExits()
			for _, x := range exits {
				if x.ID == "backup" || x.Tag == "alt-backup" {
					t.Fatalf("stale backup still exposed: %+v", exits)
				}
			}
			for _, c := range a.exitRegistry(a.now()) {
				if c.NodeID == "backup" && c.Tag == "alt-backup" {
					t.Fatalf("stale backup in exit registry: %+v", c)
				}
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "auto.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" || out["reason"] != "policy_failover" {
				t.Fatalf("explain after catalog update=%v", out)
			}
			view, _ := out["effective_policy"].(map[string]any)
			skip := skippedReason(view, "node:backup")
			wantSkip := "node_unauthorized"
			if replace {
				wantSkip = "node_unavailable"
			}
			if skip != wantSkip {
				t.Fatalf("skip node:backup=%q want %q out=%v", skip, wantSkip, out)
			}
			if strings.Contains(jsonString(out["allowed"]), "alt-backup") {
				t.Fatalf("explain allowed stale tag: %v", out)
			}
		})
	}
}

func TestPOL118ManagedDegradedZapretConsistentPolicyRegression14(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, zapret2.ID, runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
	stMod := s.moduleRT.state(zapret2.ID)
	s.moduleRT.mu.Lock()
	stMod.observed = ModRTDegraded
	s.moduleRT.mu.Unlock()
	if s.zapretRunningForPlan() {
		t.Fatal("degraded managed zapret reported strict-ready")
	}
	if !s.zapretRunningLegacyForPlan() {
		t.Fatal("legacy policy-free readiness changed unexpectedly")
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_split"
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"zapret", "vpn"}},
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
	if got := firstRoutePath(in.ProfileRoutes, "auto.example"); got != "proxy" {
		t.Fatalf("static compile route=%q want proxy routes=%+v", got, in.ProfileRoutes)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, _ := a.PlanFlow(1, "auto.example:443", false); p != "proxy" {
		t.Fatalf("PlanFlow=%q want proxy", p)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "auto.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" {
		t.Fatalf("explain route=%v want proxy out=%v", out["route"], out)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "zapret") != "module_unavailable" {
		t.Fatalf("zapret skip=%q want module_unavailable out=%v", skippedReason(view, "zapret"), out)
	}
	env := s.healthEnvForState(st)
	if env.ProbeDirectAllowed["youtube"] || !env.ProbeProxyAllowed["youtube"] {
		t.Fatalf("health probe permissions direct=%v proxy=%v", env.ProbeDirectAllowed["youtube"], env.ProbeProxyAllowed["youtube"])
	}
	if env.HostAllowed("auto.example", false) {
		t.Fatal("health allowed direct for degraded zapret policy")
	}
	zeroSweepWait(t)
	if _, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil); perr == nil {
		t.Fatal("zapret sweep accepted degraded managed zapret policy")
	}
}
