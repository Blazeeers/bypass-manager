package routing

import (
	"encoding/json"
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

func TestProfilePolicyValidationIncludingInactive(t *testing.T) {
	bad := []string{
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":[]}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct","direct"]}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct","typo"]}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["node:"]}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"failure_threshold":9}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"cooldown_seconds":1}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"recovery_successes":0,"exhaustion":"bad"}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"return":"yes"}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"extra":true}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[{"domains":["x.example"],"path":"direct","policy":{"strategies":["vpn"]}}]}},"routing_active":"a"}`,
		// Inactive profile must be validated too.
		`{"routing_profiles":{"a":{"rules":[]},"inactive":{"rules":[],"policy":{"strategies":["bogus"]}}},"routing_active":"a"}`,
		`{"routing_profiles":{"inactive":{"rules":[],"policy":{"strategies":["bogus"]}}},"routing_active":""}`,
	}
	for i, raw := range bad {
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveProfiles(data); err == nil {
			t.Errorf("case %d accepted: %s", i, raw)
		}
	}
	valid := `{"routing_profiles":{"a":{"policy":{"strategies":["direct","zapret","vpn","node:b"],"failure_threshold":2,"cooldown_seconds":30,"return":true,"recovery_successes":2,"exhaustion":"last"},"rules":[{"service":"youtube","path":"vpn"},{"domains":["auto.example"],"path":"auto"}]},"inactive":{"rules":[],"policy":{"strategies":["vpn"]}}},"routing_active":"a"}`
	var data map[string]any
	if err := json.Unmarshal([]byte(valid), &data); err != nil {
		t.Fatal(err)
	}
	sel, err := ResolveProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	if sel.Policy == nil || len(sel.Policy.Strategies) != 4 || sel.Policy.Strategies[3] != "node:b" {
		t.Fatalf("policy = %+v", sel.Policy)
	}
	if got := sel.PolicyView(); got == nil || got["source"] != "profile" {
		t.Fatalf("policy view = %v", got)
	}
	// Backward compatibility: absence of policy leaves Selection.Policy nil.
	var legacy map[string]any
	_ = json.Unmarshal([]byte(`{"routing_profiles":{"a":{"rules":[{"domains":["x.example"],"path":"auto"}]}},"routing_active":"a"}`), &legacy)
	old, err := ResolveProfiles(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if old.Policy != nil {
		t.Fatalf("legacy policy unexpectedly set: %+v", old.Policy)
	}
}

func TestProfilePolicyCompileStatic(t *testing.T) {
	sel := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct", "vpn"}}, Rules: []ProfileRule{
		{Domains: []string{"auto.example"}, Path: "auto"},
		{Domains: []string{"fixed.example"}, Path: "direct"},
	}}
	routes := sel.Compile(Layers{}, false, false)
	if len(routes) != 2 || routes[0].Target != "fixed.example" || routes[0].Path != "direct" || routes[1].Target != "auto.example" || routes[1].Path != "direct" {
		t.Fatalf("routes = %+v", routes)
	}
	fullSel := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}, Rules: []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}}}
	routes = fullSel.Compile(Layers{}, false, true)
	if len(routes) != 1 || routes[0].Path != "block" {
		t.Fatalf("full tunnel policy without VPN = %+v", routes)
	}
	vpnSel := Selection{Policy: &ProfilePolicy{Strategies: []string{"vpn", "direct"}}, Rules: []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}}}
	routes = vpnSel.Compile(Layers{}, false, false)
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("vpn policy = %+v", routes)
	}
}

