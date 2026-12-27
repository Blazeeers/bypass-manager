package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL64StrictProfileSelectorsPrecedeRawRoutes(t *testing.T) {
	for _, withPolicy := range []bool{false, true} {
		name := "no-policy"
		if withPolicy {
			name = "default-policy"
		}
		t.Run(name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["xray_routes"] = map[string]any{"play.example": "direct"}
				profile := map[string]any{"rules": []any{
					map[string]any{"game_port": 24900, "path": "vpn"},
					map[string]any{"process": "game.exe", "path": "vpn"},
				}}
				if withPolicy {
					profile["policy"] = map[string]any{"strategies": []any{"direct"}}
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
			gameIdx, procIdx, rawIdx := -1, -1, -1
			for i, r := range in.ProfileRoutes {
				switch {
				case r.GamePort == 24900:
					gameIdx = i
				case r.Process == "game.exe":
					procIdx = i
				case r.Target == "play.example" && r.Raw:
					rawIdx = i
				}
			}
			if gameIdx < 0 || procIdx < 0 {
				t.Fatalf("fixed game/process rules missing: %+v", in.ProfileRoutes)
			}
			if rawIdx >= 0 && (gameIdx > rawIdx || procIdx > rawIdx) {
				t.Fatalf("raw domain outranked fixed game/process: game=%d proc=%d raw=%d routes=%+v", gameIdx, procIdx, rawIdx, in.ProfileRoutes)
			}
			if in.UserRoutes["play.example"] != "direct" {
				t.Fatalf("raw user route lost from Input.UserRoutes: %v", in.UserRoutes)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
			gameRule, procRule, domainRule := -1, -1, -1
			for i, r := range rules {
				raw, _ := json.Marshal(r)
				switch {
				case strings.Contains(string(raw), "game-24900"):
					gameRule = i
				case strings.Contains(string(raw), "game.exe"):
					procRule = i
				case strings.Contains(string(raw), "play.example"):
					if domainRule < 0 {
						domainRule = i
					}
				}
			}
			if gameRule < 0 || procRule < 0 || domainRule < 0 || gameRule > domainRule || procRule > domainRule {
				t.Fatalf("xray rule order: game=%d proc=%d domain=%d rules=%+v", gameRule, procRule, domainRule, rules)
			}
		})
	}
}

func TestPOL65ForcedVPNChildUnderBroaderAutoSelector(t *testing.T) {
	for _, dynamic := range []bool{false, true} {
		name := "static"
		if dynamic {
			name = "dynamic"
		}
		t.Run(name, func(t *testing.T) {
			reach := map[string]any{"mode": "off"}
			if dynamic {
				reach = map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}
			}
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = reach
				st.Data["youtube_via_vpn"] = true
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"direct"}},
					"rules":  []any{map[string]any{"domains": []any{"googleapis.com"}, "path": "auto"}},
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
			childIdx, parentIdx := -1, -1
			for i, r := range in.ProfileRoutes {
				if r.Target == "youtube.googleapis.com" && r.Path != "proxy" {
					t.Fatalf("forced child resolved non-proxy: %+v", r)
				}
				if r.Target == "youtube.googleapis.com" {
					childIdx = i
				}
				if r.Target == "googleapis.com" {
					parentIdx = i
				}
			}
			if childIdx < 0 || parentIdx < 0 || childIdx > parentIdx {
				t.Fatalf("forced child order: child=%d parent=%d routes=%+v", childIdx, parentIdx, in.ProfileRoutes)
			}
			if !dynamic {
				return
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			if p, allowed, reason := a.PlanFlow(1, "youtube.googleapis.com:443", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_forced" {
				t.Fatalf("forced child plan leaked direct: %s %v %s", p, allowed, reason)
			}
			if p, allowed, reason := a.PlanFlow(2, "api.googleapis.com:443", false); p != "direct" || len(allowed) == 0 || allowed[0] != "direct" {
				t.Fatalf("unrelated sibling affected: %s %v %s", p, allowed, reason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "youtube.googleapis.com", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "proxy" {
				t.Fatalf("explain forced child mismatch: %v", out)
			}
			out, perr = s.dispatch("reachability.explain", map[string]any{"host": "api.googleapis.com", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "direct" {
				t.Fatalf("explain sibling mismatch: %v", out)
			}
		})
	}
}

func TestPOL66MappedPrefixSpecificityNormalizedEverywhere(t *testing.T) {
	for _, order := range []string{"mapped-first", "native-first"} {
		t.Run(order, func(t *testing.T) {
			mapped := map[string]any{
				"domains": []any{"a.example", "::ffff:192.0.0.0/112"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"direct"}},
			}
			native := map[string]any{
				"domains": []any{"b.example", "192.0.2.0/24"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"vpn"}},
			}
			rules := []any{mapped, native}
			if order == "native-first" {
				rules = []any{native, mapped}
			}
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": rules}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			st, _ := s.store.Load()
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			nativeIdx, mappedIdx := -1, -1
			for i, r := range in.ProfileRoutes {
				switch r.Target {
				case "192.0.2.0/24":
					nativeIdx = i
				case "::ffff:192.0.0.0/112":
					mappedIdx = i
				}
			}
			if nativeIdx < 0 || mappedIdx < 0 || nativeIdx > mappedIdx {
				t.Fatalf("prefix specificity order wrong: native=%d mapped=%d routes=%+v", nativeIdx, mappedIdx, in.ProfileRoutes)
			}
			settings := routing.SettingsFrom(st.Data)
			for _, target := range []string{"192.0.2.10", "::ffff:192.0.2.10"} {
				if d, p := settings.Selection.ProbePermissions(target, false, false); d || !p {
					t.Fatalf("probe permissions %s = %v/%v, want proxy only", target, d, p)
				}
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			for _, target := range []string{"192.0.2.10:443", "[::ffff:192.0.2.10]:443"} {
				if p, _, reason := a.PlanFlow(1, target, false); p != "proxy" || reason != "policy_primary" {
					t.Fatalf("PlanFlow %s = %s %s, want proxy policy_primary", target, p, reason)
				}
			}
			for _, host := range []string{"192.0.2.10", "::ffff:192.0.2.10"} {
				out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
				if perr != nil {
					t.Fatal(perr)
				}
				if out["route"] != "proxy" || out["reason"] != "policy_primary" {
					t.Fatalf("explain %s = %v", host, out)
				}
			}
		})
	}
}

func TestPOL67AdaptiveProbePinsAndAuthorizesResolvedAddress(t *testing.T) {
	oldLookup := adaptiveProbeLookupIP
	t.Cleanup(func() { adaptiveProbeLookupIP = oldLookup })

	for _, tc := range []struct {
		name   string
		addr   netip.Addr
		rule   string
		allow  bool
		pinned netip.Addr
	}{
		{"protected_ipv4", netip.MustParseAddr("192.0.2.10"), "192.0.2.0/24", false, netip.Addr{}},
		{"protected_mapped_ipv4", netip.MustParseAddr("::ffff:192.0.2.10"), "192.0.2.0/24", false, netip.Addr{}},
		{"protected_ipv6", netip.MustParseAddr("2001:db8::10"), "2001:db8::/32", false, netip.Addr{}},
		{"allowed_public_pinned", netip.MustParseAddr("93.184.216.34"), "192.0.2.0/24", true, netip.MustParseAddr("93.184.216.34")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adaptiveProbeLookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
				if host != "probe.example" {
					return nil, &net.DNSError{Err: "unexpected host", Name: host, IsNotFound: true}
				}
				return []netip.Addr{tc.addr}, nil
			}
			_, a, _ := policySession(t, policyOpts{
				reach: map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
				profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
					autoRule("probe.example"),
					map[string]any{"domains": []any{tc.rule}, "path": "block"}),
			})
			var checkCalls, pinnedCalls atomic.Int64
			var gotPinned netip.Addr
			a.Check = func(ctx context.Context, h, p string) (bool, bool) {
				checkCalls.Add(1)
				return true, true
			}
			a.CheckPinned = func(ctx context.Context, h string, addr netip.Addr, p string) (bool, bool) {
				pinnedCalls.Add(1)
				gotPinned = addr
				return true, true
			}
			key, kerr := a.key("probe.example:443", false)
			if kerr != nil {
				t.Fatal(kerr)
			}
			res := a.Probe(context.Background(), key, domainreach.PathDirect)
			if !tc.allow {
				if res.OK || res.RTTMS != 0 || checkCalls.Load() != 0 || pinnedCalls.Load() != 0 || a.probes.Load() != 0 {
					t.Fatalf("denied probe produced dial/evidence: res=%+v check=%d pinned=%d probes=%d", res, checkCalls.Load(), pinnedCalls.Load(), a.probes.Load())
				}
				if qk, ok := a.qualityKey("probe.example:443", "direct", false); ok {
					if _, seen := a.qualityTracker().LastSeen(qk, a.now()); seen {
						t.Fatal("denied probe recorded quality evidence")
					}
				}
				if state := a.policyMemo.candidateSnapshot(key.String()); len(state) != 0 {
					t.Fatalf("denied probe recorded policy failure evidence: %v", state)
				}
				return
			}
			if !res.OK || checkCalls.Load() != 0 || pinnedCalls.Load() != 1 || gotPinned != tc.pinned || a.probes.Load() != 1 {
				t.Fatalf("allowed probe did not pin approved address: res=%+v check=%d pinned=%d addr=%v probes=%d", res, checkCalls.Load(), pinnedCalls.Load(), gotPinned, a.probes.Load())
			}
		})
	}
}

