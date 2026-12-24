package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func builtFirstRuleOutbound(t *testing.T, cfg map[string]any, host string) string {
	t.Helper()
	rules, _ := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	for _, rule := range rules {
		domains, _ := rule["domain"].([]string)
		for _, raw := range domains {
			d := strings.TrimPrefix(strings.TrimPrefix(raw, "domain:"), "full:")
			if matched, _ := routing.MatchRuleDomain(d, host); matched {
				tag, _ := rule["outboundTag"].(string)
				return tag
			}
		}
	}
	return ""
}

func TestPOL23ProbePrecedenceMatchesEnginePlanHealthAndQuality(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
	profilePolicy := map[string]any{"strategies": []any{"direct"}}
	cases := []struct {
		name   string
		target string
		first  map[string]any
		second map[string]any
	}{
		{
			name:   "policy-parent-inherited-child",
			target: "api.deepseek.com",
			first: map[string]any{
				"domains": []any{"deepseek.com"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"vpn"}},
			},
			second: map[string]any{"domains": []any{"api.deepseek.com"}, "path": "auto"},
		},
		{
			name:   "inherited-parent-policy-child",
			target: "private.example.org",
			first:  map[string]any{"domains": []any{"example.org"}, "path": "auto"},
			second: map[string]any{
				"domains": []any{"private.example.org"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"vpn"}},
			},
		},
	}
	for _, tc := range cases {
		for _, order := range []string{"parent-first", "child-first"} {
			for _, mode := range []string{"off", "all_captured"} {
				t.Run(tc.name+"/"+order+"/"+mode, func(t *testing.T) {
					var hits atomic.Int64
					ts, tlsCfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
						hits.Add(1)
						w.Header().Set("Content-Length", "8192")
						_, _ = w.Write(make([]byte, 8192))
					})
					parsed, err := url.Parse(ts.URL)
					if err != nil {
						t.Fatal(err)
					}
					targetURL := "https://" + tc.target + ":" + parsed.Port() + "/probe.bin"
					qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
						if host != tc.target {
							return nil, &net.DNSError{Err: "unexpected", Name: host, IsNotFound: true}
						}
						return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
					}
					auto := degradeSwitchAuto(t)
					s := qServer(t, "", ts, tlsCfg, auto, func(a *QualityTestAdapter) {
						a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
					}, targetURL)
					rules := []any{tc.first, tc.second}
					if order == "child-first" {
						rules = []any{tc.second, tc.first}
					}
					reach := map[string]any{"mode": "off"}
					if mode == "all_captured" {
						reach = map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false}
					}
					if _, err := s.store.Save(func(st *storage.State) {
						st.Data["automation"] = auto.ToMap()
						st.Data["reachability"] = reach
						st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
							"policy": profilePolicy,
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
					wantEngine := "proxy"
					if mode == "all_captured" {
						wantEngine = "adaptive"
					}
					if got := firstRoutePath(in.ProfileRoutes, tc.target); got != wantEngine {
						t.Fatalf("engine route=%q want %s routes=%+v", got, wantEngine, in.ProfileRoutes)
					}
					in.Port = 10810
					in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
					built, err := config.BuildConfig(*in)
					if err != nil {
						t.Fatal(err)
					}
					if got := builtFirstRuleOutbound(t, built.Config, tc.target); got != wantEngine {
						t.Fatalf("generated rule outbound=%q want %s", got, wantEngine)
					}
					env := s.healthEnv()
					if env.HostAllowed(tc.target, false) || !env.HostAllowed(tc.target, true) {
						t.Fatalf("health env direct=%v proxy=%v, want proxy-only",
							env.HostAllowed(tc.target, false), env.HostAllowed(tc.target, true))
					}
					if tc.target == "api.deepseek.com" &&
						(env.ProbeDirectAllowed["deepseek"] || !env.ProbeProxyAllowed["deepseek"]) {
						t.Fatalf("deepseek health permissions direct=%v proxy=%v, want proxy-only",
							env.ProbeDirectAllowed["deepseek"], env.ProbeProxyAllowed["deepseek"])
					}
					if _, perr := qStart(s, "op-pol23-"+tc.name+"-"+order+"-"+mode, map[string]any{"bytes": json.Number("8192")}); perr == nil || qReasonCode(perr) != "path_forbidden" {
						t.Fatalf("quality test authorized forbidden direct probe: %v", perr)
					}
					if hits.Load() != 0 {
						t.Fatalf("forbidden direct quality dial count=%d", hits.Load())
					}
					if mode == "all_captured" {
						clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
						a := buildPolicySession(t, s, clk, nil)
						defer a.Retire()
						out, perr := s.dispatch("reachability.explain", map[string]any{"host": tc.target, "port": json.Number("443"), "transport": "tcp"})
						if perr != nil {
							t.Fatal(perr)
						}
						if out["route"] != "proxy" {
							t.Fatalf("explain route=%v want proxy out=%v", out["route"], out)
						}
						primary, allowed, _ := a.PlanFlow(1, tc.target+":443", false)
						if primary != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" {
							t.Fatalf("PlanFlow primary=%q allowed=%v, want proxy-only", primary, allowed)
						}
					} else {
						out, perr := s.dispatch("reachability.explain", map[string]any{"host": tc.target, "port": json.Number("443"), "transport": "tcp"})
						if perr != nil {
							t.Fatal(perr)
						}
						if out["route"] != "proxy" {
							t.Fatalf("explain route=%v want proxy out=%v", out["route"], out)
						}
					}
				})
			}
		}
	}
}