func TestEvaluatePolicyCapabilitiesAndExhaustion(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	policy := ProfilePolicy{Strategies: []string{"direct", "zapret", "vpn", "node:b"}}
	caps := PolicyCapabilities{
		DirectAllowed: true, ProxyAllowed: true, ZapretAvailable: true,
		Exits: map[string]string{"b": "alt-b"}, AuthorizedNodes: map[string]bool{"b": true},
	}
	dec := EvaluatePolicy(policy, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "direct" || len(dec.Allowed) != 3 || dec.Allowed[0] != "direct" || dec.Allowed[1] != "proxy" || dec.Allowed[2] != "alt-b" {
		t.Fatalf("decision = %+v", dec)
	}
	found := false
	for _, s := range dec.Skipped {
		if s.Strategy == "zapret" && s.Reason == "same_transport_interceptor" {
			found = true
		}
	}
	if !found {
		t.Fatalf("interceptor duplicate not explained: %+v", dec.Skipped)
	}
	// No fallback: only primary attempted.
	noFallback := EvaluatePolicy(policy, caps, PolicyOptions{AllowFallback: false}, nil, now)
	if len(noFallback.Allowed) != 1 || noFallback.Allowed[0] != "direct" {
		t.Fatalf("fallback disabled: %+v", noFallback)
	}
	// Zapret without module is skipped with reason, next VPN wins.
	zap := ProfilePolicy{Strategies: []string{"zapret", "vpn"}}
	capsZapOff := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	dec = EvaluatePolicy(zap, capsZapOff, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "proxy" || dec.Reason != "policy_failover" {
		t.Fatalf("zapret unavailable: %+v", dec)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != "module_unavailable" {
		t.Fatalf("zapret skip = %+v", dec.Skipped)
	}
	// Direct forbidden by stronger safety (VPN-only/full tunnel): no direct.
	capsNoDirect := caps
	capsNoDirect.DirectAllowed = false
	dec = EvaluatePolicy(policy, capsNoDirect, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "proxy" || len(dec.Allowed) != 2 || dec.Allowed[0] != "proxy" || dec.Allowed[1] != "alt-b" {
		t.Fatalf("vpn-only safety = %+v", dec)
	}
	// Node unauthorized vs authorized but not configured.
	dec = EvaluatePolicy(ProfilePolicy{Strategies: []string{"node:c"}}, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "" || dec.Reason != "policy_exhausted" || dec.Skipped[0].Reason != "node_unauthorized" {
		t.Fatalf("unauthorized node = %+v", dec)
	}
	caps.AuthorizedNodes["c"] = true
	dec = EvaluatePolicy(ProfilePolicy{Strategies: []string{"node:c"}}, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Skipped[0].Reason != "node_unavailable" {
		t.Fatalf("unavailable node = %+v", dec)
	}
	// Policy without VPN never produces proxy, even with fallback/alternate.
	dec = EvaluatePolicy(ProfilePolicy{Strategies: []string{"direct", "zapret"}}, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "direct" || len(dec.Allowed) != 1 || dec.Allowed[0] != "direct" {
		t.Fatalf("no-vpn policy = %+v", dec)
	}
}

func TestEvaluatePolicyTGWSContext(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	p := ProfilePolicy{Strategies: []string{"tgws", "vpn"}}
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true, TGWSContext: true, TGWSModule: true}
	dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "proxy" || dec.Skipped[0].Reason != "tgws_client_scoped" {
		t.Fatalf("captured context = %+v", dec)
	}
	caps.TGWSClient = true
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "tgws" || len(dec.Allowed) != 2 || dec.Allowed[1] != "proxy" {
		t.Fatalf("telegram client context = %+v", dec)
	}
	caps.TGWSContext = false
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "proxy" || dec.Skipped[0].Reason != "tgws_unsupported_context" {
		t.Fatalf("unsupported context = %+v", dec)
	}
}

func TestEvaluatePolicyFailoverRecoveryExhaustion(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	p := ProfilePolicy{
		Strategies: []string{"direct", "vpn"}, FailureThreshold: 2, CooldownSeconds: 30,
		Return: boolPtr(true), RecoverySuccesses: 2, Exhaustion: "block",
	}
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	st := &PolicyDestinationState{}
	if tr := st.RecordFailure("direct", start, p); tr.Down {
		t.Fatalf("first failure must keep candidate suspect: %+v", tr)
	}
	if tr := st.RecordFailure("direct", start.Add(time.Second), p); !tr.Down {
		t.Fatalf("threshold not reached: %+v", tr)
	}
	dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(2*time.Second))
	if dec.Primary != "proxy" || dec.Reason != "policy_failover" || len(dec.Allowed) != 1 {
		t.Fatalf("failover = %+v", dec)
	}
	// Cooldown still active.
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(20*time.Second))
	if dec.Primary != "proxy" {
		t.Fatalf("cooldown failover = %+v", dec)
	}
	// Cooldown expired: bounded retry trial for restored path.
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(40*time.Second))
	if dec.Primary != "direct" || dec.Reason != "policy_recovering" || !dec.Recovering {
		t.Fatalf("recovery trial = %+v", dec)
	}
	if tr := st.RecordSuccess("direct", start.Add(41*time.Second), p); !tr.Recovering || tr.Recovered {
		t.Fatalf("first success = %+v", tr)
	}
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(42*time.Second))
	if dec.Primary != "direct" || dec.Reason != "policy_recovering" {
		t.Fatalf("still recovering = %+v", dec)
	}
	if tr := st.RecordSuccess("direct", start.Add(43*time.Second), p); !tr.Recovered {
		t.Fatalf("second success did not restore: %+v", tr)
	}
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(44*time.Second))
	if dec.Primary != "direct" || dec.Reason != "policy_primary" {
		t.Fatalf("restored = %+v", dec)
	}
	// Both candidates down: exhaustion block adds no route; last retries a listed route.
	st.RecordFailure("direct", start.Add(50*time.Second), p)
	st.RecordFailure("direct", start.Add(51*time.Second), p)
	st.RecordFailure("proxy", start.Add(52*time.Second), p)
	st.RecordFailure("proxy", start.Add(53*time.Second), p)
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(54*time.Second))
	if dec.Primary != "" || len(dec.Allowed) != 0 || dec.Reason != "policy_exhausted" || !dec.Exhausted {
		t.Fatalf("exhausted block = %+v", dec)
	}
	p.Exhaustion = "last"
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(54*time.Second))
	if dec.Primary != "proxy" || len(dec.Allowed) != 1 || dec.Reason != "policy_exhausted_last" {
		t.Fatalf("exhausted last = %+v", dec)
	}
	// Return disabled keeps failed candidate down.
	p.Exhaustion = "block"
	p.Return = boolPtr(false)
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(500*time.Second))
	if dec.Primary != "" || dec.Reason != "policy_exhausted" {
		t.Fatalf("return disabled = %+v", dec)
	}
}

