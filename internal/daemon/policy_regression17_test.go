package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL120RefinedSelectPathOffDefaultBlockRejectsPendingRegression17(t *testing.T) {
	for _, retire := range []bool{false, true} {
		name := "default-path-block"
		if retire {
			name = "retired-session"
		}
		t.Run(name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			_, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}},
					autoRule("select-off-revoke.example")),
			})
			started := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			var directDials atomic.Int64
			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch addr {
				case "proxy-upstream":
					once.Do(func() { close(started) })
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return nil, errors.New("proxy handshake failed")
				case "direct-upstream":
					directDials.Add(1)
					return nil, errors.New("revoked direct must not dial")
				default:
					return nil, errors.New("unexpected upstream")
				}
			}
			_, addr := newPolicyRelay(t, a, dial)
			done := make(chan error, 1)
			go func() {
				_, err := dialPolicySOCKSServer(t, addr, "select-off-revoke.example:443")
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("proxy handshake did not start")
			}
			if retire {
				a.Retire()
				if a.UpstreamAuthorizedAttempt(2, "select-off-revoke.example:443", "direct", false) ||
					a.UpstreamAuthorizedAttempt(2, "select-off-revoke.example:443", "direct", true) {
					t.Fatal("retired session authorized pending attempt")
				}
			} else {
				st, _ := a.owner.store.Load()
				if _, perr := patchSettings(t, a.owner, "pol120-refined-off", st.Revision, map[string]any{
					"automation": map[string]any{"overrides": map[string]any{
						"ask_before_switch": false, "select_path": false, "fallback": false,
					}, "default_path": "block"},
				}); perr != nil {
					t.Fatal(perr)
				}
				if a.UpstreamAuthorizedAttempt(2, "select-off-revoke.example:443", "direct", false) ||
					a.UpstreamAuthorizedAttempt(2, "select-off-revoke.example:443", "proxy", false) ||
					a.UpstreamAuthorizedAttempt(2, "select-off-revoke.example:443", "direct", true) {
					t.Fatal("select_path=false default_path=block authorized pending attempt")
				}
			}
			close(release)
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("expected connection failure")
				}
			case <-time.After(4 * time.Second):
				t.Fatal("relay did not finish")
			}
			if directDials.Load() != 0 {
				t.Fatalf("revoked direct dialed %d times", directDials.Load())
			}
			if !retire {
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					a.policyMemo.mu.Lock()
					flows, owners := len(a.policyMemo.flows), len(a.policyMemo.owners)
					a.policyMemo.mu.Unlock()
					if flows == 0 && owners == 0 {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Fatal("policy reservations remained after rejected attempt")
			}
		})
	}
}

func TestPOL123LegacyRawPromotionKeepsFixedSiblingRegression17(t *testing.T) {
	for _, fixedPath := range []string{"vpn", "block"} {
		t.Run(fixedPath, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["xray_routes"] = map[string]any{"example.org": "direct"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"domains": []any{"media.example.org"}, "path": "auto"},
					map[string]any{"domains": []any{"bank.example.org"}, "path": fixedPath},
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
			wantBank := "proxy"
			if fixedPath == "block" {
				wantBank = "block"
			}
			if got := firstRoutePath(in.ProfileRoutes, "bank.example.org"); got != wantBank {
				t.Fatalf("bank engine route=%q want %s routes=%+v", got, wantBank, in.ProfileRoutes)
			}
			if got := firstRoutePath(in.ProfileRoutes, "example.org"); got != "direct" {
				t.Fatalf("raw parent route=%q want direct routes=%+v", got, in.ProfileRoutes)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "bank.example.org", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			wantExplain := wantBank
			if fixedPath == "vpn" {
				wantExplain = "proxy"
			}
			if fixedPath == "block" {
				wantExplain = ""
			}
			if out["route"] != wantExplain {
				t.Fatalf("bank explain route=%v want %s out=%v", out["route"], wantExplain, out)
			}
			if fixedPath == "block" && out["reason"] != "blocked" {
				t.Fatalf("bank block reason=%v want blocked out=%v", out["reason"], out)
			}
		})
	}
}

