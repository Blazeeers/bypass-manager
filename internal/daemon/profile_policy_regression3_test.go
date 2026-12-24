package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL32HealthPreservesExplicitUserProxyRoute(t *testing.T) {
	for _, verified := range []bool{true, false} {
		var s *Server
		var err error
		if verified {
			s, _, _ = routingTestServer(t)
		} else {
			s, err = NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "off"}
			st.Data["xray_routes"] = map[string]any{"youtube.com": "proxy"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
				"policy": map[string]any{"strategies": []any{"direct"}},
				"rules":  []any{},
			}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		rec := &policyHealthRecorder{}
		s.SetHealthProber(rec)
		s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
		rec.mu.Lock()
		for _, env := range rec.envs {
			if env.ProbeDirectAllowed["youtube"] || env.YouTubeViaProxy {
				rec.mu.Unlock()
				t.Fatalf("verified=%v direct YouTube path allowed: %+v", verified, env)
			}
		}
		rec.mu.Unlock()
	}
}

func TestPOL33AuditHealthRespectFallbackAndManualGates(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "fallback": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  []any{map[string]any{"domains": []any{"fallback-audit.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	var direct atomic.Int64
	s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		if !viaProxy {
			direct.Add(1)
		}
		return true, ""
	}))
	if _, perr := s.runRoutesAudit(context.Background(), "profile-routing-audit-pol33", false, false); perr != nil {
		t.Fatal(perr)
	}
	if direct.Load() != 0 {
		t.Fatalf("fallback=false audit direct-probed: %d", direct.Load())
	}

	// Health with verified proxy: VPN-first fallback=false forbids direct.
	hs, _, _ := routingTestServer(t)
	if _, err := hs.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  []any{map[string]any{"domains": []any{"www.youtube.com"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	rec := &policyHealthRecorder{}
	hs.SetHealthProber(rec)
	hs.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
	rec.mu.Lock()
	for _, env := range rec.envs {
		if env.ProbeDirectAllowed["youtube"] || !env.YouTubeViaProxy {
			rec.mu.Unlock()
			t.Fatalf("fallback=false health allowed direct: %+v", env)
		}
	}
	rec.mu.Unlock()

	// Manual mode: adding a profile preference must not change probe behavior.
	envBefore := func() HealthEnv {
		m, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.store.Save(func(st *storage.State) {
			st.Data["automation"] = map[string]any{"preset": "manual", "default_path": "direct", "reset_overrides": true}
			st.Data["reachability"] = map[string]any{"mode": "off"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		return m.healthEnv()
	}()
	m, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.Save(func(st *storage.State) {
		st.Data["automation"] = map[string]any{"preset": "manual", "default_path": "direct", "reset_overrides": true}
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	envAfter := m.healthEnv()
	if envBefore.YouTubeViaProxy != envAfter.YouTubeViaProxy || !envAfter.ProbeDirectAllowed["youtube"] {
		t.Fatalf("manual probe behavior changed by policy: before=%v after=%+v", envBefore.YouTubeViaProxy, envAfter)
	}
}

type sweepRecorder struct {
	mu       sync.Mutex
	baseline int
	youtube  int
	discord  int
}

func (s *sweepRecorder) Baseline(ctx context.Context) (bool, int) {
	s.mu.Lock()
	s.baseline++
	s.mu.Unlock()
	return true, 1
}
func (s *sweepRecorder) YouTube(ctx context.Context, viaProxy bool) (string, int) {
	s.mu.Lock()
	s.youtube++
	s.mu.Unlock()
	return "ok", 1
}
func (s *sweepRecorder) Discord(ctx context.Context, viaProxy bool) (string, int) {
	s.mu.Lock()
	s.discord++
	s.mu.Unlock()
	return "ok", 1
}

func TestPOL35ZapretSweepRespectsPolicyDirectProhibition(t *testing.T) {
	cases := []struct {
		name  string
		patch map[string]any
	}{
		{"vpn", map[string]any{"domains": []any{"discord.com"}, "path": "vpn"}},
		{"block", map[string]any{"domains": []any{"discord.com"}, "path": "block"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{tc.patch}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			dpi := &fakeSweepDPI{strategies: []string{"fast"}}
			s.SetDPIController(dpi)
			rec := &sweepRecorder{}
			s.SetStreamProbe(rec)
			zeroSweepWait(t)
			if _, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil); perr == nil {
				t.Fatal("sweep allowed with prohibited direct target")
			}
			if rec.baseline != 0 || rec.youtube != 0 || rec.discord != 0 || len(dpi.trials) != 0 {
				t.Fatalf("probes/trials ran despite prohibition: rec=%+v trials=%v", rec, dpi.trials)
			}
		})
	}
	t.Run("full_tun", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["capture_mode"] = "tun_full"
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		dpi := &fakeSweepDPI{strategies: []string{"fast"}}
		s.SetDPIController(dpi)
		rec := &sweepRecorder{}
		s.SetStreamProbe(rec)
		zeroSweepWait(t)
		if _, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil); perr == nil {
			t.Fatal("full TUN sweep allowed direct probes")
		}
		if rec.baseline != 0 || rec.youtube != 0 || rec.discord != 0 || len(dpi.trials) != 0 {
			t.Fatalf("full TUN sweep probed: rec=%+v trials=%v", rec, dpi.trials)
		}
	})
}

func TestPOL36LateReplyCannotRestoreDisabledDirect(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	for _, restore := range []bool{false, true} {
		t.Run("restore="+map[bool]string{false: "off", true: "on"}[restore], func(t *testing.T) {
			auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
				"ask_before_switch": false, "restore_direct": restore,
			}})
			if err != nil {
				t.Fatal(err)
			}
			clk := newFakeQualityClock(start)
			_, a, _ := policySession(t, policyOpts{
				auto: auto, qualityClock: clk,
				profile: policyProfile(map[string]any{
					"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 30,
					"return": true, "recovery_successes": 1,
				}, autoRule("late.example")),
			})
			a.ObserveAt(a.Epoch(), "late.example:443", "direct", false, false)
			clk.set(start.Add(time.Second))
			// Delayed first reply from another pre-failure flow during cooldown.
			a.ObserveAt(a.Epoch(), "late.example:443", "direct", false, true)
			if p, _, _ := a.PlanFlow(1, "late.example:443", false); p != "proxy" {
				t.Fatalf("late success during cooldown bypassed: %s", p)
			}
			clk.set(start.Add(31 * time.Second))
			p, _, reason := a.PlanFlow(2, "late.example:443", false)
			if restore {
				if p != "direct" || reason != "policy_recovering" {
					t.Fatalf("late success counted as full recovery: %s %s", p, reason)
				}
			} else {
				if p != "proxy" || reason != "policy_failover" {
					t.Fatalf("restore_direct=false bypassed after cooldown: %s %s", p, reason)
				}
			}
		})
	}
}

func TestPOL37ExhaustionLastConcurrentTrialBoundAndRestoreGate(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"vpn"}, "failure_threshold": 1, "cooldown_seconds": 5,
			"return": true, "exhaustion": "last",
		}, autoRule("single.example")),
	})
	a.ObserveAt(a.Epoch(), "single.example:443", "proxy", false, false)
	clk.set(start.Add(6 * time.Second))
	var wg sync.WaitGroup
	var allowedCount atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			p, allowed, _ := a.PlanFlow(id+1, "single.example:443", false)
			if p != "" || len(allowed) > 0 {
				allowedCount.Add(1)
			}
		}(uint64(i))
	}
	wg.Wait()
	if allowedCount.Load() != 1 {
		t.Fatalf("exhaustion=last allowed %d concurrent trials, want 1", allowedCount.Load())
	}
	clk.set(clk.now().Add(6 * time.Second))
	if p, _, _ := a.PlanFlow(100, "single.example:443", false); p != "proxy" {
		t.Fatalf("exhaustion last timeout did not release trial: %s", p)
	}
	// restore_direct=false with exhaustion=last must not bypass the gate.
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "restore_direct": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	clk2 := newFakeQualityClock(start)
	_, b, _ := policySession(t, policyOpts{
		auto: auto, qualityClock: clk2,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct"}, "failure_threshold": 1, "cooldown_seconds": 5,
			"return": true, "exhaustion": "last",
		}, autoRule("restore-single.example")),
	})
	b.ObserveAt(b.Epoch(), "restore-single.example:443", "direct", false, false)
	clk2.set(start.Add(6 * time.Second))
	if p, allowed, reason := b.PlanFlow(1, "restore-single.example:443", false); p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("exhaustion=last bypassed restore gate: %s %v %s", p, allowed, reason)
	}
}