func TestProfilePolicyExplicitZeroAndNullRejected(t *testing.T) {
	fields := []string{
		`"failure_threshold":0`, `"failure_threshold":null`,
		`"cooldown_seconds":0`, `"cooldown_seconds":null`,
		`"recovery_successes":0`, `"recovery_successes":null`,
	}
	for _, field := range fields {
		for _, raw := range []string{
			`{"routing_profiles":{"active":{"rules":[],"policy":{"strategies":["vpn"],` + field + `}}},"routing_active":"active"}`,
			`{"routing_profiles":{"active":{"rules":[],"policy":{"strategies":["vpn"],` + field + `},"inactive":{"rules":[]}}},"routing_active":"active"}`,
			`{"routing_profiles":{"inactive":{"rules":[],"policy":{"strategies":["vpn"],` + field + `}}},"routing_active":""}`,
			`{"routing_profiles":{"p":{"rules":[{"domains":["x.example"],"path":"auto","policy":{"strategies":["vpn"],` + field + `}}]}},"routing_active":"p"}`,
			`{"routing_profiles":{"p":{"rules":[{"domains":["x.example"],"path":"auto","policy":null}]}},"routing_active":"p"}`,
			`{"routing_profiles":{"p":{"rules":[],"policy":null}},"routing_active":"p"}`,
		} {
			var data map[string]any
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				t.Fatal(err)
			}
			if _, err := ResolveProfiles(data); err == nil {
				t.Errorf("field %s accepted: %s", field, raw)
			}
		}
	}
}

