package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL21LiveSelectPathActivatesAdaptivePolicyAndProbeGate(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "select_path": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:    auto,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}}, autoRule("live-select.example")),
	})
	if p, _, _ := a.PlanFlow(1, "live-select.example:443", false); p == "proxy" {
		// Before enabling select_path the policy is not active (manual default path).
		t.Fatalf("policy active before select_path=true: %s", p)
	}
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol21-path", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "select_path": true}},
	}); perr != nil {
		t.Fatal(perr)
	}
	primary, allowed, reason := a.PlanFlow(2, "live-select.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != "policy_primary" {
		t.Fatalf("live select_path=true policy bypassed: %s %v %s", primary, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "live-select.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_primary" {
		t.Fatalf("explain missed live policy: %v", out)
	}
	if a.sched != nil {
		a.sched.Stop()
		a.sched = nil
	}
	var checks atomic.Int64
	a.Check = func(ctx context.Context, h, p string) (bool, bool) { checks.Add(1); return true, true }
	key, err := a.key("live-select.example:443", false)
	if err != nil {
		t.Fatal(err)
	}
	a.Probe(context.Background(), key, domainreach.PathDirect)
	if checks.Load() != 0 {
		t.Fatalf("direct probe allowed after live VPN-only enable: %d", checks.Load())
	}
}

type policyHealthRecorder struct {
	mu    sync.Mutex
	envs  []HealthEnv
	items [][]string
}

func (p *policyHealthRecorder) Run(ctx context.Context, env HealthEnv, items []string) []HealthProbeResult {
	p.mu.Lock()
	p.envs = append(p.envs, env)
	p.items = append(p.items, append([]string(nil), items...))
	p.mu.Unlock()
	out := make([]HealthProbeResult, 0, len(items))
	for _, id := range items {
		path := "direct"
		if (id == "youtube" && env.YouTubeViaProxy) || (id == "discord" && env.DiscordViaProxy) || (id == "telegram" && env.TelegramViaProxy) {
			path = "proxy"
		}
		if id == "deepseek" && !env.ProbeDirectAllowed[id] && env.ProxyAddr != "" {
			path = "proxy"
		}
		out = append(out, HealthProbeResult{ID: id, Path: path, State: "ok"})
	}
	return out
}

func TestPOL22HealthActualYouTubeTargetProtection(t *testing.T) {
	s, _, _ := routingTestServer(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{map[string]any{"domains": []any{"www.youtube.com"}, "path": "vpn"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	rec := &policyHealthRecorder{}
	s.SetHealthProber(rec)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.envs) == 0 {
		t.Fatal("health prober not called")
	}
	for i, env := range rec.envs {
		if !env.YouTubeViaProxy || env.ProbeDirectAllowed["youtube"] {
			t.Fatalf("run %d allowed direct YouTube probe for fixed VPN target: %+v", i, env)
		}
	}
}

func TestPOL28HealthDeepSeekTargetProtection(t *testing.T) {
	s, _, _ := routingTestServer(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{map[string]any{"domains": []any{"api.deepseek.com"}, "path": "vpn"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	rec := &policyHealthRecorder{}
	s.SetHealthProber(rec)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "deepseek"}})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.envs) != 1 {
		t.Fatalf("deepseek health runs = %d", len(rec.envs))
	}
	env := rec.envs[0]
	if env.ProbeDirectAllowed["deepseek"] || !env.ProbeProxyAllowed["deepseek"] {
		t.Fatalf("deepseek permissions leaked direct: %+v", env)
	}
}

func TestPOL27UnmatchedPolicyAuditProbesNoDirect(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	})
	if err != nil {
		t.Fatal(err)
	}
	var direct atomic.Int64
	s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		if !viaProxy {
			direct.Add(1)
		}
		return true, ""
	}))
	if _, perr := s.runRoutesAudit(context.Background(), "profile-routing-audit-pol27", false, false); perr != nil {
		t.Fatal(perr)
	}
	if direct.Load() != 0 {
		t.Fatalf("profile-level VPN-only policy direct-probed unmatched audit domains: %d", direct.Load())
	}
	if _, perr := s.runRoutesAudit(context.Background(), "manual-audit-pol27", true, false); perr != nil {
		t.Fatal(perr)
	}
	if direct.Load() != 0 {
		t.Fatalf("manual audit direct-probed unmatched domains under VPN-only policy: %d", direct.Load())
	}
}

type mutableDPI struct {
	mu       sync.Mutex
	observed string
}

