package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL32ForcedLegacyVPNServicesNeverProbeDirect(t *testing.T) {
	for _, forced := range []struct {
		name  string
		item  string
		patch map[string]any
	}{
		{"youtube", "youtube", map[string]any{"youtube_via_vpn": true}},
		{"discord", "discord", map[string]any{"discord_via": "vpn"}},
	} {
		for _, verified := range []bool{true, false} {
			t.Run(forced.name+"/"+map[bool]string{true: "verified", false: "no-proxy"}[verified], func(t *testing.T) {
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
					for k, v := range forced.patch {
						st.Data[k] = v
					}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
						"policy": map[string]any{"strategies": []any{"direct"}},
						"rules":  []any{},
					}}
					st.Data["routing_active"] = "p"
				}); err != nil {
					t.Fatal(err)
				}
				env := s.healthEnv()
				if env.ProbeDirectAllowed[forced.item] || !env.ProbeProxyAllowed[forced.item] {
					t.Fatalf("forced VPN group permissions not restricted: %+v", env)
				}
				rec := &policyHealthRecorder{}
				s.SetHealthProber(rec)
				s.runHealthCycle(context.Background(), []map[string]any{{"probe": forced.item}})
				rec.mu.Lock()
				for i, items := range rec.items {
					for _, id := range items {
						if id == forced.item {
							if forced.item == "youtube" && !rec.envs[i].YouTubeViaProxy {
								rec.mu.Unlock()
								t.Fatal("forced youtube allowed direct probe")
							}
							if forced.item == "discord" && !rec.envs[i].DiscordViaProxy {
								rec.mu.Unlock()
								t.Fatal("forced discord allowed direct probe")
							}
						}
					}
				}
				rec.mu.Unlock()
			})
		}
	}
}

