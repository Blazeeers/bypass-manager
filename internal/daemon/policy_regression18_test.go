package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func measuredAltSession(t *testing.T) (*Server, *AdaptiveSession) {
	t.Helper()
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile:      policyProfile(nil, autoRule("cdn.example")),
	})
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	if _, err := s.store.Save(func(st *storage.State) { st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"} }); err != nil {
		t.Fatal(err)
	}
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b"}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "proxy" {
			time.Sleep(150 * time.Millisecond)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	k, ok := a.qualityKey("cdn.example:443", "proxy", false)
	if !ok {
		t.Fatal("key")
	}
	a.compareExits(context.Background(), k)
	return s, a
}

func TestPOL130MeasuredAlternateRevalidatesAndRevokesRegression18(t *testing.T) {
	// Real relay: direct fails, measured alternate serves the flow.
	t.Run("relay-alt-serves", func(t *testing.T) {
		_, a := measuredAltSession(t)
		p, allowed, _ := a.PlanFlow(1, "cdn.example:443", false)
		if p != "direct" || len(allowed) != 3 || allowed[1] != "alt-b" {
			t.Fatalf("precondition plan %s %v", p, allowed)
		}
		if !a.UpstreamAuthorizedAttempt(1, "cdn.example:443", "alt-b", false) {
			t.Fatal("measured alternate rejected by unchanged authorization")
		}
		var directCalls, altCalls atomic.Int64
		dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			switch addr {
			case "direct-upstream":
				directCalls.Add(1)
				return nil, errors.New("direct failed")
			case "alt-upstream":
				altCalls.Add(1)
				client, server := net.Pipe()
				go serveFakeSOCKSUpstream(server, "ALT|")
				return client, nil
			default:
				return nil, errors.New("unexpected upstream")
			}
		}
		_, addr := newPolicyRelay(t, a, dial)
		c, err := dialPolicySOCKSServer(t, addr, "cdn.example:443")
		if err != nil {
			t.Fatal(err)
		}
		readExactly(t, c, "ALT|")
		c.Close()
		if altCalls.Load() == 0 {
			t.Fatalf("relay did not use measured alternate: direct=%d alt=%d", directCalls.Load(), altCalls.Load())
		}
		waitNoPolicyLeases(t, a)
	})

	// Pending flow revalidation must skip a revoked alternate.
	t.Run("revoke-pending-alt", func(t *testing.T) {
		s, a := measuredAltSession(t)
		if p, allowed, _ := a.PlanFlow(0, "cdn.example:443", false); p != "direct" || len(allowed) != 3 || allowed[1] != "alt-b" {
			t.Fatalf("precondition plan %s %v", p, allowed)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		var altPending atomic.Int64
		dialPending := func(ctx context.Context, network, addr string) (net.Conn, error) {
			switch addr {
			case "direct-upstream":
				once.Do(func() { close(started) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, errors.New("direct failed after revoke")
			case "alt-upstream":
				altPending.Add(1)
				return nil, errors.New("revoked alternate must not dial")
			case "proxy-upstream":
				return nil, errors.New("proxy failed")
			default:
				return nil, errors.New("unexpected upstream")
			}
		}
		_, addr2 := newPolicyRelay(t, a, dialPending)
		done := make(chan error, 1)
		go func() {
			_, err := dialPolicySOCKSServer(t, addr2, "cdn.example:443")
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("pending direct dial did not start")
		}
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, "pol130-revoke-alt", st.Revision, map[string]any{
			"automation": map[string]any{"pool": map[string]any{"allow": []any{"A"}, "max_ready": 2},
				"overrides": map[string]any{"ask_before_switch": false}},
		}); perr != nil {
			t.Fatal(perr)
		}
		if a.UpstreamAuthorizedAttempt(2, "cdn.example:443", "alt-b", false) {
			t.Fatal("revoked alternate still authorized")
		}
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("relay did not finish")
		}
		if altPending.Load() != 0 {
			t.Fatalf("revoked alternate dialed %d times", altPending.Load())
		}
	})
}