func TestPOL82RawProxyRestrictionUnderPolicyParent(t *testing.T) {
	for _, mode := range []string{"off", "all_captured"} {
		for _, tc := range []struct {
			name       string
			strategies []any
			compatible bool
		}{
			{"compatible", []any{"direct", "vpn"}, true},
			{"incompatible", []any{"direct"}, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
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
					st.Data["xray_routes"] = map[string]any{"secure.corp.example": "proxy"}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
						map[string]any{
							"domains": []any{"corp.example"}, "path": "auto",
							"policy": map[string]any{"strategies": tc.strategies},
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
				wantChild, wantSibling := "direct", "direct"
				if mode == "all_captured" {
					wantChild, wantSibling = "adaptive", "adaptive"
				}
				if tc.compatible {
					wantChild = "proxy"
				}
				if got := firstRoutePath(in.ProfileRoutes, "secure.corp.example"); got != wantChild {
					t.Fatalf("child engine route=%q want %s routes=%+v", got, wantChild, in.ProfileRoutes)
				}
				if got := firstRoutePath(in.ProfileRoutes, "mail.corp.example"); got != wantSibling {
					t.Fatalf("sibling engine route=%q want %s routes=%+v", got, wantSibling, in.ProfileRoutes)
				}
				hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
				if tc.compatible {
					if hp.routeAllowed("secure.corp.example", false) || !hp.routeAllowed("secure.corp.example", true) {
						t.Fatalf("child health direct=%v proxy=%v, want proxy-only",
							hp.routeAllowed("secure.corp.example", false), hp.routeAllowed("secure.corp.example", true))
					}
				} else {
					if !hp.routeAllowed("secure.corp.example", false) || hp.routeAllowed("secure.corp.example", true) {
						t.Fatalf("incompatible raw widened policy: direct=%v proxy=%v",
							hp.routeAllowed("secure.corp.example", false), hp.routeAllowed("secure.corp.example", true))
					}
				}
				wantSiblingProxy := tc.compatible
				if !hp.routeAllowed("mail.corp.example", false) || hp.routeAllowed("mail.corp.example", true) != wantSiblingProxy {
					t.Fatalf("sibling lost parent policy permissions direct=%v proxy=%v",
						hp.routeAllowed("mail.corp.example", false), hp.routeAllowed("mail.corp.example", true))
				}
				if mode != "all_captured" {
					return
				}
				clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
				a := buildPolicySession(t, s, clk, nil)
				defer a.Retire()
				primary, allowed, _ := a.PlanFlow(1, "secure.corp.example:443", false)
				if tc.compatible {
					if primary != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" {
						t.Fatalf("PlanFlow child primary=%q allowed=%v, want proxy-only", primary, allowed)
					}
				} else if primary == "proxy" {
					t.Fatalf("incompatible raw proxy won PlanFlow: %q %v", primary, allowed)
				}
				if p, _, _ := a.PlanFlow(2, "mail.corp.example:443", false); p != "direct" {
					t.Fatalf("PlanFlow sibling=%q want direct", p)
				}
				out, perr := s.dispatch("reachability.explain", map[string]any{"host": "secure.corp.example", "port": json.Number("443"), "transport": "tcp"})
				if perr != nil {
					t.Fatal(perr)
				}
				if tc.compatible && out["route"] != "proxy" {
					t.Fatalf("explain child route=%v want proxy out=%v", out["route"], out)
				}
				if !tc.compatible && out["route"] == "proxy" {
					t.Fatalf("explain widened incompatible raw proxy: %v", out)
				}
			})
		}
	}
}