func TestPOL68CachedUDPBaselineReauthorized(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "node:B", "node:C"}},
			policyAutoRuleWithIP()),
	})
	s := a.owner
	targetAddr := startP1Responder(t, udpresponder.Policy{})
	d := &p1UDPDial{udpTarget: targetAddr, udpByTag: map[string]string{
		"proxy": targetAddr, "alt-b": targetAddr, "alt-c": targetAddr,
	}}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data[settingQualityUDPTarget] = targetAddr
		st.Data[settingQualityProfile] = p1Profile(0)
	}); err != nil {
		t.Fatal(err)
	}
	a.ConfigureExitsWithUDP([]AlternateExit{
		{ID: "B", Tag: "alt-b", Protocols: []string{"tcp", "udp"}},
		{ID: "C", Tag: "alt-c", Protocols: []string{"tcp", "udp"}},
	}, d.dial, d.dial)
	k, ok := a.qualityKey("game.example:3478", "proxy", true)
	if !ok {
		t.Fatal("udp key")
	}
	a.alt.mu.Lock()
	if a.alt.choices == nil {
		a.alt.choices = map[quality.Key]alternateChoice{}
	}
	a.alt.choices[k] = alternateChoice{
		exit:  AlternateExit{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}},
		until: clk.now().Add(10 * time.Minute),
	}
	for i := range a.alt.candidates {
		if a.alt.candidates[i].ID == "B" {
			a.alt.candidates[i].expires = clk.now().Add(-time.Minute)
		}
	}
	a.alt.mu.Unlock()
	a.compareUDPExits(context.Background(), k, false)
	if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-b" }); n != 0 {
		t.Fatalf("expired cached UDP baseline dialed %d times", n)
	}
	if n := d.count(func(c p1DialCall) bool { return c.tag == "proxy" }); n == 0 {
		t.Fatal("authorized fallback baseline was not probed")
	}
	if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-c" }); n == 0 {
		t.Fatal("authorized alternate was not probed")
	}
}

