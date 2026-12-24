package daemon

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL171MainExplicitUDPDisabledRegression33(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	nodes := []any{
		map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1", "protocols": []any{"tcp"}, "udp": false},
		map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
	}
	exits := []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes:        nodes,
		profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "node:B"}}, autoRule("main-udp.example")),
		exits:        exits,
	})

	p, allowed, reason := a.PlanFlow(1, "main-udp.example:443", false)
	if p != "proxy" || len(allowed) == 0 || allowed[0] != "proxy" || reason != "policy_primary" {
		t.Fatalf("TCP PlanFlow=%q/%v/%q want proxy first", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(1, "main-udp.example:443", "proxy", false) {
		t.Fatal("TCP pending main proxy was denied")
	}

	p, allowed, reason = a.PlanFlow(2, "main-udp.example:443", true)
	if p != "alt-b" || len(allowed) == 0 || allowed[0] != "alt-b" {
		t.Fatalf("UDP PlanFlow=%q/%v/%q want alt-b", p, allowed, reason)
	}
	if slicesContains(allowed, "proxy") {
		t.Fatalf("UDP planning kept unsupported main proxy: %v", allowed)
	}
	if a.UpstreamAuthorizedAttempt(2, "main-udp.example:443", "proxy", true) {
		t.Fatal("UDP pending attempt authorized main proxy with explicit udp=false")
	}
	if !a.UpstreamAuthorizedAttempt(2, "main-udp.example:443", "alt-b", true) {
		t.Fatal("UDP pending attempt denied compatible alternate B")
	}
	if a.UpstreamAuthorized("proxy", true) {
		t.Fatal("UpstreamAuthorized(proxy, udp) allowed explicit udp=false main")
	}

	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "main-udp.example", "port": json.Number("443"), "transport": "udp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "alt-b" || out["reason"] != "policy_failover" {
		t.Fatalf("UDP explain=%v want alt-b/policy_failover", out)
	}
	if got, _ := out["allowed"].([]string); len(got) == 0 || got[0] != "alt-b" || slicesContains(got, "proxy") {
		t.Fatalf("UDP explain allowed=%v want alt-b only", got)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if view == nil {
		t.Fatalf("UDP explain missing effective_policy: %v", out)
	}
	if got := skippedReason(view, "vpn"); got != "vpn_forbidden" {
		t.Fatalf("UDP explain skipped vpn=%q want vpn_forbidden view=%v", got, view)
	}
	if state, ok := view["state"].(map[string]any); !ok || len(state) != 0 {
		t.Fatalf("UDP explain fresh state=%#v ok=%v want empty map", view["state"], ok)
	}

	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "main-udp.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_primary" {
		t.Fatalf("TCP explain=%v want proxy/policy_primary", out)
	}
	view, _ = out["effective_policy"].(map[string]any)
	if skippedReason(view, "vpn") != "" {
		t.Fatalf("TCP explain skipped vpn unexpectedly: %v", view)
	}

	t.Run("missing-metadata-keeps-legacy-udp", func(t *testing.T) {
		_, legacy, _ := policySession(t, policyOpts{
			qualityClock: newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()),
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "node:B"}}, autoRule("legacy-udp.example")),
			exits:        exits,
		})
		if p, allowed, _ := legacy.PlanFlow(1, "legacy-udp.example:443", true); p != "proxy" || !slicesContains(allowed, "proxy") {
			t.Fatalf("missing metadata UDP PlanFlow=%q/%v want legacy proxy", p, allowed)
		}
		if !legacy.UpstreamAuthorized("proxy", true) {
			t.Fatal("missing metadata denied legacy UDP main proxy")
		}
	})
}