func TestCompilePolicyStrongerLayersAndTGWSRule(t *testing.T) {
	policy := &ProfilePolicy{Strategies: []string{"direct"}}
	sel := Selection{Policy: policy, Rules: []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}}}
	for name, tc := range map[string]struct {
		layers Layers
		want   string
	}{
		"user":       {Layers{User: map[string]Path{"auto.example": PathProxy}}, "proxy"},
		"escalation": {Layers{Escalation: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceEscalation}}}, "direct"},
		"zapret_off": {Layers{ZapretOff: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceZapretOff}}}, "direct"},
	} {
		routes := sel.Compile(tc.layers, false, false)
		if len(routes) != 1 || routes[0].Path != tc.want {
			t.Fatalf("%s layer result: %+v want %s", name, routes, tc.want)
		}
	}
	tgwsSel := Selection{Rules: []ProfileRule{{
		Service: "telegram", Domains: []string{"telegram.org"}, Path: "tgws",
		Policy: &ProfilePolicy{Strategies: []string{"direct"}},
	}}}
	routes := tgwsSel.Compile(Layers{}, false, false)
	if len(routes) != 1 || routes[0].Path != "direct" {
		t.Fatalf("tgws rule policy ignored: %+v", routes)
	}
	// Policy is ignored in manual/static when select_path is disabled.
	gated := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: false})
	if len(gated) != 1 || gated[0].Path != "direct" { // legacy auto default direct (no layer)
		t.Fatalf("disabled select_path policy application: %+v", gated)
	}
	vpnSel := Selection{Policy: &ProfilePolicy{Strategies: []string{"vpn"}}, Rules: []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}}}
	gated = vpnSel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: false})
	if len(gated) != 1 || gated[0].Path != "direct" {
		t.Fatalf("manual static gate changed legacy path: %+v", gated)
	}
}

func TestStaticPolicyPathDoesNotSubstituteUnlistedExits(t *testing.T) {
	if got := StaticPolicyPath(ProfilePolicy{Strategies: []string{"node:missing"}}, true, false); got != "block" {
		t.Fatalf("node-only static = %q, want block", got)
	}
	if got := StaticPolicyPath(ProfilePolicy{Strategies: []string{"tgws"}}, true, false); got != "block" {
		t.Fatalf("tgws-only static = %q, want block", got)
	}
	if got := StaticPolicyPath(ProfilePolicy{Strategies: []string{"tgws", "vpn"}}, false, false); got != "proxy" {
		t.Fatalf("explicit vpn fallback static = %q, want proxy", got)
	}
	if got := StaticPolicyPath(ProfilePolicy{Strategies: []string{"direct"}}, false, true); got != "block" {
		t.Fatalf("full tunnel direct-only = %q, want block", got)
	}
}

func TestEvaluatePolicyFallbackGateBeforeSelection(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	start := time.Unix(1700000000, 0).UTC()
	for _, exhaustion := range []string{"block", "last"} {
		p := ProfilePolicy{Strategies: []string{"vpn", "direct"}, FailureThreshold: 1, Return: boolPtr(false), Exhaustion: exhaustion}
		st := &PolicyDestinationState{}
		st.RecordFailure("proxy", start, p)
		dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, now.Add(time.Second))
		if dec.Primary != "direct" {
			t.Fatalf("fallback=true direct expected as control: %+v", dec)
		}
		dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: false, UseState: true}, st, now.Add(time.Second))
		if dec.Primary == "direct" || len(dec.Allowed) > 0 && dec.Allowed[0] == "direct" {
			t.Fatalf("fallback=false promoted direct after failure (%s): %+v", exhaustion, dec)
		}
		capsZapretOff := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
		unsupported := ProfilePolicy{Strategies: []string{"zapret", "direct"}, Exhaustion: exhaustion}
		dec = EvaluatePolicy(unsupported, capsZapretOff, PolicyOptions{AllowFallback: false}, nil, now)
		if dec.Primary == "direct" {
			t.Fatalf("fallback=false promoted unsupported fallback (%s): %+v", exhaustion, dec)
		}
	}
}