func policyAutoRuleWithIP() map[string]any {
	return autoRule("probe.example", "127.0.0.1")
}

func TestPOL69RoutingStateMatchesEngineResolution(t *testing.T) {
	t.Run("forced_legacy_vpn", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "off"}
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
		enginePath := firstRoutePath(in.ProfileRoutes, "youtube.com")
		if enginePath != "proxy" {
			t.Fatalf("engine forced path=%q routes=%+v", enginePath, in.ProfileRoutes)
		}
		out, perr := s.dispatch("routing.state", map[string]any{})
		if perr != nil {
			t.Fatal(perr)
		}
		routes, _ := out["profile_routes"].(map[string]any)
		if routes["youtube.com"] != "proxy" {
			t.Fatalf("routing.state forced path=%v want proxy", routes["youtube.com"])
		}
	})
	t.Run("raw_override_auto_policy", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "off"}
			st.Data["xray_routes"] = map[string]any{"auto.example": "direct"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
				"policy": map[string]any{"strategies": []any{"vpn"}},
				"rules":  []any{autoRule("auto.example")},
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
		if enginePath := firstRoutePath(in.ProfileRoutes, "auto.example"); enginePath != "direct" {
			t.Fatalf("engine raw override path=%q routes=%+v", enginePath, in.ProfileRoutes)
		}
		out, perr := s.dispatch("routing.state", map[string]any{})
		if perr != nil {
			t.Fatal(perr)
		}
		routes, _ := out["profile_routes"].(map[string]any)
		if routes["auto.example"] != "direct" {
			t.Fatalf("routing.state raw override=%v want direct", routes["auto.example"])
		}
	})
	t.Run("dynamic_forced_child", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["youtube_via_vpn"] = true
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
				"policy": map[string]any{"strategies": []any{"direct"}},
				"rules":  []any{autoRule("googleapis.com")},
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
		if enginePath := firstRoutePath(in.ProfileRoutes, "youtube.googleapis.com"); enginePath != "proxy" {
			t.Fatalf("engine dynamic forced child=%q routes=%+v", enginePath, in.ProfileRoutes)
		}
		out, perr := s.dispatch("routing.state", map[string]any{})
		if perr != nil {
			t.Fatal(perr)
		}
		routes, _ := out["profile_routes"].(map[string]any)
		if routes["youtube.googleapis.com"] != "proxy" {
			t.Fatalf("routing.state dynamic forced child=%v want proxy", routes["youtube.googleapis.com"])
		}
	})
}