func TestPOL38QualityActionsRespectDestinationPolicy(t *testing.T) {
	run := func(t *testing.T, strategies []string, target string) (*AdaptiveSession, *fakeQualityClock, []map[string]any) {
		t.Helper()
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			profile:      policyProfile(map[string]any{"strategies": strategies}, autoRule(target[:len(target)-4])),
		})
		sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 64)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.bus.Unsubscribe(sub) })
		key := directQualityKey(t, a, target)
		warmAndDegradeDirect(t, clk, a, key)
		return a, clk, eventsOfType(busEvents(sub), "quality.degraded")
	}

	t.Run("direct_only", func(t *testing.T) {
		a, clk, degraded := run(t, []string{"direct"}, "q-direct.example:443")
		if len(degraded) == 0 {
			t.Fatal("quality.degraded not published")
		}
		ev := degraded[0]
		if ev["new_decision"] != "direct" || ev["blocked_by"] != "policy_forbidden" {
			t.Fatalf("direct-only emitted impossible switch: %#v", ev)
		}
		if a.switchBud != nil && a.switchBud.SwitchCount(clk.now()) != 0 {
			t.Fatal("switch budget charged for suppressed switch")
		}
		if p, allowed, reason := a.PlanFlow(1, "q-direct.example:443", false); p != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) || reason != "policy_primary" {
			t.Fatalf("plan disagrees with event: %s %v %s", p, allowed, reason)
		}
		a.actionMu.Lock()
		pendingTokens := len(a.actionTokens)
		a.actionMu.Unlock()
		if pendingTokens != 0 {
			t.Fatalf("direct-only issued action tokens: %d", pendingTokens)
		}
	})
	t.Run("direct_vpn", func(t *testing.T) {
		a, clk, degraded := run(t, []string{"direct", "vpn"}, "q-both.example:443")
		if len(degraded) == 0 {
			t.Fatal("quality.degraded not published")
		}
		ev := degraded[0]
		if ev["new_decision"] != "proxy" || ev["blocked_by"] != "" {
			t.Fatalf("direct+vpn switch not published: %#v", ev)
		}
		if a.switchBud != nil && a.switchBud.SwitchCount(clk.now()) != 1 {
			t.Fatal("allowed switch not charged")
		}
		if p, allowed, reason := a.PlanFlow(1, "q-both.example:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != reasonQualityDegraded {
			t.Fatalf("plan did not honor accepted switch: %s %v %s", p, allowed, reason)
		}
	})
}