func TestEvaluatePolicyRecoveryTrialBoundAndRestoreDirect(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	p := ProfilePolicy{Strategies: []string{"direct", "vpn"}, FailureThreshold: 1, CooldownSeconds: 30, Return: boolPtr(true), RecoverySuccesses: 2}
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	st := &PolicyDestinationState{}
	st.RecordFailure("direct", start, p)
	// Cooldown expired but an outstanding trial blocks another promotion.
	c := st.Candidates["direct"]
	c.TrialUntil = start.Add(40 * time.Second)
	st.Candidates["direct"] = c
	dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(35*time.Second))
	if dec.Primary != "proxy" || dec.Reason != "policy_failover" {
		t.Fatalf("active trial should keep healthy fallback: %+v", dec)
	}
	for _, s := range dec.Skipped {
		if s.Strategy == "direct" && s.Reason == "recovery_trial_active" {
			goto trialOK
		}
	}
	t.Fatalf("missing trial-active reason: %+v", dec.Skipped)
trialOK:
	// After timeout release a new bounded trial is allowed.
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(41*time.Second))
	if dec.Primary != "direct" || !dec.Trial || !dec.Recovering {
		t.Fatalf("timeout did not release trial: %+v", dec)
	}
	// restore_direct=false blocks returning to direct.
	dec = EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true, DirectRecoveryBlocked: true}, st, start.Add(41*time.Second))
	if dec.Primary != "proxy" {
		t.Fatalf("restore_direct=false still promoted direct: %+v", dec)
	}
}

func TestPOL20AuditLayerFilteredByPolicy(t *testing.T) {
	auto := func(policy *ProfilePolicy) Selection {
		return Selection{Policy: policy, Rules: []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}}}
	}
	// Direct audit evidence cannot introduce direct for a VPN-only policy.
	sel := auto(&ProfilePolicy{Strategies: []string{"vpn"}})
	layers := Layers{Audit: []Override{{Domain: "auto.example", Path: PathDirect, Source: SourceAudit}}}
	routes := sel.Compile(layers, false, false)
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("stale direct audit over vpn-only policy: %+v", routes)
	}
	// Proxy audit evidence cannot introduce VPN for a local-only policy.
	local := auto(&ProfilePolicy{Strategies: []string{"direct"}})
	proxyLayers := Layers{Audit: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceAudit}}}
	routes = local.Compile(proxyLayers, false, false)
	if len(routes) != 1 || routes[0].Path != "direct" {
		t.Fatalf("stale proxy audit over direct-only policy: %+v", routes)
	}
	// Explicit user/escalation restrictions still win even if unlisted.
	routes = local.Compile(Layers{User: map[string]Path{"auto.example": PathProxy}}, false, false)
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("explicit user proxy restriction lost: %+v", routes)
	}
	// Audit transport listed in a multi-path policy is retained.
	mixed := auto(&ProfilePolicy{Strategies: []string{"direct", "vpn"}})
	routes = mixed.Compile(proxyLayers, false, false)
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("listed audit proxy lost: %+v", routes)
	}
}