func firstRoutePath(routes []config.ProfileRoute, target string) string {
	for _, r := range routes {
		if r.Process != "" || r.GamePort != 0 || r.Target == "" {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(r.Target, target); matched {
			return r.Path
		}
	}
	return ""
}

func TestPOL70UnmatchedPolicyRequiresCaptureMode(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			autoRule("known.example")),
	})
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["decision_source"] == "profile_policy" || out["reason"] == "policy_primary" || out["route"] != "" || out["reason"] != "unknown" {
		t.Fatalf("profiles mode unmatched got profile_policy decision: %v", out)
	}
	if out["effective_policy"] != nil {
		t.Fatalf("profiles mode unmatched reported effective_policy as applicable: %v", out)
	}
	if _, _, reason := a.PlanFlow(1, "unknown.example:443", false); reason == "policy_primary" {
		t.Fatalf("PlanFlow reported policy_primary for uncaptured unknown: %s", reason)
	}

	_, b, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
			autoRule("known.example")),
	})
	out, perr = b.owner.dispatch("reachability.explain", map[string]any{"host": "unknown.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["decision_source"] != "profile_policy" || out["route"] != "direct" || out["reason"] != "policy_primary" {
		t.Fatalf("all_captured unmatched policy broken: %v", out)
	}
}

func TestPOL71UnknownDestinationProbeGateMatchesPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"block", "block"},
		{"proxy", "proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
				"default_path": tc.path,
				"overrides":    map[string]any{"unknown_destinations": "default_path"},
			})
			if err != nil {
				t.Fatal(err)
			}
			var hits atomic.Int64
			ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Length", "8192")
				_, _ = w.Write(make([]byte, 8192))
			})
			s, a, _ := policySession(t, policyOpts{
				auto:  auto,
				reach: map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
				profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
					autoRule("auto.example")),
			})
			p, _, reason := a.PlanFlow(1, "api.deepseek.com:443", false)
			if tc.path == "block" {
				if p != "" || reason != "blocked" {
					t.Fatalf("block PlanFlow = %q %q", p, reason)
				}
			} else if p != "proxy" || reason != reasonDefaultPath {
				t.Fatalf("proxy PlanFlow = %q %q", p, reason)
			}
			st, _ := s.store.Load()
			settings := routing.SettingsFrom(st.Data)
			hp := s.newHealthProbePolicy(st, settings, false)
			if hp.routeAllowed("api.deepseek.com", false) || hp.routeAllowed("api.deepseek.com", true) != (tc.path == "proxy") {
				t.Fatalf("unmatched probe permissions disagree with PlanFlow: direct=%v proxy=%v",
					hp.routeAllowed("api.deepseek.com", false), hp.routeAllowed("api.deepseek.com", true))
			}
			d, px := hp.permissions("deepseek")
			if d || px != (tc.path == "proxy") {
				t.Fatalf("deepseek permissions direct=%v proxy=%v", d, px)
			}

			s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: cfg})
			if _, serr := s.store.Save(func(state *storage.State) {
				state.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
			}); serr != nil {
				t.Fatal(serr)
			}
			if _, perr := qStart(s, "op-pol71-"+tc.name, map[string]any{"bytes": json.Number("8192")}); perr == nil || qReasonCode(perr) != "path_forbidden" {
				t.Fatalf("quality.test uncovered target accepted: %v", perr)
			}
			if hits.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
				t.Fatalf("quality.test contacted uncovered target: hits=%d used=%d", hits.Load(), s.qualityTestManager().budget.Used())
			}

			dpi := &fakeSweepDPI{strategies: []string{"fast"}}
			s.SetDPIController(dpi)
			rec := &sweepRecorder{}
			s.SetStreamProbe(rec)
			zeroSweepWait(t)
			if _, perr := s.runZapretSweep(context.Background(), []string{"fast"}, nil); perr == nil {
				t.Fatal("zapret sweep accepted unmatched direct target")
			}
			if rec.baseline != 0 || rec.youtube != 0 || rec.discord != 0 || len(dpi.trials) != 0 {
				t.Fatalf("sweep probed unmatched direct targets: rec=%+v trials=%v", rec, dpi.trials)
			}
		})
	}
}