func TestPOL39SplitCaptureKeepsDirectAndFullTunnelForbids(t *testing.T) {
	for idx, tc := range []struct {
		mode     string
		strategy []any
		wantPath string
	}{
		{"tun_split", []any{"direct"}, "direct"},
		{"tun_split", []any{"direct", "vpn"}, "direct"},
		{"tun_full", []any{"direct"}, "block"},
		{"tun_full", []any{"direct", "vpn"}, "proxy"},
	} {
		t.Run(tc.mode+"/"+string(rune('a'+idx)), func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["capture_mode"] = tc.mode
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": tc.strategy},
					"rules":  []any{map[string]any{"domains": []any{"split.example"}, "path": "auto"}},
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
			var path string
			for _, r := range in.ProfileRoutes {
				if r.Target == "split.example" {
					path = r.Path
				}
			}
			if tc.mode == "tun_split" {
				if path != "adaptive" {
					t.Fatalf("split engine route=%q want adaptive", path)
				}
				clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
				a := buildPolicySession(t, s, clk, nil)
				defer a.Retire()
				if p, _, _ := a.PlanFlow(1, "split.example:443", false); p != tc.wantPath {
					t.Fatalf("split PlanFlow=%q want %s", p, tc.wantPath)
				}
				rs, perr := s.dispatch("routing.state", map[string]any{})
				if perr != nil {
					t.Fatal(perr)
				}
				routes, _ := rs["profile_routes"].(map[string]any)
				if routes["split.example"] != "adaptive" {
					t.Fatalf("split diagnostic compile=%v want adaptive", routes["split.example"])
				}
			} else {
				if path == "direct" || path != tc.wantPath {
					t.Fatalf("full engine route=%q want %s", path, tc.wantPath)
				}
				if s.newAdaptive(st, "A", in) != nil {
					t.Fatal("full tunnel created adaptive session")
				}
				rs, perr := s.dispatch("routing.state", map[string]any{})
				if perr != nil {
					t.Fatal(perr)
				}
				routes, _ := rs["profile_routes"].(map[string]any)
				if routes["split.example"] == "direct" {
					t.Fatalf("full diagnostic emitted direct: %v", routes)
				}
			}
		})
	}
}