func TestPOL23ProbePrecedenceAndStaticOrder(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		parent := ProfileRule{Domains: []string{"example.org"}, Path: "auto"}
		blocked := ProfileRule{Domains: []string{"private.example.org"}, Path: "block"}
		rules := []ProfileRule{parent, blocked}
		if reverse {
			rules = []ProfileRule{blocked, parent}
		}
		sel := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}, Rules: rules}
		if direct, proxy := sel.ProbePermissions("private.example.org", false, false); direct || proxy {
			t.Fatalf("reverse=%v child block permissions = %t/%t", reverse, direct, proxy)
		}
		vpnChild := ProfileRule{Domains: []string{"private.example.org"}, Path: "vpn"}
		rules = []ProfileRule{parent, vpnChild}
		if reverse {
			rules = []ProfileRule{vpnChild, parent}
		}
		sel = Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}, Rules: rules}
		if direct, proxy := sel.ProbePermissions("private.example.org", false, false); direct || !proxy {
			t.Fatalf("reverse=%v child vpn permissions = %t/%t", reverse, direct, proxy)
		}
		if direct, _ := sel.ProbePermissions("example.org", false, false); !direct {
			t.Fatalf("reverse=%v parent auto direct denied", reverse)
		}
		routes := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
		if len(routes) != 2 || routes[0].Target != "private.example.org" || routes[1].Target != "example.org" {
			t.Fatalf("reverse=%v static order = %+v", reverse, routes)
		}
	}
}

func TestPOL24StaticFallbackGateDomainsProcessGame(t *testing.T) {
	sel := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"zapret", "direct"}},
		Rules: []ProfileRule{
			{Domains: []string{"auto.example"}, Path: "auto"},
			{Process: "game.exe", Path: "auto"},
			{GamePort: 24900, Path: "auto"},
		},
	}
	disabled := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true, FallbackDisabled: true})
	for _, r := range disabled {
		if r.Path != "block" {
			t.Fatalf("fallback=false static rule %+v path=%q want block", r, r.Path)
		}
	}
	enabled := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
	for _, r := range enabled {
		if r.Path != "direct" {
			t.Fatalf("fallback=true static rule %+v path=%q want direct", r, r.Path)
		}
	}
	// With Zapret available the first permitted step is direct in both cases.
	zapOn := sel.CompileWithOptions(Layers{}, true, false, CompileOptions{SelectPath: true, FallbackDisabled: true})
	for _, r := range zapOn {
		if r.Path != "direct" {
			t.Fatalf("zapret available static rule %+v path=%q want direct", r, r.Path)
		}
	}
}

func TestPOL27UnmatchedProbePermissionsUseProfilePolicy(t *testing.T) {
	vpn := Selection{Policy: &ProfilePolicy{Strategies: []string{"vpn"}}}
	if direct, proxy := vpn.ProbePermissions("github.com", false, false); direct || !proxy {
		t.Fatalf("unmatched vpn policy permissions = %t/%t", direct, proxy)
	}
	local := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}}
	if direct, proxy := local.ProbePermissions("github.com", false, false); !direct || proxy {
		t.Fatalf("unmatched direct policy permissions = %t/%t", direct, proxy)
	}
}

func TestPOL29ExplicitZapretProbePermission(t *testing.T) {
	sel := Selection{Rules: []ProfileRule{{Domains: []string{"zap.example"}, Path: "zapret"}}}
	if direct, proxy := sel.ProbePermissions("zap.example", false, false); direct || !proxy {
		t.Fatalf("zapret stopped permissions = %t/%t", direct, proxy)
	}
	if direct, proxy := sel.ProbePermissions("zap.example", true, false); !direct || !proxy {
		t.Fatalf("zapret running permissions = %t/%t", direct, proxy)
	}
}