func TestPOL95DynamicPolicyAutoRulesIgnorePersistedObservations(t *testing.T) {
	for _, mode := range []string{"profiles", "all_captured"} {
		for _, location := range []string{"profile", "rule"} {
			for _, tc := range []struct {
				name       string
				strategies []any
				wantFirst  string
			}{
				{"direct-first", []any{"direct", "vpn"}, "direct"},
				{"vpn-first", []any{"vpn", "direct"}, "proxy"},
			} {
				t.Run(mode+"/"+location+"/"+tc.name, func(t *testing.T) {
					s, err := NewServer(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					policy := map[string]any{
						"strategies": tc.strategies, "failure_threshold": 1,
						"cooldown_seconds": 5, "return": true, "recovery_successes": 1,
					}
					ruleA := map[string]any{"domains": []any{"auto.example"}, "path": "auto"}
					ruleB := map[string]any{"domains": []any{"other.example"}, "path": "auto"}
					profile := map[string]any{"rules": []any{ruleA, ruleB}}
					if location == "profile" {
						profile["policy"] = policy
					} else {
						ruleA["policy"] = policy
						ruleB["policy"] = policy
					}
					if _, err := s.store.Save(func(st *storage.State) {
						st.Data["automation"] = degradeSwitchAuto(t).ToMap()
						st.Data["reachability"] = map[string]any{"mode": mode, "active_checks": "off", "persist": false}
						st.Data["routing_profiles"] = map[string]any{"p": profile}
						st.Data["routing_active"] = "p"
					}); err != nil {
						t.Fatal(err)
					}
					s.saveLayers(routing.Layers{
						Audit: []routing.Override{{
							Domain: "auto.example", Path: routing.PathDirect, Source: routing.SourceAudit,
						}},
						Escalation: []routing.Override{{
							Domain: "auto.example", Path: routing.PathDirect, Source: routing.SourceEscalation,
						}},
					})
					st, _ := s.store.Load()
					in, err := s.buildRoutingInput(st, initialRouting(st))
					if err != nil {
						t.Fatal(err)
					}
					if got := firstRoutePath(in.ProfileRoutes, "auto.example"); got != "adaptive" {
						t.Fatalf("engine route=%q want adaptive routes=%+v", got, in.ProfileRoutes)
					}
					in.Port = 10810
					in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
					built, err := config.BuildConfig(*in)
					if err != nil {
						t.Fatal(err)
					}
					if got := builtFirstRuleOutbound(t, built.Config, "auto.example"); got != "adaptive" {
						t.Fatalf("generated rule outbound=%q want adaptive", got)
					}
					clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
					a := buildPolicySession(t, s, clk, nil)
					defer a.Retire()
					primary, _, reason := a.PlanFlow(1, "auto.example:443", false)
					if primary != tc.wantFirst || reason != "policy_primary" {
						t.Fatalf("initial PlanFlow=%q/%q want %s/policy_primary", primary, reason, tc.wantFirst)
					}
					if tc.wantFirst != "direct" {
						return
					}
					a.ObserveAt(a.Epoch(), "auto.example:443", "direct", false, false)
					primary, allowed, reason := a.PlanFlow(2, "auto.example:443", false)
					if primary != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_failover" {
						t.Fatalf("failover PlanFlow=%q/%v/%q want proxy/policy_failover", primary, allowed, reason)
					}
					if p, _, r := a.PlanFlow(3, "other.example:443", false); p != "direct" || r != "policy_primary" {
						t.Fatalf("sibling affected by destination failure: %q/%q", p, r)
					}
					start := time.Unix(degradeBaseUnix, 0).UTC()
					clk.set(start.Add(6 * time.Second))
					if p, _, r := a.PlanFlow(4, "auto.example:443", false); p != "direct" || r != "policy_recovering" {
						t.Fatalf("bounded recovery trial=%q/%q want direct/policy_recovering", p, r)
					}
					if p, _, r := a.PlanFlow(5, "auto.example:443", false); p != "proxy" || r != "policy_failover" {
						t.Fatalf("active trial leaked to new flow: %q/%q", p, r)
					}
					a.ObserveAt(a.Epoch(), "auto.example:443", "direct", false, true)
					if p, _, r := a.PlanFlow(6, "auto.example:443", false); p != "direct" || r != "policy_primary" {
						t.Fatalf("recovered direct=%q/%q want direct/policy_primary", p, r)
					}
				})
			}
		}
	}
}