func TestPOL131HealthCallbacksReauthorizeLiveRegression18(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	env := s.healthEnv()
	if !env.HostAllowed("later.example", false) || !env.AddressAllowed("later.example", "127.0.0.1", false) {
		t.Fatal("precondition direct health callback denied")
	}
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol131-health-vpn", st.Revision, map[string]any{
		"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"later.example"}, "path": "vpn"},
		}}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if env.HostAllowed("later.example", false) || env.AddressAllowed("later.example", "127.0.0.1", false) {
		t.Fatal("health callbacks kept stale direct permission")
	}

	// Blocking fake health prober: patch while paused, then resume; no direct
	// dial may be made through the now-protected callbacks.
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
	}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var directCalls atomic.Int64
	prober := healthProberFunc(func(ctx context.Context, env HealthEnv, items []string) []HealthProbeResult {
		close(entered)
		<-release
		for _, id := range items {
			if env.HostAllowed(id, false) {
				directCalls.Add(1)
			}
		}
		out := make([]HealthProbeResult, 0, len(items))
		for _, id := range items {
			out = append(out, HealthProbeResult{ID: id, Path: "direct", State: "ok"})
		}
		return out
	})
	s.SetHealthProber(prober)
	done := make(chan struct{})
	go func() {
		s.runHealthCycle(context.Background(), []map[string]any{{"probe": "later.example"}})
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("health prober did not start")
	}
	st, _ = s.store.Load()
	if _, perr := patchSettings(t, s, "pol131-health-paused", st.Revision, map[string]any{
		"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"later.example"}, "path": "block"},
		}}},
	}); perr != nil {
		t.Fatal(perr)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("health cycle did not finish")
	}
	if directCalls.Load() != 0 {
		t.Fatalf("health cycle dialed protected host directly: %d", directCalls.Load())
	}
}

type healthProberFunc func(context.Context, HealthEnv, []string) []HealthProbeResult

func (f healthProberFunc) Run(ctx context.Context, env HealthEnv, items []string) []HealthProbeResult {
	return f(ctx, env, items)
}

type blockingSweepDPI struct {
	*fakeSweepDPI
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSweepDPI) LaunchTrial(ctx context.Context, name string) (func(), error) {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return b.fakeSweepDPI.LaunchTrial(ctx, name)
}

type sweepProbeCounter struct {
	mu         sync.Mutex
	yt, dc     int
	baseline   int
	onBaseline func()
}

func (p *sweepProbeCounter) Baseline(ctx context.Context) (bool, int) {
	p.mu.Lock()
	p.baseline++
	fn := p.onBaseline
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
	return true, 1
}
func (p *sweepProbeCounter) YouTube(ctx context.Context, viaProxy bool) (string, int) {
	p.mu.Lock()
	p.yt++
	p.mu.Unlock()
	return "ok", 1
}
func (p *sweepProbeCounter) Discord(ctx context.Context, viaProxy bool) (string, int) {
	p.mu.Lock()
	p.dc++
	p.mu.Unlock()
	return "ok", 1
}
func (p *sweepProbeCounter) counts() (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.yt, p.dc
}

func TestPOL131SweepReauthorizesAfterBlockedTrialRegression18(t *testing.T) {
	zeroSweepWait(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	dpi := &blockingSweepDPI{
		fakeSweepDPI: &fakeSweepDPI{strategies: []string{"fast"}},
		entered:      make(chan struct{}), release: make(chan struct{}),
	}
	s.SetDPIController(dpi)
	counter := &sweepProbeCounter{}
	s.SetStreamProbe(counter)
	done := make(chan *protocol.Error, 1)
	go func() {
		_, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil)
		done <- perr
	}()
	select {
	case <-dpi.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("sweep trial did not start")
	}
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol131-sweep-block", st.Revision, map[string]any{
		"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"youtube.com"}, "path": "block"},
			map[string]any{"domains": []any{"discord.com"}, "path": "vpn"},
		}}},
	}); perr != nil {
		t.Fatal(perr)
	}
	close(dpi.release)
	select {
	case perr := <-done:
		if perr == nil {
			t.Fatal("sweep continued after direct path was revoked")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sweep did not finish")
	}
	if yt, dc := counter.counts(); yt != 0 || dc != 0 {
		t.Fatalf("sweep probed revoked direct targets: yt=%d dc=%d", yt, dc)
	}
}