func TestPOL15ConfidenceUsesLatestEvidence(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 2, "cooldown_seconds": 30, "return": true,
		}, autoRule("confidence2.example")),
	})
	explain := func(host string) map[string]any {
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		return out
	}
	a.ObserveAt(a.Epoch(), "confidence2.example:443", "direct", false, true)
	if out := explain("confidence2.example"); out["confidence"] != "confirmed" || out["state"] != "direct_ok" {
		t.Fatalf("direct success not confirmed: %v", out)
	}
	a.ObserveAt(a.Epoch(), "confidence2.example:443", "direct", false, false)
	if out := explain("confidence2.example"); out["confidence"] != "partial" || out["state"] != "suspect" {
		t.Fatalf("sub-threshold failure hidden: %v", out)
	}
	a.ObserveAt(a.Epoch(), "confidence2.example:443", "direct", false, true)
	if out := explain("confidence2.example"); out["confidence"] != "confirmed" || out["state"] != "direct_ok" {
		t.Fatalf("success after suspect not confirmed: %v", out)
	}
	// Same sequence for proxy candidate under VPN-only policy.
	s2, b, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"vpn"}, "failure_threshold": 2, "cooldown_seconds": 30, "return": true,
		}, autoRule("proxyconf.example")),
	})
	explainProxy := func() map[string]any {
		out, perr := s2.dispatch("reachability.explain", map[string]any{"host": "proxyconf.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		return out
	}
	b.ObserveAt(b.Epoch(), "proxyconf.example:443", "proxy", false, true)
	if out := explainProxy(); out["confidence"] != "confirmed" || out["state"] != "proxy_ok" {
		t.Fatalf("proxy success not confirmed: %v", out)
	}
	b.ObserveAt(b.Epoch(), "proxyconf.example:443", "proxy", false, false)
	if out := explainProxy(); out["confidence"] != "partial" || out["state"] != "suspect" {
		t.Fatalf("proxy sub-threshold failure hidden: %v", out)
	}
	b.ObserveAt(b.Epoch(), "proxyconf.example:443", "proxy", false, true)
	if out := explainProxy(); out["confidence"] != "confirmed" || out["state"] != "proxy_ok" {
		t.Fatalf("proxy recovery not confirmed: %v", out)
	}
}
