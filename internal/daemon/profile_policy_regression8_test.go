package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL76SweepBaselineUsesPolicyDirectAuthorization(t *testing.T) {
	oldURL := sweepBaselineURL
	t.Cleanup(func() { sweepBaselineURL = oldURL })
	var hits atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	parsed, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	localhostURL := "http://localhost:" + parsed.Port() + "/"
	sweepBaselineURL = localhostURL

	t.Run("blocked_host_no_dial", func(t *testing.T) {
		hits.Store(0)
		p := defaultStreamProbe{}.withPolicy(
			func(host string, via bool) bool { return false },
			func(host, addr string, via bool) bool { return true },
		)
		if ok, _ := p.Baseline(context.Background()); ok || hits.Load() != 0 {
			t.Fatalf("blocked baseline dialed: ok=%v hits=%d", ok, hits.Load())
		}
	})
	t.Run("blocked_resolved_address_no_dial", func(t *testing.T) {
		hits.Store(0)
		p := defaultStreamProbe{}.withPolicy(
			func(host string, via bool) bool { return host == "localhost" },
			func(host, addr string, via bool) bool { return false },
		)
		if ok, _ := p.Baseline(context.Background()); ok || hits.Load() != 0 {
			t.Fatalf("resolved-address-blocked baseline dialed: ok=%v hits=%d", ok, hits.Load())
		}
	})
	t.Run("allowed_control_one_pinned_request", func(t *testing.T) {
		hits.Store(0)
		var dialed []string
		p := defaultStreamProbe{}.withPolicy(
			func(host string, via bool) bool { return host == "localhost" },
			func(host, addr string, via bool) bool {
				dialed = append(dialed, addr)
				return addr == "127.0.0.1" || addr == "::1"
			},
		)
		if ok, _ := p.Baseline(context.Background()); !ok || hits.Load() != 1 {
			t.Fatalf("allowed baseline result ok=%v hits=%d", ok, hits.Load())
		}
		if len(dialed) == 0 {
			t.Fatal("allowed baseline did not consult address authorization")
		}
	})
}

func TestPOL77ExtendedProtectedRulesBeforeRawWithoutOverlap(t *testing.T) {
	cases := []struct {
		name string
		data map[string]any
	}{
		{"no-profile", nil},
		{"unrelated-legacy-profile", map[string]any{
			"routing_active": "p",
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"work.example"}, "path": "vpn"},
			}}},
		}},
		{"unrelated-policy-profile", map[string]any{
			"routing_active": "p",
			"routing_profiles": map[string]any{"p": map[string]any{
				"policy": map[string]any{"strategies": []any{"direct"}},
				"rules": []any{map[string]any{
					"domains": []any{"work.example"}, "path": "auto",
					"policy": map[string]any{"strategies": []any{"direct"}},
				}},
			}},
		}},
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
				st.Data["routing_mode"] = "blocked"
				st.Data["xray_routes"] = map[string]any{"telegram.org": "direct"}
				for k, v := range tc.data {
					st.Data[k] = v
				}
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range in.ProfileRoutes {
				if r.Raw && routeTargetsOverlap(r.Target, "telegram.org") {
					t.Fatalf("unrelated raw telegram route promoted into ProfileRoutes: %+v", in.ProfileRoutes)
				}
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			apiProxy, telegramDirect := -1, -1
			for i, r := range rules {
				raw, _ := json.Marshal(r)
				line := string(raw)
				if apiProxy < 0 && strings.Contains(line, "api.telegram.org") && strings.Contains(line, `"outboundTag":"proxy"`) {
					apiProxy = i
				}
				if telegramDirect < 0 && strings.Contains(line, "domain:telegram.org") && strings.Contains(line, `"outboundTag":"direct"`) {
					telegramDirect = i
				}
			}
			if apiProxy < 0 || telegramDirect < 0 || apiProxy > telegramDirect {
				t.Fatalf("protected api.telegram.org proxy not first: api=%d raw=%d rules=%+v", apiProxy, telegramDirect, rules)
			}
		})
	}
}