func TestPOL132QualityTestRevalidatesAfterDNSRegression18(t *testing.T) {
	for _, mode := range []string{"vpn-rule", "active-off"} {
		t.Run(mode, func(t *testing.T) {
			oldLookup := qualityLookupIPAddr
			t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
			entered, release := make(chan struct{}), make(chan struct{})
			qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
				close(entered)
				<-release
				return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
			}
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			var dials atomic.Int64
			s.SetQualityTestAdapter(QualityTestAdapter{
				AllowLoopback: true,
				dial: func(ctx context.Context, addr string) (net.Conn, error) {
					dials.Add(1)
					return nil, errors.New("must not dial")
				},
			})
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["quality_test_targets"] = []any{"https://blocked-quality.example/probe.bin"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			done := make(chan *protocol.Error, 1)
			go func() {
				_, perr := qStart(s, "op-pol132-"+mode, nil)
				done <- perr
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("DNS lookup did not start")
			}
			st, _ := s.store.Load()
			var patch map[string]any
			if mode == "vpn-rule" {
				patch = map[string]any{"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{"blocked-quality.example"}, "path": "vpn"},
				}}}}
			} else {
				auto := degradeSwitchAuto(t)
				auto.Overrides["active_checks"] = "off"
				patch = map[string]any{"automation": auto.ToMap()}
			}
			if _, perr := patchSettings(t, s, "pol132-patch-"+mode, st.Revision, patch); perr != nil {
				t.Fatal(perr)
			}
			close(release)
			select {
			case perr := <-done:
				if perr == nil {
					t.Fatal("quality.test started after permission revocation")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("quality.test did not finish")
			}
			if dials.Load() != 0 {
				t.Fatalf("quality.test dialed after revocation: %d", dials.Load())
			}
			if used := s.qualityTestManager().budget.Used(); used != 0 {
				t.Fatalf("quality.test charged budget after revocation: %d", used)
			}
		})
	}
}

func TestPOL126FullTunnelRawExceptionBeforeUnknownExhaustionRegression18(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_full"
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["xray_routes"] = map[string]any{"work.example": "proxy", "direct.example": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules":  []any{},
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
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	if got := builtFirstRuleOutbound(t, built.Config, "work.example"); got != "proxy" {
		t.Fatalf("raw work.example outbound=%q want proxy", got)
	}
	rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
	blockIdx, dohIdx := -1, -1
	for i, rule := range rules {
		if rule["outboundTag"] == "block" && rule["network"] == "tcp,udp" && blockIdx < 0 {
			blockIdx = i
		}
		if ips, _ := rule["ip"].([]string); len(ips) > 0 && ips[0] == "1.1.1.1" {
			dohIdx = i
		}
	}
	if blockIdx < 0 || (dohIdx >= 0 && blockIdx > dohIdx) {
		t.Fatalf("unmatched final block=%d doh=%d rules=%+v", blockIdx, dohIdx, rules)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "work.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" || out["decision_source"] != "policy" || out["effective_policy"] != nil {
		t.Fatalf("work.example explain=%v", out)
	}
	out, perr = s.dispatch("reachability.explain", map[string]any{"host": "unmatched.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("unmatched explain=%v", out)
	}
	// Strict tunnel suppresses explicit raw direct; it must not bypass policy.
	out, perr = s.dispatch("reachability.explain", map[string]any{"host": "direct.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("suppressed raw direct explain=%v", out)
	}
}

func TestPOL134LiveExplainFixedAndRawNoInheritedPolicyRegression18(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["xray_routes"] = map[string]any{"raw.example": "proxy"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules": []any{
				map[string]any{"domains": []any{"fixed-vpn.example"}, "path": "vpn"},
				map[string]any{"domains": []any{"fixed-direct.example"}, "path": "direct"},
				map[string]any{"domains": []any{"fixed-block.example"}, "path": "block"},
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	for _, tc := range []struct {
		host, route, reason, source string
	}{
		{"fixed-vpn.example", "proxy", "policy_forced", "policy"},
		{"fixed-direct.example", "direct", "policy_forced", "policy"},
		{"fixed-block.example", "", "blocked", "policy"},
		{"raw.example", "proxy", "policy_forced", "policy"},
	} {
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": tc.host, "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != tc.route || out["reason"] != tc.reason || out["decision_source"] != tc.source {
			t.Fatalf("%s explain=%v want route=%q reason=%q source=%q", tc.host, out, tc.route, tc.reason, tc.source)
		}
		if out["effective_policy"] != nil {
			t.Fatalf("%s attributed explicit rule to profile policy: %v", tc.host, out)
		}
	}
	_ = routing.PathDirect
	_ = routing.PathProxy
}