func TestPOL30LayerOverridesMatchTheirOwnTargets(t *testing.T) {
	sel := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"direct", "vpn"}},
		Rules: []ProfileRule{
			{Domains: []string{"local.example"}, Path: "auto"},
			{Domains: []string{"other.example"}, Path: "auto"},
		},
	}
	layers := Layers{
		ZapretOff: []Override{{Domain: "youtube.com", Path: PathProxy, Source: SourceZapretOff}},
		Audit:     []Override{{Domain: "other.example", Path: PathProxy, Source: SourceAudit}},
	}
	routes := sel.Compile(layers, false, false)
	byTarget := map[string]string{}
	for _, r := range routes {
		byTarget[r.Target] = r.Path
	}
	if byTarget["local.example"] != "direct" || byTarget["other.example"] != "proxy" {
		t.Fatalf("unrelated override leaked: %v", byTarget)
	}
	// Reverse order with two audit overrides: the last matching override wins.
	layers.Audit = []Override{
		{Domain: "other.example", Path: PathProxy, Source: SourceAudit},
		{Domain: "other.example", Path: PathDirect, Source: SourceAudit},
	}
	routes = sel.Compile(layers, false, false)
	byTarget = map[string]string{}
	for _, r := range routes {
		byTarget[r.Target] = r.Path
	}
	if byTarget["local.example"] != "direct" || byTarget["other.example"] != "direct" {
		t.Fatalf("last matching audit override not applied: %v", byTarget)
	}
	// Escalation has precedence over audit for its own target.
	layers.Escalation = []Override{{Domain: "other.example", Path: PathProxy, Source: SourceEscalation}}
	routes = sel.Compile(layers, false, false)
	for _, r := range routes {
		if r.Target == "other.example" && r.Path != "proxy" {
			t.Fatalf("escalation precedence lost: %+v", routes)
		}
		if r.Target == "local.example" && r.Path != "direct" {
			t.Fatalf("disjoint escalation leaked: %+v", routes)
		}
	}
}

func TestPOL31FixedParentAutoChildOrderAndLegacyOrder(t *testing.T) {
	parent := ProfileRule{Domains: []string{"example.org"}, Path: "vpn"}
	child := ProfileRule{Domains: []string{"public.example.org"}, Path: "auto"}
	for _, reverse := range []bool{false, true} {
		rules := []ProfileRule{parent, child}
		if reverse {
			rules = []ProfileRule{child, parent}
		}
		sel := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}, Rules: rules}
		routes := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
		if len(routes) != 2 || routes[0].Target != "example.org" || routes[0].Path != "proxy" || routes[1].Target != "public.example.org" || routes[1].Path != "direct" {
			t.Fatalf("reverse=%v fixed parent lost priority: %+v", reverse, routes)
		}
		if direct, proxy := sel.ProbePermissions("public.example.org", false, false); direct || !proxy {
			t.Fatalf("reverse=%v probe disagrees with fixed parent: %t/%t", reverse, direct, proxy)
		}
	}
	// Without a policy, legacy declaration order is preserved.
	legacy := Selection{Rules: []ProfileRule{parent, child}}
	routes := legacy.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
	if len(routes) != 2 || routes[0].Target != "example.org" || routes[1].Target != "public.example.org" {
		t.Fatalf("legacy static order changed: %+v", routes)
	}
}

func TestPOL33ProbePermissionsRespectAutomationGates(t *testing.T) {
	vpnFirst := Selection{Policy: &ProfilePolicy{Strategies: []string{"vpn", "direct"}}, Rules: []ProfileRule{{Domains: []string{"x.example"}, Path: "auto"}}}
	if d, p := vpnFirst.ProbePermissionsWithOptions("x.example", false, false, ProbePermissionOptions{PolicyActive: true, FallbackDisabled: true}); d || !p {
		t.Fatalf("vpn-first fallback=false = %t/%t", d, p)
	}
	directFirst := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct", "vpn"}}, Rules: []ProfileRule{{Domains: []string{"x.example"}, Path: "auto"}}}
	if d, p := directFirst.ProbePermissionsWithOptions("x.example", false, false, ProbePermissionOptions{PolicyActive: true, FallbackDisabled: true}); !d || p {
		t.Fatalf("direct-first fallback=false = %t/%t", d, p)
	}
	// Manual/fixed (select_path off): policy preference inactive, explicit restriction remains.
	manual := Selection{Policy: &ProfilePolicy{Strategies: []string{"vpn"}}, Rules: []ProfileRule{
		{Domains: []string{"auto.example"}, Path: "auto"},
		{Domains: []string{"blocked.example"}, Path: "block"},
	}}
	if d, p := manual.ProbePermissionsWithOptions("auto.example", false, false, ProbePermissionOptions{PolicyActive: false}); !d || !p {
		t.Fatalf("manual policy changed probe permissions: %t/%t", d, p)
	}
	if d, p := manual.ProbePermissionsWithOptions("blocked.example", false, false, ProbePermissionOptions{PolicyActive: false}); d || p {
		t.Fatalf("manual explicit block ignored: %t/%t", d, p)
	}
}