func TestPOL124AuditRefreshAuthorizationEachProbeRegression17(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		name := "apply"
		if dryRun {
			name = "dry-run"
		}
		t.Run(name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
					"rules": []any{
						map[string]any{"domains": []any{"first.example"}, "path": "auto"},
						map[string]any{"domains": []any{"second.example"}, "path": "auto"},
					},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			entered := make(chan string, 1)
			release := make(chan struct{})
			var once sync.Once
			var directMu sync.Mutex
			directDomains := map[string]int{}
			s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
				if !viaProxy {
					directMu.Lock()
					directDomains[domain]++
					directMu.Unlock()
					once.Do(func() {
						entered <- domain
						<-release
					})
				}
				return true, ""
			}))
			done := make(chan struct{}, 1)
			go func() {
				_, _ = s.runRoutesAudit(context.Background(), "profile-routing-audit-pol124-"+name, dryRun, false)
				done <- struct{}{}
			}()
			var first string
			select {
			case first = <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("first direct audit probe did not start")
			}
			st, _ := s.store.Load()
			if _, perr := patchSettings(t, s, "pol124-patch-"+name, st.Revision, map[string]any{
				"routing_profiles": map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules": []any{
						map[string]any{"domains": []any{"first.example"}, "path": "auto"},
						map[string]any{"domains": []any{"second.example"}, "path": "auto"},
					},
				}},
			}); perr != nil {
				t.Fatal(perr)
			}
			close(release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("audit did not finish")
			}
			directMu.Lock()
			defer directMu.Unlock()
			if directDomains[first] == 0 {
				t.Fatalf("first domain was not direct-probed: %v", directDomains)
			}
			if len(directDomains) != 1 {
				t.Fatalf("stale audit direct-probed more domains after patch: %v", directDomains)
			}
		})
	}
}

func TestPOL126StaticExplainRawOverrideNotProfilePolicyRegression17(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["xray_routes"] = map[string]any{"sub.example.com": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{map[string]any{"domains": []any{"example.com"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"host": "sub.example.com", "port": json.Number("443"), "transport": "tcp"}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	live, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	a.Retire()
	static, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	if live["route"] != static["route"] || live["reason"] != static["reason"] {
		t.Fatalf("live/static mismatch: live=%v static=%v", live, static)
	}
	if static["effective_policy"] != nil {
		t.Fatalf("static raw override attributed to policy: %v", static)
	}
	if view, _ := live["effective_policy"].(map[string]any); view != nil {
		if allowed, _ := view["allowed"].([]string); len(allowed) > 0 && allowed[0] == "direct" {
			t.Fatalf("live raw override reported direct inside declared policy: %v", view)
		}
	}
}

func TestPOL79UnknownDefaultPathExplainSharedFallbackRegression17(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
		"default_path": "direct",
		"overrides":    map[string]any{"unknown_destinations": "default_path", "ask_before_switch": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:  auto,
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}},
			autoRule("known.example")),
	})
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "direct" || out["reason"] != reasonDefaultPath {
		t.Fatalf("unknown default_path explain=%v", out)
	}
	allowed, _ := out["allowed"].([]string)
	if len(allowed) == 0 || allowed[0] != "direct" {
		t.Fatalf("missing allowed in explain: %v", out)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if view == nil || view["primary"] != "direct" || view["reason"] != reasonDefaultPath {
		t.Fatalf("incomplete effective_policy: %v", out)
	}
	if viewAllowed, _ := view["allowed"].([]string); len(viewAllowed) == 0 || viewAllowed[0] != "direct" {
		t.Fatalf("effective_policy allowed missing: %v", out)
	}
	a.policy.DirectAllowed = false
	out, perr = s.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "direct_forbidden" {
		t.Fatalf("direct_forbidden mismatch: %v", out)
	}
	if allowed, _ := out["allowed"].([]string); len(allowed) != 0 {
		t.Fatalf("direct_forbidden allowed=%v", allowed)
	}
	if view, _ := out["effective_policy"].(map[string]any); view == nil || view["reason"] != "direct_forbidden" || view["primary"] != "" {
		t.Fatalf("direct_forbidden effective_policy=%v", out)
	}
}

