package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL167NativeHealthRestrictionsRegression31(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}},
			autoRule("auto.example")),
	})
	a.SetNativePolicyRules([]NativePolicyRule{
		{Action: "proxy", ExactDomains: []string{"api.deepseek.com"}},
		{Action: "block", SuffixDomains: []string{"blocked.example"}},
		{Action: "proxy", Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}},
		{Action: "block", Prefixes: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}},
	})
	st, _ := s.store.Load()
	hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
	if hp.routeAllowed("api.deepseek.com", false) || !hp.routeAllowed("api.deepseek.com", true) {
		t.Fatalf("native proxy domain permissions direct=%v proxy=%v",
			hp.routeAllowed("api.deepseek.com", false), hp.routeAllowed("api.deepseek.com", true))
	}
	if hp.routeAllowed("blocked.example", false) || hp.routeAllowed("blocked.example", true) {
		t.Fatal("native block domain permitted health probe")
	}
	if hp.routeAllowed("sub.blocked.example", false) || hp.routeAllowed("sub.blocked.example", true) {
		t.Fatal("native block suffix permitted health probe")
	}
	if hp.routeAllowedResolved("api.deepseek.com", "203.0.113.10", false) {
		t.Fatal("native proxy CIDR permitted direct resolved probe")
	}
	if !hp.routeAllowedResolved("api.deepseek.com", "203.0.113.10", true) {
		t.Fatal("native proxy CIDR denied proxy resolved probe")
	}
	if hp.routeAllowedResolved("unrelated.example", "198.51.100.10", false) ||
		hp.routeAllowedResolved("unrelated.example", "198.51.100.10", true) {
		t.Fatal("native block CIDR permitted resolved probe")
	}
	if !hp.routeAllowedResolved("unrelated.example", "192.0.2.10", false) {
		t.Fatal("unrelated resolved probe was denied")
	}
	env := s.healthEnvForState(st)
	if env.HostAllowed("api.deepseek.com", false) || !env.HostAllowed("api.deepseek.com", true) {
		t.Fatalf("health env native proxy direct=%v proxy=%v",
			env.HostAllowed("api.deepseek.com", false), env.HostAllowed("api.deepseek.com", true))
	}
	if env.AddressAllowed("unrelated.example", "198.51.100.10", false) {
		t.Fatal("health env native CIDR block permitted direct resolved probe")
	}
	if env.ProbeDirectAllowed["deepseek"] || !env.ProbeProxyAllowed["deepseek"] {
		t.Fatalf("health env deepseek direct=%v proxy=%v want false/true",
			env.ProbeDirectAllowed["deepseek"], env.ProbeProxyAllowed["deepseek"])
	}
}

func TestPOL166RawSpecificityHealthRegression31(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{}}}
		st.Data["routing_active"] = "p"
		st.Data["xray_routes"] = map[string]any{
			"example.org":       map[string]any{"route": "proxy", "server": "B"},
			"child.example.org": "proxy",
		}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	s.publishExecutorOutboundCapabilities(true, map[string]bool{"B": false})
	hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
	if !hp.routeAllowed("example.org", true) {
		t.Fatal("parent route via real named VPN was denied")
	}
	if hp.routeAllowed("child.example.org", true) {
		t.Fatal("more-specific unnamed raw child inherited parent named VPN capability")
	}
	if hp.routeAllowed("deep.child.example.org", true) {
		t.Fatal("descendant of unnamed raw child inherited named VPN capability")
	}
}