func TestPOL36RecordSuccessRespectsAuthorization(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	p := ProfilePolicy{Strategies: []string{"direct", "vpn"}, FailureThreshold: 1, CooldownSeconds: 30, Return: boolPtr(true), RecoverySuccesses: 1}
	st := &PolicyDestinationState{}
	st.RecordFailure("direct", start, p)
	// Late success during cooldown must not clear Down.
	st.RecordSuccessWithOptions("direct", start.Add(time.Second), p, PolicyOptions{})
	if !st.Candidates["direct"].Down {
		t.Fatal("cooldown success restored failed candidate")
	}
	// After cooldown but with restore_direct=false still rejected.
	st.RecordSuccessWithOptions("direct", start.Add(31*time.Second), p, PolicyOptions{DirectRecoveryBlocked: true})
	if !st.Candidates["direct"].Down {
		t.Fatal("restore_direct=false restored failed direct candidate")
	}
	// Authorized success after cooldown restores when switch permits.
	st.RecordSuccessWithOptions("direct", start.Add(32*time.Second), p, PolicyOptions{})
	if st.Candidates["direct"].Down {
		t.Fatal("authorized success did not restore candidate")
	}
}

func TestPOL37ExhaustionLastRespectsHardGates(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	now := start.Add(20 * time.Second)
	p := ProfilePolicy{Strategies: []string{"vpn"}, FailureThreshold: 1, CooldownSeconds: 5, Return: boolPtr(true), Exhaustion: "last"}
	st := &PolicyDestinationState{}
	st.RecordFailure("proxy", start, p)
	// Trial already outstanding: exhaustion=last must block ordinary plans.
	c := st.Candidates["proxy"]
	c.TrialUntil = now.Add(5 * time.Second)
	st.Candidates["proxy"] = c
	dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, now)
	if dec.Primary != "" || len(dec.Allowed) != 0 || dec.Reason != "policy_exhausted" {
		t.Fatalf("exhaustion=last bypassed outstanding trial: %+v", dec)
	}
	// Direct candidate with restore_direct=false cannot bypass the gate.
	dp := ProfilePolicy{Strategies: []string{"direct"}, FailureThreshold: 1, CooldownSeconds: 5, Return: boolPtr(true), Exhaustion: "last"}
	dst := &PolicyDestinationState{}
	dst.RecordFailure("direct", start, dp)
	dec = EvaluatePolicy(dp, caps, PolicyOptions{AllowFallback: true, UseState: true, DirectRecoveryBlocked: true}, dst, now)
	if dec.Primary == "direct" || len(dec.Allowed) != 0 {
		t.Fatalf("exhaustion=last bypassed restore_direct=false: %+v", dec)
	}
}

func TestPOL37ExhaustionLastDoesNotRetryEarlierCandidate(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}
	p := ProfilePolicy{Strategies: []string{"direct", "vpn"}, FailureThreshold: 1, CooldownSeconds: 30, Return: boolPtr(true), Exhaustion: "last"}
	st := &PolicyDestinationState{}
	st.RecordFailure("direct", start, p)
	st.RecordFailure("proxy", start, p)
	c := st.Candidates["proxy"]
	c.TrialUntil = start.Add(31 * time.Second)
	st.Candidates["proxy"] = c
	dec := EvaluatePolicy(p, caps, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(time.Second))
	if dec.Primary != "" || len(dec.Allowed) != 0 || dec.Reason != "policy_exhausted" || dec.Trial {
		t.Fatalf("exhaustion=last selected earlier candidate during last trial: %+v", dec)
	}
}