func TestPOL78FixedTGWSWithoutPolicyNotWidenedByRawDirect(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    map[string]any
		wantEng   string
		wantProxy bool
	}{
		{"fixed-tgws-no-policy", nil, "proxy", true},
		{"fixed-tgws-own-policy", map[string]any{"strategies": []any{"tgws"}}, "adaptive", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["xray_routes"] = map[string]any{"api.telegram.org": "direct"}
				rule := map[string]any{"service": "telegram", "path": "tgws"}
				if tc.policy != nil {
					rule["policy"] = tc.policy
				}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{rule}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if got := firstRoutePath(in.ProfileRoutes, "api.telegram.org"); got != tc.wantEng {
				t.Fatalf("engine route=%q want %s routes=%+v", got, tc.wantEng, in.ProfileRoutes)
			}
			settings := routing.SettingsFrom(st.Data)
			hp := s.newHealthProbePolicy(st, settings, false)
			if hp.routeAllowed("api.telegram.org", false) || hp.routeAllowed("api.telegram.org", true) != tc.wantProxy {
				t.Fatalf("probe permissions direct=%v proxy=%v want proxy=%v",
					hp.routeAllowed("api.telegram.org", false), hp.routeAllowed("api.telegram.org", true), tc.wantProxy)
			}
			env := s.healthEnv()
			if env.ProbeDirectAllowed["telegram"] {
				t.Fatalf("health allowed direct telegram: %+v", env)
			}
		})
	}
}

func TestPOL82RuleLevelPolicyRespectsRawProxyRestriction(t *testing.T) {
	for _, rawDomain := range []string{"api.deepseek.com", "deepseek.com"} {
		t.Run(rawDomain, func(t *testing.T) {
			for _, verified := range []bool{false, true} {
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
					st.Data["xray_routes"] = map[string]any{rawDomain: "proxy"}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
						map[string]any{
							"domains": []any{"api.deepseek.com"}, "path": "auto",
							"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
						},
					}}}
					st.Data["routing_active"] = "p"
				}); err != nil {
					t.Fatal(err)
				}
				st, _ := s.store.Load()
				in, err := s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
				if got := firstRoutePath(in.ProfileRoutes, "api.deepseek.com"); got != "proxy" {
					t.Fatalf("engine route=%q want proxy routes=%+v", got, in.ProfileRoutes)
				}
				env := s.healthEnv()
				if env.ProbeDirectAllowed["deepseek"] || !env.ProbeProxyAllowed["deepseek"] {
					t.Fatalf("verified=%v raw proxy restriction lost: %+v", verified, env)
				}
				cfg := probe.Config{
					ProxyAddr:      env.ProxyAddr,
					DirectAllowed:  env.ProbeDirectAllowed,
					ProxyAllowed:   env.ProbeProxyAllowed,
					HostAllowed:    env.HostAllowed,
					AddressAllowed: env.AddressAllowed,
				}
				out := probe.Run(context.Background(), cfg, []string{"deepseek"})
				if len(out) != 1 || out[0].Path == "direct" {
					t.Fatalf("deepseek probe attempted direct despite raw proxy: %+v", out)
				}
			}
		})
	}
}

func TestPOL83PolicyOnlyProfileKeepsRawRestrictionInAdaptiveMatcher(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["xray_routes"] = map[string]any{"work.example": "proxy"}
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
	if len(in.ProfileRoutes) != 0 {
		t.Fatalf("policy-only profile promoted raw route: %+v", in.ProfileRoutes)
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	enginePath := ""
	for _, r := range built.Config["routing"].(map[string]any)["rules"].([]map[string]any) {
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), "work.example") {
			enginePath, _ = r["outboundTag"].(string)
			break
		}
	}
	if enginePath != "proxy" {
		t.Fatalf("engine raw restriction path=%q want proxy", enginePath)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, allowed, reason := a.PlanFlow(1, "work.example:443", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_forced" {
		t.Fatalf("PlanFlow raw restriction lost: %s %v %s", p, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "work.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" {
		t.Fatalf("explain raw restriction lost: %v", out)
	}
	if p, _, reason := a.PlanFlow(2, "other.example:443", false); p != "direct" || reason != "policy_primary" {
		t.Fatalf("unrelated unknown policy lost: %s %s", p, reason)
	}
	out, perr = s.dispatch("reachability.explain", map[string]any{"host": "other.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "direct" || out["reason"] != "policy_primary" || out["decision_source"] != "profile_policy" {
		t.Fatalf("unrelated explain policy mismatch: %v", out)
	}
}

func TestPOL84FixedDirectExceptionInheritedByResolvedAddress(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	var hits atomic.Int64
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "8192")
		_, _ = w.Write(make([]byte, 8192))
	})
	parsed, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := "https://probe.example:" + parsed.Port() + "/probe.bin"
	for _, tc := range []struct {
		name   string
		addr   string
		extra  map[string]any
		wantOK bool
	}{
		{"allowed_resolved", "127.0.0.1", nil, true},
		{"blocked_resolved_cidr", "203.0.113.5", map[string]any{"domains": []any{"203.0.113.0/24"}, "path": "block"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host != "probe.example" {
					return nil, &net.DNSError{Err: "unexpected", Name: host, IsNotFound: true}
				}
				return []net.IPAddr{{IP: net.ParseIP(tc.addr)}}, nil
			}
			rules := []any{map[string]any{"domains": []any{"probe.example"}, "path": "direct"}}
			if tc.extra != nil {
				rules = append(rules, tc.extra)
			}
			s := qServer(t, "", ts, cfg, degradeSwitchAuto(t), func(a *QualityTestAdapter) {
				a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
			}, target)
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules":  rules,
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			settings := routing.SettingsFrom(st.Data)
			hp := s.newHealthProbePolicy(st, settings, false)
			if !hp.routeAllowed("probe.example", false) {
				t.Fatalf("fixed direct host denied by health policy")
			}
			if got := hp.routeAllowedResolved("probe.example", tc.addr, false); got != tc.wantOK {
				t.Fatalf("resolved address authorization=%v want %v", got, tc.wantOK)
			}
			before := hits.Load()
			_, perr := qStart(s, "op-pol84-"+tc.name, map[string]any{"bytes": json.Number("8192")})
			if tc.wantOK {
				if perr != nil {
					t.Fatalf("allowed fixed direct target rejected: %v", perr)
				}
				final := qWait(t, s, "op-pol84-"+tc.name)
				if final["state"] != "done" || hits.Load() != before+1 {
					t.Fatalf("allowed direct dial failed: %v hits=%d", final, hits.Load()-before)
				}
			} else {
				if perr == nil || qReasonCode(perr) != "path_forbidden" {
					t.Fatalf("blocked resolved address accepted: %v", perr)
				}
				if hits.Load() != before {
					t.Fatalf("blocked resolved address dialed: hits=%d", hits.Load()-before)
				}
			}
		})
	}
}