func TestPOL42AutoDomainPrecedesAutoGameAndProcessInFinalOrder(t *testing.T) {
	for _, order := range []string{"game-first", "domain-first"} {
		t.Run(order, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			game := map[string]any{"game_port": 24900, "path": "auto"}
			proc := map[string]any{"process": "game.exe", "path": "auto"}
			domain := map[string]any{"domains": []any{"private.example"}, "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}}
			rules := []any{game, proc, domain}
			if order == "domain-first" {
				rules = []any{domain, game, proc}
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct"}},
					"rules":  rules,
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
			domainIdx, gameIdx, procIdx := -1, -1, -1
			for i, r := range in.ProfileRoutes {
				if r.Target == "private.example" {
					domainIdx = i
					if r.Path != "adaptive" {
						t.Fatalf("private destination not adaptive: %+v", r)
					}
				}
				if r.GamePort == 24900 {
					gameIdx = i
				}
				if r.Process == "game.exe" {
					procIdx = i
				}
			}
			if domainIdx < 0 || gameIdx < 0 || procIdx < 0 || domainIdx > gameIdx || domainIdx > procIdx {
				t.Fatalf("auto domain not ahead of game/process: domain=%d game=%d proc=%d routes=%+v", domainIdx, gameIdx, procIdx, in.ProfileRoutes)
			}
		})
	}
}

func TestPOL43HealthPreservesRawUserRouteOverAutoTarget(t *testing.T) {
	for _, verified := range []bool{true, false} {
		t.Run(map[bool]string{true: "verified", false: "no-proxy"}[verified], func(t *testing.T) {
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
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["xray_routes"] = map[string]any{"api.deepseek.com": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct"}},
					"rules":  []any{map[string]any{"domains": []any{"api.deepseek.com"}, "path": "auto"}},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			env := s.healthEnv()
			if env.ProbeDirectAllowed["deepseek"] || !env.ProbeProxyAllowed["deepseek"] {
				t.Fatalf("raw user proxy route lost for health: %+v", env)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			first := ""
			for _, r := range in.ProfileRoutes {
				if r.Target == "api.deepseek.com" {
					first = r.Path
					break
				}
			}
			if first != "proxy" {
				t.Fatalf("engine route missed user proxy precedence: %q routes=%+v", first, in.ProfileRoutes)
			}
		})
	}
}

func TestPOL44QualityTestRespectsDestinationRestrictions(t *testing.T) {
	type tc struct {
		name      string
		rule      map[string]any
		policy    []any
		wantError bool
	}
	for _, c := range []tc{
		{"vpn_rule", map[string]any{"domains": []any{"127.0.0.1"}, "path": "vpn"}, nil, true},
		{"block_rule", map[string]any{"domains": []any{"127.0.0.1"}, "path": "block"}, nil, true},
		{"vpn_policy_unmatched", nil, []any{"vpn"}, true},
		{"allowed", nil, []any{"direct"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requests atomic.Int64
			ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body := make([]byte, 8<<10)
				w.Header().Set("Content-Length", "8192")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body)
			})
			s := qServer(t, "", ts, cfg, automation.Defaults(), nil)
			if _, err := s.store.Save(func(st *storage.State) {
				rules := []any{}
				if c.rule != nil {
					rules = append(rules, c.rule)
				}
				profile := map[string]any{"rules": rules}
				if c.policy != nil {
					profile["policy"] = map[string]any{"strategies": c.policy}
				}
				st.Data["routing_profiles"] = map[string]any{"p": profile}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			out, perr := qStart(s, "op-pol44", map[string]any{"bytes": json.Number("8192")})
			if c.wantError {
				if perr == nil {
					t.Fatalf("forbidden quality target accepted: %v", out)
				}
				if requests.Load() != 0 {
					t.Fatalf("fixture contacted for forbidden target: %d", requests.Load())
				}
				if used := s.qualityTestManager().budget.Used(); used != 0 {
					t.Fatalf("budget consumed for rejected target: %d", used)
				}
				return
			}
			if perr != nil {
				t.Fatalf("allowed target rejected: %v", perr)
			}
			final := qWait(t, s, "op-pol44")
			if final["state"] != "done" || requests.Load() != 1 {
				t.Fatalf("allowed quality probe failed: %v requests=%d", final, requests.Load())
			}
		})
	}
}

func TestPOL46ExplainMatchesQualityAndDoesNotConsumeAllowOnce(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	auto, err := automation.Defaults().ApplyPatch(map[string]any{"overrides": map[string]any{"ask_before_switch": true}})
	if err != nil {
		t.Fatal(err)
	}
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk, auto: auto,
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}}, autoRule("q-explain.example")),
	})
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "q-explain.example:443")
	warmAndDegradeDirect(t, clk, a, key)
	var action map[string]any
	for _, ev := range eventsOfType(busEvents(sub), "routing.action_required") {
		if ev["reason"] == reasonQualityDegraded {
			action = ev
		}
	}
	if action == nil {
		t.Fatal("quality action_required not emitted")
	}
	token, _ := action["token"].(string)
	if token == "" {
		t.Fatal("quality confirmation token missing")
	}
	if _, perr := s.dispatch("routing.respond", map[string]any{
		"operation_id": "pol46-allow", "action": actionAllowOnce, "token": token,
	}); perr != nil {
		t.Fatal(perr)
	}
	explain := func() map[string]any {
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "q-explain.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		return out
	}
	out1 := explain()
	out2 := explain()
	if out1["route"] != "proxy" || out1["reason"] != actionReasonAllow || !reflect.DeepEqual(out1["allowed"], []string{"proxy"}) {
		t.Fatalf("explain after accepted action mismatch: %v", out1)
	}
	a.actionMu.Lock()
	pending := len(a.actionAllow)
	a.actionMu.Unlock()
	if pending != 1 {
		t.Fatalf("explain consumed allow_once: %d", pending)
	}
	if out2["route"] != "proxy" || out2["reason"] != actionReasonAllow {
		t.Fatalf("repeated explain mismatch: %v", out2)
	}
	p, allowed, reason := a.PlanFlow(1, "q-explain.example:443", false)
	if p != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != actionReasonAllow {
		t.Fatalf("PlanFlow did not match explain: %s %v %s", p, allowed, reason)
	}
	a.actionMu.Lock()
	pending = len(a.actionAllow)
	a.actionMu.Unlock()
	if pending != 0 {
		t.Fatalf("PlanFlow did not consume allow_once: %d", pending)
	}
}