func TestPOL168FixedNamedVPNPlanningRegression31(t *testing.T) {
	for _, mainDirect := range []bool{false, true} {
		for _, bDirect := range []bool{false, true} {
			name := "A-vpn/B-vpn"
			switch {
			case mainDirect && !bDirect:
				name = "A-direct/B-vpn"
			case !mainDirect && bDirect:
				name = "A-vpn/B-direct"
			case mainDirect && bDirect:
				name = "A-direct/B-direct"
			}
			setup := func(t *testing.T, bind bool) (*Server, *AdaptiveSession) {
				t.Helper()
				s, err := NewServer(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.Save(func(st *storage.State) {
					st.Data["automation"] = degradeSwitchAuto(t).ToMap()
					st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
						map[string]any{"domains": []any{"bank.example"}, "path": "vpn", "server": "B"},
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
				a := s.newAdaptive(st, "A", in)
				if a == nil {
					t.Fatal("adaptive session not created")
				}
				if bind {
					a.ConfigureExits([]AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp"}}}, nil)
				}
				if mainDirect {
					a.SetMainOutboundDirect(true)
				}
				s.publishExecutorOutboundCapabilities(mainDirect, map[string]bool{"B": bDirect})
				a.Ready()
				t.Cleanup(a.Retire)
				return s, a
			}
			checkExplain := func(t *testing.T, s *Server) {
				t.Helper()
				out, perr := s.dispatch("reachability.explain", map[string]any{
					"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
				})
				if perr != nil {
					t.Fatal(perr)
				}
				if !bDirect && out["route"] != "proxy" {
					t.Fatalf("ordinary engine named route explain=%v want proxy", out)
				}
				if bDirect && out["route"] == "proxy" {
					t.Fatalf("direct-only named route kept proxy out=%v", out)
				}
			}

			t.Run("unbound/"+name, func(t *testing.T) {
				s, a := setup(t, false)
				if p, allowed, _ := a.PlanFlow(1, "bank.example:443", false); p != "" || len(allowed) != 0 {
					t.Fatalf("private relay without B binding PlanFlow=%q/%v want rejected", p, allowed)
				}
				for _, tag := range []string{"proxy", "direct", "alt-b"} {
					if a.UpstreamAuthorizedAttempt(1, "bank.example:443", tag, false) {
						t.Fatalf("private relay without B binding authorized %s", tag)
					}
				}
				checkExplain(t, s)
			})

			t.Run("bound/"+name, func(t *testing.T) {
				s, a := setup(t, true)
				wantProxy := !bDirect
				p, allowed, _ := a.PlanFlow(1, "bank.example:443", false)
				if wantProxy {
					if p != "alt-b" || len(allowed) != 1 || allowed[0] != "alt-b" {
						t.Fatalf("bound named VPN PlanFlow=%q/%v want alt-b/[alt-b]", p, allowed)
					}
				} else if p != "" || len(allowed) != 0 {
					t.Fatalf("bound direct-only named VPN PlanFlow=%q/%v want rejected", p, allowed)
				}
				if got := a.UpstreamAuthorizedAttempt(1, "bank.example:443", "alt-b", false); got != wantProxy {
					t.Fatalf("actual B attempt authorized=%v want %v", got, wantProxy)
				}
				for _, tag := range []string{"proxy", "direct"} {
					if a.UpstreamAuthorizedAttempt(1, "bank.example:443", tag, false) {
						t.Fatalf("bound named VPN authorized mismatched private tag %s", tag)
					}
				}
				checkExplain(t, s)
				if wantProxy {
					var directCalls, proxyCalls, altCalls atomic.Int64
					base := fakeUpstreamDialer(map[string]bool{}, map[string]string{
						"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|", "alt-upstream": "ALT|",
					}, nil)
					dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
						switch addr {
						case "direct-upstream":
							directCalls.Add(1)
						case "proxy-upstream":
							proxyCalls.Add(1)
						case "alt-upstream":
							altCalls.Add(1)
						}
						return base(ctx, network, addr)
					}
					_, addr := newPolicyRelay(t, a, dial)
					c, err := dialPolicySOCKSServer(t, addr, "bank.example:443")
					if err != nil {
						t.Fatal(err)
					}
					readExactly(t, c, "ALT|")
					c.Close()
					if directCalls.Load() != 0 || proxyCalls.Load() != 0 || altCalls.Load() != 1 {
						t.Fatalf("named VPN private relay dialed direct=%d proxy=%d alt=%d want 0/0/1",
							directCalls.Load(), proxyCalls.Load(), altCalls.Load())
					}
					// Revocation of B capability must reject pending and new attempts.
					s.publishExecutorOutboundCapabilities(mainDirect, map[string]bool{"B": true})
					if p, allowed, _ := a.PlanFlow(2, "bank.example:443", false); p != "" || len(allowed) != 0 {
						t.Fatalf("revoked named VPN PlanFlow=%q/%v want rejected", p, allowed)
					}
					if a.UpstreamAuthorizedAttempt(1, "bank.example:443", "alt-b", false) {
						t.Fatal("revoked named VPN authorized pending attempt")
					}
				}
			})
		}
	}
}

func TestPOL91InactivePolicyPreservesRawOrderingRegression31(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false})
	rules := []any{
		map[string]any{"domains": []any{"sub.example.org"}, "path": "auto"},
		map[string]any{"domains": []any{"example.org"}, "path": "vpn"},
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{"sub.example.org": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  rules,
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	stWith, _ := s.store.Load()
	inWith, err := s.buildRoutingInput(stWith, initialRouting(stWith))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(inWith.ProfileRoutes, "sub.example.org"); got != "proxy" {
		t.Fatalf("inactive-policy first route=%q want proxy rules=%+v", got, inWith.ProfileRoutes)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": rules}}
	}); err != nil {
		t.Fatal(err)
	}
	stWithout, _ := s.store.Load()
	inWithout, err := s.buildRoutingInput(stWithout, initialRouting(stWithout))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(inWithout.ProfileRoutes, "sub.example.org"); got != "proxy" {
		t.Fatalf("no-policy first route=%q want proxy rules=%+v", got, inWithout.ProfileRoutes)
	}
	if !reflect.DeepEqual(inWith.ProfileRoutes, inWithout.ProfileRoutes) {
		t.Fatalf("inactive policy changed compiled routes:\nwith=%+v\nwithout=%+v", inWith.ProfileRoutes, inWithout.ProfileRoutes)
	}
}

func TestPOL167StaticNativeSnapshotHealthExplainRegression32(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	automation := degradeSwitchAuto(t).ToMap()
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = automation
		st.Data["reachability"] = map[string]any{"mode": "off"}
	}); err != nil {
		t.Fatal(err)
	}
	rules := []NativePolicyRule{
		{Action: "proxy", ExactDomains: []string{"api.example"}},
		{Action: "block", SuffixDomains: []string{"blocked.example"}},
		{Action: "proxy", Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}},
		{Action: "block", Prefixes: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}},
	}
	s.publishExecutorOutboundCapabilitiesWithNative(false, nil, rules)
	st, _ := s.store.Load()
	hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
	if hp.routeAllowed("api.example", false) || !hp.routeAllowed("api.example", true) {
		t.Fatalf("static native proxy domain direct=%v proxy=%v want false/true",
			hp.routeAllowed("api.example", false), hp.routeAllowed("api.example", true))
	}
	if hp.routeAllowed("sub.blocked.example", false) || hp.routeAllowed("sub.blocked.example", true) {
		t.Fatal("static native block domain permitted probe")
	}
	if hp.routeAllowedResolved("api.example", "203.0.113.10", false) ||
		!hp.routeAllowedResolved("api.example", "203.0.113.10", true) {
		t.Fatal("static native proxy CIDR health mismatch")
	}
	if hp.routeAllowedResolved("unrelated.example", "198.51.100.10", false) ||
		hp.routeAllowedResolved("unrelated.example", "198.51.100.10", true) {
		t.Fatal("static native block CIDR permitted health probe")
	}
	if !hp.routeAllowedResolved("unrelated.example", "192.0.2.10", false) {
		t.Fatal("static unrelated resolved probe denied")
	}
	env := s.healthEnvForState(st)
	if env.HostAllowed("api.example", false) || !env.HostAllowed("api.example", true) {
		t.Fatalf("static health env native proxy direct=%v proxy=%v", env.HostAllowed("api.example", false), env.HostAllowed("api.example", true))
	}
	if env.AddressAllowed("unrelated.example", "198.51.100.10", false) {
		t.Fatal("static health env native block CIDR permitted probe")
	}
	for _, tc := range []struct {
		host, reason string
	}{
		{"api.example", "policy_forced"},
		{"sub.blocked.example", "blocked"},
		{"192.0.2.10", ""},
	} {
		out, perr := s.dispatch("reachability.explain", map[string]any{
			"host": tc.host, "port": json.Number("443"), "transport": "tcp",
		})
		if perr != nil {
			t.Fatal(perr)
		}
		switch tc.host {
		case "api.example":
			if out["route"] != "proxy" || out["reason"] != tc.reason {
				t.Fatalf("static explain api=%v want proxy/%s", out, tc.reason)
			}
		case "sub.blocked.example":
			if out["route"] != "" || out["reason"] != tc.reason {
				t.Fatalf("static explain blocked=%v want blocked", out)
			}
		default:
			if out["route"] == "blocked" || out["reason"] == "blocked" {
				t.Fatalf("static explain unrelated blocked by native: %v", out)
			}
		}
	}
	// Replacing/clearing published restrictions must drop stale native rules.
	s.publishExecutorOutboundCapabilitiesWithNative(false, nil, nil)
	st, _ = s.store.Load()
	hp = s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
	if !hp.routeAllowed("sub.blocked.example", false) || !hp.routeAllowed("sub.blocked.example", true) {
		t.Fatal("cleared static native rules still restricted health")
	}
}