func TestPOL157StaticForcedVPNBeforePolicyPreferenceRegression33(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_mode"] = "all"
		st.Data["youtube_via_vpn"] = true
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules":  []any{map[string]any{"service": "youtube", "path": "auto"}},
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
	route, ok := firstMatchingProfileRoute(in.ProfileRoutes, "www.youtube.com")
	if !ok || route.Path != "proxy" || !route.Forced {
		t.Fatalf("compiled forced YouTube route=%+v ok=%v want proxy forced routes=%+v", route, ok, in.ProfileRoutes)
	}

	s.publishExecutorMainOutbound(false)
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "www.youtube.com", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	allowed, _ := out["allowed"].([]string)
	if out["route"] != "proxy" || out["reason"] != "policy_forced" || len(allowed) != 1 || allowed[0] != "proxy" {
		t.Fatalf("forced YouTube real-VPN explain=%v want proxy/policy_forced/[proxy]", out)
	}
	if out["decision_source"] != "policy" || out["effective_policy"] != nil {
		t.Fatalf("forced YouTube attribution=%v want explicit policy without effective_policy", out)
	}

	s.publishExecutorMainOutbound(true)
	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "www.youtube.com", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "proxy_forbidden" {
		t.Fatalf("forced YouTube direct-only explain=%v want blocked/proxy_forbidden", out)
	}
}