func TestPOL48UnusedSecondaryTrialReleasedOnPrimarySuccess(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true,
		}, autoRule("fallback-release.example")),
	})
	a.ObserveAt(a.Epoch(), "fallback-release.example:443", "proxy", false, false)
	clk.set(start.Add(6 * time.Second))
	p, allowed, _ := a.PlanFlow(1, "fallback-release.example:443", false)
	if p != "direct" || !slicesContains(allowed, "proxy") {
		t.Fatalf("initial healthy direct plan: %s %v", p, allowed)
	}
	a.BindFlowUpstream(1, "direct")
	a.ReleaseFlow(1)
	clk.set(start.Add(7 * time.Second))
	a.ObserveAt(a.Epoch(), "fallback-release.example:443", "direct", false, false)
	if p, allowed, reason := a.PlanFlow(2, "fallback-release.example:443", false); p != "proxy" || !slicesContains(allowed, "proxy") || reason == "policy_exhausted" {
		t.Fatalf("unused secondary remained blocked: %s %v %s", p, allowed, reason)
	}
	start2 := time.Unix(degradeBaseUnix+100, 0).UTC()
	clk2 := newFakeQualityClock(start2)
	_, b, _ := policySession(t, policyOpts{
		qualityClock: clk2,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5,
			"return": true, "exhaustion": "last",
		}, autoRule("fallback-last.example")),
	})
	b.ObserveAt(b.Epoch(), "fallback-last.example:443", "proxy", false, false)
	clk2.set(start2.Add(6 * time.Second))
	if p, allowed, _ := b.PlanFlow(1, "fallback-last.example:443", false); p != "direct" || !slicesContains(allowed, "proxy") {
		t.Fatalf("last initial plan: %s %v", p, allowed)
	}
	b.BindFlowUpstream(1, "direct")
	b.ReleaseFlow(1)
	clk2.set(start2.Add(7 * time.Second))
	b.ObserveAt(b.Epoch(), "fallback-last.example:443", "direct", false, false)
	if p, allowed, reason := b.PlanFlow(2, "fallback-last.example:443", false); p != "proxy" || !slicesContains(allowed, "proxy") || reason == "policy_exhausted_last" {
		t.Fatalf("exhaustion=last chose cooling direct: %s %v %s", p, allowed, reason)
	}
}

func TestPOL49RoutingModeAllForbidsDirectProbes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategies []any
		wantEngine string
	}{
		{"direct-only", []any{"direct"}, "block"},
		{"direct-vpn", []any{"direct", "vpn"}, "proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["routing_mode"] = "all"
				st.Data["capture_mode"] = "existing_proxy"
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": tc.strategies},
					"rules":  []any{map[string]any{"domains": []any{"www.youtube.com"}, "path": "auto"}},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			settings := routing.SettingsFrom(st.Data)
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range in.ProfileRoutes {
				if r.Target == "www.youtube.com" && r.Path != tc.wantEngine {
					t.Fatalf("engine route=%q want %s", r.Path, tc.wantEngine)
				}
			}
			if d, _ := settings.Selection.ProbePermissionsWithOptions("www.youtube.com", false, true, routing.ProbePermissionOptions{PolicyActive: true}); d {
				t.Fatal("direct permission allowed under routing_mode=all")
			}
			env := s.healthEnv()
			if env.ProbeDirectAllowed["youtube"] {
				t.Fatalf("health direct allowed under routing_mode=all: %+v", env)
			}
			var direct atomic.Int64
			s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
				if !viaProxy {
					direct.Add(1)
				}
				return true, ""
			}))
			if _, perr := s.runRoutesAudit(context.Background(), "profile-routing-audit-pol49", false, false); perr != nil {
				t.Fatal(perr)
			}
			if direct.Load() != 0 {
				t.Fatalf("audit direct-probed under routing_mode=all: %d", direct.Load())
			}
		})
	}
}

func TestPOL50HealthUserRouteBeatsLowerAuditLayer(t *testing.T) {
	s, _, _ := routingTestServer(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{"youtube.com": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{Audit: []routing.Override{{Domain: "youtube.com", Path: routing.PathProxy, Source: routing.SourceAudit}}})
	env := s.healthEnv()
	if !env.ProbeDirectAllowed["youtube"] || env.ProbeProxyAllowed["youtube"] || env.YouTubeViaProxy {
		t.Fatalf("audit layer overrode explicit user direct route: %+v", env)
	}
	rec := &policyHealthRecorder{}
	s.SetHealthProber(rec)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.items) == 0 || !slicesContains(rec.items[0], "youtube") {
		t.Fatalf("youtube probe filtered out despite user direct: %+v", rec.items)
	}
}