func TestPOL72FixedDirectZapretPrecedesRawProxy(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"direct", "direct"},
		{"zapret", "zapret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if tc.path == "zapret" {
				s.SetDPIController(&fakeDPI{observed: "running"})
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["xray_routes"] = map[string]any{"fixed.example": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"rules": []any{map[string]any{"domains": []any{"fixed.example"}, "path": tc.path}},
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
			if got := firstRoutePath(in.ProfileRoutes, "fixed.example"); got != "direct" {
				t.Fatalf("engine first route=%q want direct routes=%+v", got, in.ProfileRoutes)
			}
			settings := routing.SettingsFrom(st.Data)
			hp := s.newHealthProbePolicy(st, settings, tc.path == "zapret")
			if !hp.routeAllowed("fixed.example", false) {
				t.Fatalf("health direct denied for fixed %s rule", tc.path)
			}
		})
	}
}

func TestPOL73HealthLegacyPreferenceRespectsFixedZapret(t *testing.T) {
	s, _, _ := routingTestServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["youtube_via_vpn"] = true
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{map[string]any{"service": "youtube", "path": "zapret"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	env := s.healthEnv()
	if env.YouTubeViaProxy || !env.ProbeDirectAllowed["youtube"] {
		t.Fatalf("fixed zapret health still forced VPN: %+v", env)
	}
	// Simulate a VPN-stream decision so the recovery pass would try proxy
	// first; the fixed zapret rule must still allow direct recovery.
	s.setRoutingAdvisor(krouting.Decision{Groups: map[string]string{"youtube": "vpn"}})
	if env := s.healthEnv(); !env.YouTubeViaProxy {
		t.Fatalf("advisor VPN decision not reflected in health env: %+v", env)
	}
	rec := &policyHealthRecorder{}
	s.SetHealthProber(rec)
	s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	foundDirectRetry := false
	for i, items := range rec.items {
		if slicesContains(items, "youtube") && !rec.envs[i].YouTubeViaProxy {
			foundDirectRetry = true
		}
	}
	if !foundDirectRetry {
		t.Fatalf("recovery pass did not allow direct probing: envs=%+v items=%v", rec.envs, rec.items)
	}
}

func TestPOL74ForcedVPNAutoRejectsRawDirectConflict(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["youtube_via_vpn"] = true
		st.Data["xray_routes"] = map[string]any{"www.youtube.com": "direct"}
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
	for _, r := range in.ProfileRoutes {
		if r.Process != "" || r.GamePort != 0 || r.Target == "" {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(r.Target, "www.youtube.com"); matched {
			if r.Path != "proxy" {
				t.Fatalf("first matching route for www.youtube.com = %+v, want proxy", r)
			}
			break
		}
	}
	settings := routing.SettingsFrom(st.Data)
	hp := s.newHealthProbePolicy(st, settings, false)
	if hp.routeAllowed("www.youtube.com", false) || !hp.routeAllowed("www.youtube.com", true) {
		t.Fatalf("health permissions mismatch: direct=%v proxy=%v", hp.routeAllowed("www.youtube.com", false), hp.routeAllowed("www.youtube.com", true))
	}
}