func (m *mutableDPI) set(v string) { m.mu.Lock(); m.observed = v; m.mu.Unlock() }
func (m *mutableDPI) Status(ctx context.Context) DPIState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return DPIState{Observed: m.observed}
}
func (m *mutableDPI) Start(ctx context.Context) error                              { return nil }
func (m *mutableDPI) Stop(ctx context.Context) error                               { return nil }
func (m *mutableDPI) Restart(ctx context.Context) error                            { return nil }
func (m *mutableDPI) Strategies(ctx context.Context) ([]string, error)             { return nil, nil }
func (m *mutableDPI) SetStrategy(ctx context.Context, name string) error           { return nil }
func (m *mutableDPI) LaunchTrial(ctx context.Context, name string) (func(), error) { return nil, nil }

func TestPOL25ModuleCapabilityFreshness(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dpi := &mutableDPI{observed: "running"}
	s.SetDPIController(dpi)
	_, err = s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"zapret", "vpn"}},
			"rules":  []any{map[string]any{"domains": []any{"zap.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, _ := a.PlanFlow(1, "zap.example:443", false); p != "direct" {
		t.Fatalf("running zapret not eligible: %s", p)
	}
	dpi.set("stopped")
	if p, allowed, _ := a.PlanFlow(2, "zap.example:443", false); p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("stopped zapret still eligible: %s %v", p, allowed)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "zap.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "zapret") != "module_unavailable" {
		t.Fatalf("stopped module reason missing: %v", out)
	}
	dpi.set("running")
	if p, _, _ := a.PlanFlow(3, "zap.example:443", false); p != "direct" {
		t.Fatalf("restarted zapret not eligible: %s", p)
	}
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol25-off", st.Revision, map[string]any{"zapret_user_off": true}); perr != nil {
		t.Fatal(perr)
	}
	if p, _, _ := a.PlanFlow(4, "zap.example:443", false); p != "proxy" {
		t.Fatalf("zapret_user_off live not applied: %s", p)
	}
	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol25-on", st.Revision, map[string]any{"zapret_user_off": false}); perr != nil {
		t.Fatal(perr)
	}
	if p, _, _ := a.PlanFlow(5, "zap.example:443", false); p != "direct" {
		t.Fatalf("zapret_user_off reset not applied: %s", p)
	}
}

func TestPOL26ManagedTGWSReadinessAwareForPlanner(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	ad := tgwsproxy.New(nil, nil)
	ad.SetDetectOverride("managed")
	work := t.TempDir()
	ad.SetWorkDir(work)
	s.moduleRT.Register(ad)
	st := s.moduleRT.state(tgwsproxy.ID)
	st.observed = ModRTRunning
	st.proc = &modulehost.Process{}
	st.workDir = work
	if s.servicesForPlan().Tgws {
		t.Fatal("degraded managed TGWS reported ready")
	}
	if err := os.WriteFile(filepath.Join(work, "ready"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": port})
	if s.servicesForPlan().Tgws {
		t.Fatal("endpoint-mismatched TGWS reported ready")
	}
	if _, err := s.store.Save(func(state *storage.State) { state.Data["tgws_port"] = port }); err != nil {
		t.Fatal(err)
	}
	ad.SetDialSeam(func(network, addr string) (net.Conn, error) { return net.Dial(network, addr) })
	if !s.servicesForPlan().Tgws {
		t.Fatal("ready managed TGWS not seen by planner")
	}
}

func TestPOL12SecondaryRecoveringFallbackReservedAtomically(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true,
		}, autoRule("secondary.example")),
	})
	a.ObserveAt(a.Epoch(), "secondary.example:443", "proxy", false, false)
	clk.set(start.Add(6 * time.Second))
	var wg sync.WaitGroup
	var allowedProxy atomic.Int64
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			_, allowed, _ := a.PlanFlow(id+1, "secondary.example:443", false)
			if slicesContains(allowed, "proxy") {
				allowedProxy.Add(1)
			}
		}(uint64(i))
	}
	wg.Wait()
	if got := allowedProxy.Load(); got != 1 {
		t.Fatalf("recovering secondary included in %d concurrent plans, want 1", got)
	}
	clk.set(clk.now().Add(6 * time.Second))
	_, allowed, _ := a.PlanFlow(100, "secondary.example:443", false)
	if !slicesContains(allowed, "proxy") {
		t.Fatalf("trial timeout did not release secondary bound: %v", allowed)
	}
}