func startResettingSOCKSUpstream(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				head := make([]byte, 2)
				if _, err := readFullConn(conn, head); err != nil {
					return
				}
				if _, err := readFullConn(conn, make([]byte, int(head[1]))); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 2})
				auth := make([]byte, 2)
				if _, err := readFullConn(conn, auth); err != nil {
					return
				}
				if _, err := readFullConn(conn, make([]byte, int(auth[1]))); err != nil {
					return
				}
				pl := make([]byte, 1)
				if _, err := readFullConn(conn, pl); err != nil {
					return
				}
				if _, err := readFullConn(conn, make([]byte, int(pl[0]))); err != nil {
					return
				}
				_, _ = conn.Write([]byte{1, 0})
				req := make([]byte, 4)
				if _, err := readFullConn(conn, req); err != nil {
					return
				}
				skip := 0
				switch req[3] {
				case 1:
					skip = 4
				case 4:
					skip = 16
				case 3:
					lb := make([]byte, 1)
					if _, err := readFullConn(conn, lb); err != nil {
						return
					}
					skip = int(lb[0])
				}
				if _, err := readFullConn(conn, make([]byte, skip+2)); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				buf := make([]byte, 64)
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				_, _ = conn.Read(buf)
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
			}(c)
		}
	}()
	return ln.Addr().String()
}

func readFullConn(c net.Conn, b []byte) (int, error) {
	total := 0
	for total < len(b) {
		n, err := c.Read(b[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func TestPOL47UpstreamResetBeforeReplyTriggersFailover(t *testing.T) {
	resetAddr := startResettingSOCKSUpstream(t)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "direct-upstream" {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, resetAddr)
		}
		return fakeUpstreamDialer(map[string]bool{}, map[string]string{"proxy-upstream": "PROXY|"}, nil)(ctx, network, addr)
	}
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 2, "cooldown_seconds": 5, "return": true,
		}, autoRule("reset.example")),
	})
	_, addr := newPolicyRelay(t, a, dial)
	key, err := a.key("reset.example:443", false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		c, err := dialPolicySOCKSServer(t, addr, "reset.example:443")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte("GET / HTTP/1.0\r\n\r\n"))
		buf := make([]byte, 1)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = c.Read(buf)
		c.Close()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if st, _ := a.policyMemo.candidateSnapshot(key.String())["direct"].(map[string]any); st != nil {
				if failures, _ := st["failures"].(int); failures >= i+1 {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p, _, _ := a.PlanFlow(10, "reset.example:443", false); p == "proxy" {
			c, err := dialPolicySOCKSServer(t, addr, "reset.example:443")
			if err != nil {
				t.Fatal(err)
			}
			readExactly(t, c, "PROXY|")
			c.Close()
			if p2, _, _ := a.PlanFlow(11, "other.example:443", false); p2 == "proxy" {
				t.Fatalf("other destination affected: %s", p2)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("upstream reset before reply did not fail over to proxy")
}

func TestPOL45SweepDefaultProbeAuthorized(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"www.youtube.com"}, "path": "block"},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	dpi := &fakeSweepDPI{strategies: []string{"fast"}}
	s.SetDPIController(dpi)
	var yt atomic.Int64
	rec := &sweepCountingProbe{yt: &yt}
	s.SetStreamProbe(rec)
	zeroSweepWait(t)
	if _, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil); perr == nil || yt.Load() != 0 {
		t.Fatalf("sweep contacted blocked YouTube target: err=%v yt=%d", perr, yt.Load())
	}
}

type sweepCountingProbe struct{ yt *atomic.Int64 }

func (s *sweepCountingProbe) Baseline(ctx context.Context) (bool, int) { return true, 1 }
func (s *sweepCountingProbe) YouTube(ctx context.Context, viaProxy bool) (string, int) {
	s.yt.Add(1)
	return "ok", 1
}
func (s *sweepCountingProbe) Discord(ctx context.Context, viaProxy bool) (string, int) {
	return "ok", 1
}