func TestPOL85ExplicitZapretHonorsEscalationLayer(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetDPIController(&fakeDPI{observed: "running"})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"video.example"}, "path": "zapret"},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{Escalation: []routing.Override{{
		Domain: "video.example", Path: routing.PathProxy, Source: routing.SourceEscalation,
	}}})
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(in.ProfileRoutes, "video.example"); got != "proxy" {
		t.Fatalf("explicit zapret escalation route=%q want proxy routes=%+v", got, in.ProfileRoutes)
	}
}

func TestPOL86RuleLevelPolicyAndRawRoutePrecedenceAgree(t *testing.T) {
	t.Run("tgws_policy", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["xray_routes"] = map[string]any{"api.telegram.org": "direct"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{
					"service": "telegram", "path": "tgws",
					"policy": map[string]any{"strategies": []any{"tgws"}},
				},
			}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.store.Load()
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		enginePath := firstRoutePath(in.ProfileRoutes, "api.telegram.org")
		if enginePath == "direct" {
			t.Fatalf("rule-level tgws policy bypassed by raw direct: %+v", in.ProfileRoutes)
		}
		settings := routing.SettingsFrom(st.Data)
		hp := s.newHealthProbePolicy(st, settings, false)
		if hp.routeAllowed("api.telegram.org", false) || hp.routeAllowed("api.telegram.org", true) {
			t.Fatalf("tgws-only policy probes widened: direct=%v proxy=%v",
				hp.routeAllowed("api.telegram.org", false), hp.routeAllowed("api.telegram.org", true))
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		a := buildPolicySession(t, s, clk, nil)
		defer a.Retire()
		if p, _, _ := a.PlanFlow(1, "api.telegram.org:443", false); p == "direct" {
			t.Fatalf("PlanFlow direct bypassed tgws-only rule policy: %s", p)
		}
	})
	t.Run("auto_vpn_policy", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["xray_routes"] = map[string]any{"rule.example": "direct"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{
					"domains": []any{"rule.example"}, "path": "auto",
					"policy": map[string]any{"strategies": []any{"vpn"}},
				},
			}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.store.Load()
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		enginePath := firstRoutePath(in.ProfileRoutes, "rule.example")
		if enginePath == "direct" {
			t.Fatalf("rule-level vpn policy bypassed by raw direct: %+v", in.ProfileRoutes)
		}
		settings := routing.SettingsFrom(st.Data)
		hp := s.newHealthProbePolicy(st, settings, false)
		if hp.routeAllowed("rule.example", false) || !hp.routeAllowed("rule.example", true) {
			t.Fatalf("rule-level vpn probe permissions mismatch: direct=%v proxy=%v",
				hp.routeAllowed("rule.example", false), hp.routeAllowed("rule.example", true))
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		a := buildPolicySession(t, s, clk, nil)
		defer a.Retire()
		if p, allowed, reason := a.PlanFlow(1, "rule.example:443", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_primary" {
			t.Fatalf("PlanFlow mismatch for rule-level vpn policy: %s %v %s", p, allowed, reason)
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "rule.example", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != "proxy" || out["reason"] != "policy_primary" {
			t.Fatalf("explain mismatch for rule-level vpn policy: %v", out)
		}
	})
}