func TestPOL128FullTunnelUnknownPolicyExhaustionRegression17(t *testing.T) {
	type stateCfg struct {
		name       string
		reach      map[string]any
		auto       map[string]any
		policy     map[string]any
		rules      []any
		active     bool
		tunFull    bool
		wantBlock  bool
		wantPolicy bool
	}
	fullReach := map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
	baseAuto := degradeSwitchAuto(t).ToMap()
	manual := automation.Defaults()
	manual.Preset = automation.PresetManual
	manual.DefaultPath = automation.PathDirect
	manualAny := manual.ToMap()
	for _, tc := range []stateCfg{
		{name: "eligible-direct", reach: fullReach, auto: baseAuto, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct"}}, rules: []any{autoRule("known.example")},
			active: true, wantBlock: true, wantPolicy: true},
		{name: "eligible-policy-only", reach: fullReach, auto: baseAuto, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct"}}, active: true, wantBlock: true, wantPolicy: true},
		{name: "eligible-fallback-disabled", reach: fullReach, auto: baseAuto, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct", "vpn"}}, rules: []any{autoRule("known.example")},
			active: true, wantBlock: true, wantPolicy: true},
		{name: "fallback-allowed-proxy", reach: fullReach, auto: baseAuto, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct", "vpn"}}, rules: []any{autoRule("known.example")},
			active: true, wantBlock: false, wantPolicy: true},
		{name: "manual-not-eligible", reach: fullReach, auto: manualAny, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct"}}, rules: []any{autoRule("known.example")},
			active: true},
		{name: "off-not-eligible", reach: map[string]any{"mode": "off"}, auto: baseAuto, tunFull: true,
			policy: map[string]any{"strategies": []any{"direct"}}, rules: []any{autoRule("known.example")},
			active: true},
		{name: "no-policy", reach: fullReach, auto: baseAuto, tunFull: true,
			rules: []any{autoRule("known.example")}, active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = tc.auto
				st.Data["reachability"] = tc.reach
				if tc.tunFull {
					st.Data["capture_mode"] = "tun_full"
				}
				profile := map[string]any{"rules": tc.rules}
				if tc.policy != nil {
					profile["policy"] = tc.policy
				}
				st.Data["routing_profiles"] = map[string]any{"p": profile}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "eligible-fallback-disabled" {
				if _, err := s.store.Save(func(state *storage.State) {
					state.Data["automation"] = degradeAuto(t, map[string]any{"ask_before_switch": false, "fallback": false}).ToMap()
				}); err != nil {
					t.Fatal(err)
				}
				st, _ = s.store.Load()
				in, err = s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
			}
			if in.FinalBlock != tc.wantBlock {
				t.Fatalf("FinalBlock=%v want %v", in.FinalBlock, tc.wantBlock)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			hasCatchAllBlock := false
			for _, r := range rules {
				if r["outboundTag"] == "block" {
					if _, hasDomain := r["domain"]; hasDomain {
						continue
					}
					if _, hasIP := r["ip"]; hasIP {
						continue
					}
					if _, hasInbound := r["inboundTag"]; hasInbound {
						continue
					}
					if _, hasSource := r["sourceIP"]; hasSource {
						continue
					}
					hasCatchAllBlock = true
				}
			}
			if hasCatchAllBlock != tc.wantBlock {
				t.Fatalf("catch-all block=%v want %v rules=%+v", hasCatchAllBlock, tc.wantBlock, rules)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "unmatched.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if tc.wantBlock {
				if out["route"] != "" || out["reason"] != "policy_exhausted" {
					t.Fatalf("explain exhaustion=%v", out)
				}
				view, _ := out["effective_policy"].(map[string]any)
				if view == nil || skippedReason(view, "direct") != "direct_forbidden" {
					t.Fatalf("explain missing skip/policy: %v", out)
				}
				if allowed, _ := out["allowed"].([]string); len(allowed) != 0 {
					t.Fatalf("blocked allowed=%v", allowed)
				}
			} else if tc.wantPolicy {
				if out["route"] != "proxy" {
					t.Fatalf("non-exhausted unmatched explain=%v", out)
				}
			} else if out["reason"] == "policy_exhausted" {
				t.Fatalf("ineligible state applied policy exhaustion: %v", out)
			}
		})
	}
}

func TestPOL127PolicyAutomationSwitchChangesFingerprintRegression17(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeSwitchAuto(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{autoRule("auto.example")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	before := s.routingSettingsKey(st)
	if _, perr := patchSettings(t, s, "pol127-select-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "select_path": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ = s.store.Load()
	if after := s.routingSettingsKey(st); after == before {
		t.Fatal("policy-dependent select_path change did not change routingSettingsKey")
	}
	// Restore select_path and verify fallback also changes the fingerprint when
	// it gates a policy compilation choice.
	if _, perr := patchSettings(t, s, "pol127-select-on", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "select_path": true}},
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ = s.store.Load()
	if _, err := s.store.Save(func(state *storage.State) {
		state.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"node:missing", "vpn"}},
			"rules":  []any{autoRule("auto.example")},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ = s.store.Load()
	beforeFallback := s.routingSettingsKey(st)
	if _, perr := patchSettings(t, s, "pol127-fallback-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "fallback": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ = s.store.Load()
	if after := s.routingSettingsKey(st); after == beforeFallback {
		t.Fatal("policy-dependent fallback change did not change routingSettingsKey")
	}
}

func TestPOL128EligibleUnmatchedDoesNotBroadenRegression17(t *testing.T) {
	// Manual/off/no-policy full tunnel must not turn unmatched traffic into
	// policy exhaustion; explicit block remains only when eligible.
	auto := degradeSwitchAuto(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["capture_mode"] = "tun_full"
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct"}},
			"rules":  []any{autoRule("known.example")},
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
	if in.FinalBlock {
		t.Fatal("off mode blocked unmatched traffic")
	}
	if got := firstRoutePath(in.ProfileRoutes, "unmatched.example"); got != "" {
		t.Fatalf("off mode emitted unmatched route %q", got)
	}
	_ = routing.PathBlock
}