func TestPOL96StaticExplainMatchesStaticEngineWithoutIO(t *testing.T) {
	cases := []struct {
		name          string
		data          map[string]any
		target        string
		wantOutbound  string
		wantRoute     string
		wantReason    string
		wantSkipName  string
		wantSkipValue string
		wantPolicy    bool
	}{
		{
			name: "vpn-policy",
			data: map[string]any{
				"routing_mode": "blocked",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"vpn-policy.example"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"vpn"}},
					},
				}}},
				"routing_active": "p",
			},
			target:       "vpn-policy.example",
			wantOutbound: "proxy",
			wantRoute:    "proxy",
			wantReason:   "policy_primary",
			wantPolicy:   true,
		},
		{
			name: "fixed-vpn-rule",
			data: map[string]any{
				"routing_mode": "blocked",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{"fixed-vpn.example"}, "path": "vpn"},
				}}},
				"routing_active": "p",
			},
			target:       "fixed-vpn.example",
			wantOutbound: "proxy",
			wantRoute:    "proxy",
			wantReason:   "policy_forced",
		},
		{
			name: "node-only-unavailable",
			data: map[string]any{
				"routing_mode": "blocked",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"node-only.example"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"node:missing"}},
					},
				}}},
				"routing_active": "p",
			},
			target:        "node-only.example",
			wantOutbound:  "block",
			wantRoute:     "",
			wantReason:    "policy_exhausted",
			wantSkipName:  "node:missing",
			wantSkipValue: "node_unavailable",
			wantPolicy:    true,
		},
		{
			name: "full-tunnel-direct-restriction",
			data: map[string]any{
				"capture_mode": "tun_full",
				"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"domains": []any{"full-direct.example"}, "path": "auto",
						"policy": map[string]any{"strategies": []any{"direct"}},
					},
				}}},
				"routing_active": "p",
			},
			target:        "full-direct.example",
			wantOutbound:  "block",
			wantRoute:     "",
			wantReason:    "policy_exhausted",
			wantSkipName:  "direct",
			wantSkipValue: "direct_forbidden",
			wantPolicy:    true,
		},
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
				for k, v := range tc.data {
					st.Data[k] = v
				}
			}); err != nil {
				t.Fatal(err)
			}
			var probes atomic.Int64
			s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
				probes.Add(1)
				return false, "unexpected"
			}))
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
			if got := builtFirstRuleOutbound(t, built.Config, tc.target); got != tc.wantOutbound {
				t.Fatalf("generated static outbound=%q want %s", got, tc.wantOutbound)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": tc.target, "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != tc.wantRoute || out["reason"] != tc.wantReason {
				t.Fatalf("explain route=%v reason=%v want %q/%q out=%v",
					out["route"], out["reason"], tc.wantRoute, tc.wantReason, out)
			}
			if tc.wantPolicy {
				view, _ := out["effective_policy"].(map[string]any)
				if view == nil || out["decision_source"] != "profile_policy" {
					t.Fatalf("explain missing static effective policy: %v", out)
				}
				if tc.wantSkipName != "" && skippedReason(view, tc.wantSkipName) != tc.wantSkipValue {
					t.Fatalf("explain skip %s=%q want %q out=%v",
						tc.wantSkipName, skippedReason(view, tc.wantSkipName), tc.wantSkipValue, out)
				}
			}
			if probes.Load() != 0 {
				t.Fatalf("diagnostics performed target probes: %d", probes.Load())
			}
		})
	}
}

func TestPOL71UnknownDefaultPathHealthAuditHonorFallbackGate(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
		"default_path": "direct",
		"overrides": map[string]any{
			"unknown_destinations": "default_path",
			"fallback":             false,
			"ask_before_switch":    false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := routingTestServer(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules":  []any{autoRule("known.example")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	env := s.healthEnv()
	if !env.ProbeDirectAllowed["deepseek"] || env.ProbeProxyAllowed["deepseek"] {
		t.Fatalf("unknown default_path direct health env direct=%v proxy=%v, want direct-only",
			env.ProbeDirectAllowed["deepseek"], env.ProbeProxyAllowed["deepseek"])
	}
	if !env.HostAllowed("unknown.example", false) || env.HostAllowed("unknown.example", true) {
		t.Fatalf("HostAllowed unknown direct=%v proxy=%v, want direct-only",
			env.HostAllowed("unknown.example", false), env.HostAllowed("unknown.example", true))
	}
	var proxyProbes, directProbes atomic.Int64
	s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		if viaProxy {
			proxyProbes.Add(1)
		} else {
			directProbes.Add(1)
		}
		return true, ""
	}))
	if _, perr := s.runRoutesAudit(context.Background(), "manual-audit-pol71", true, false); perr != nil {
		t.Fatal(perr)
	}
	if proxyProbes.Load() != 0 {
		t.Fatalf("audit scheduled proxy probes despite fallback=false: %d", proxyProbes.Load())
	}
	if directProbes.Load() == 0 {
		t.Fatal("audit did not schedule any allowed direct probes")
	}
}