func TestPOL167StaticExplainParityAndNativeProxyRegression33(t *testing.T) {
	makeServer := func(t *testing.T, reach map[string]any, profile map[string]any) *Server {
		t.Helper()
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = reach
			st.Data["routing_profiles"] = map[string]any{"p": profile}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	params := func(host string) map[string]any {
		return map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"}
	}

	t.Run("explicit-fixed-parity-and-native-proxy", func(t *testing.T) {
		profile := map[string]any{"rules": []any{
			map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"},
			map[string]any{"domains": []any{"fixed-direct.example"}, "path": "direct"},
		}}
		static := makeServer(t, map[string]any{"mode": "off"}, profile)
		static.publishExecutorMainOutbound(false)
		staticOut, perr := static.dispatch("reachability.explain", params("fixed.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		live := makeServer(t, map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}, profile)
		a := buildPolicySession(t, live, newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()), nil)
		defer a.Retire()
		liveOut, perr := live.dispatch("reachability.explain", params("fixed.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		for _, out := range []map[string]any{staticOut, liveOut} {
			allowed, _ := out["allowed"].([]string)
			if out["route"] != "proxy" || out["reason"] != "policy_forced" || out["decision_source"] != "policy" ||
				len(allowed) != 1 || allowed[0] != "proxy" || out["effective_policy"] != nil {
				t.Fatalf("fixed rule explain=%v want proxy/policy_forced/[proxy]/policy", out)
			}
		}
		for _, key := range []string{"route", "reason", "decision_source", "allowed", "confidence"} {
			if !reflect.DeepEqual(staticOut[key], liveOut[key]) {
				t.Fatalf("fixed rule static/live mismatch key=%s static=%v live=%v", key, staticOut[key], liveOut[key])
			}
		}
		staticOut, perr = static.dispatch("reachability.explain", params("fixed-direct.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		if allowed, _ := staticOut["allowed"].([]string); staticOut["route"] != "direct" || len(allowed) != 1 || allowed[0] != "direct" {
			t.Fatalf("fixed direct explain=%v want direct/[direct]", staticOut)
		}

		static.publishExecutorOutboundCapabilitiesWithNative(false, nil, []NativePolicyRule{{
			Action: "proxy", ExactDomains: []string{"fixed.example"},
		}})
		staticOut, perr = static.dispatch("reachability.explain", params("fixed.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		if allowed, _ := staticOut["allowed"].([]string); staticOut["route"] != "proxy" || staticOut["reason"] != "policy_forced" ||
			len(allowed) != 1 || allowed[0] != "proxy" {
			t.Fatalf("fixed working VPN with matching native proxy=%v want proxy/policy_forced/[proxy]", staticOut)
		}
		static.publishExecutorOutboundCapabilitiesWithNative(false, nil, []NativePolicyRule{{
			Action: "block", ExactDomains: []string{"fixed.example"},
		}})
		staticOut, perr = static.dispatch("reachability.explain", params("fixed.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		if staticOut["route"] != "" || staticOut["reason"] != "blocked" {
			t.Fatalf("fixed rule with native block=%v want blocked", staticOut)
		}
	})

	t.Run("exhausted-policy-parity", func(t *testing.T) {
		profile := map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{autoRule("exhausted.example")},
		}
		static := makeServer(t, map[string]any{"mode": "off"}, profile)
		static.publishExecutorMainOutbound(true)
		staticOut, perr := static.dispatch("reachability.explain", params("exhausted.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		live := makeServer(t, map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}, profile)
		a := buildPolicySession(t, live, newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()), nil)
		defer a.Retire()
		a.SetMainOutboundDirect(true)
		live.publishExecutorMainOutbound(true)
		liveOut, perr := live.dispatch("reachability.explain", params("exhausted.example"))
		if perr != nil {
			t.Fatal(perr)
		}
		for _, out := range []map[string]any{staticOut, liveOut} {
			allowed, ok := out["allowed"].([]string)
			if out["route"] != "" || out["reason"] != "policy_exhausted" || !ok || len(allowed) != 0 ||
				out["exhausted"] != true || out["decision_source"] != "profile_policy" {
				t.Fatalf("exhausted explain=%v want policy_exhausted/allowed[]/exhausted=true", out)
			}
			view, _ := out["effective_policy"].(map[string]any)
			if view == nil {
				t.Fatalf("exhausted explain missing effective_policy: %v", out)
			}
			if state, ok := view["state"].(map[string]any); !ok || len(state) != 0 {
				t.Fatalf("exhausted explain state=%#v ok=%v want empty map", view["state"], ok)
			}
			if view["primary"] != "" || view["reason"] != "policy_exhausted" || view["exhausted"] != true {
				t.Fatalf("exhausted effective_policy=%v", view)
			}
			if got, _ := view["allowed"].([]string); len(got) != 0 {
				t.Fatalf("exhausted effective_policy allowed=%v", view["allowed"])
			}
		}
		for _, key := range []string{"route", "reason", "allowed", "exhausted", "decision_source", "policy_source"} {
			if !reflect.DeepEqual(staticOut[key], liveOut[key]) {
				t.Fatalf("exhausted static/live mismatch key=%s static=%v live=%v", key, staticOut[key], liveOut[key])
			}
		}
		sv, _ := staticOut["effective_policy"].(map[string]any)
		lv, _ := liveOut["effective_policy"].(map[string]any)
		if !reflect.DeepEqual(sv, lv) {
			t.Fatalf("exhausted effective_policy mismatch:\nstatic=%#v\nlive=%#v", sv, lv)
		}
	})
}

func TestPOL172FreshAndPopulatedExplainStateRegression33(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile:      policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}, "failure_threshold": 1}, autoRule("state-fresh.example")),
	})
	params := map[string]any{"host": "state-fresh.example", "port": json.Number("443"), "transport": "tcp"}
	out, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	state, ok := view["state"].(map[string]any)
	if !ok || len(state) != 0 {
		t.Fatalf("fresh live explain state=%#v ok=%v want empty map", view["state"], ok)
	}
	a.ObserveAt(a.Epoch(), "state-fresh.example:443", "direct", false, false)
	out, perr = s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ = out["effective_policy"].(map[string]any)
	state, ok = view["state"].(map[string]any)
	if !ok || len(state) == 0 {
		t.Fatalf("populated live explain state=%#v ok=%v want candidate evidence preserved", view["state"], ok)
	}

	static, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := static.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules":  []any{autoRule("state-static.example")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	out, perr = static.dispatch("reachability.explain", map[string]any{
		"host": "state-static.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ = out["effective_policy"].(map[string]any)
	state, ok = view["state"].(map[string]any)
	if !ok || len(state) != 0 {
		t.Fatalf("fresh static explain state=%#v ok=%v want empty map", view["state"], ok)
	}
}
