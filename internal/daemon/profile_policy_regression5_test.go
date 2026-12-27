package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL51HealthFixedVPNAndBlockBeatRawUserRoutes(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{
			"www.youtube.com": "direct",
			"blocked.example": "proxy",
		}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{
				map[string]any{"domains": []any{"youtube.com"}, "path": "vpn"},
				map[string]any{"domains": []any{"blocked.example"}, "path": "block"},
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings := routing.SettingsFrom(st.Data)
	hp := s.newHealthProbePolicy(st, settings, false)
	if hp.routeAllowed("www.youtube.com", false) || !hp.routeAllowed("www.youtube.com", true) {
		t.Fatalf("fixed VPN reopened by raw direct: direct=%v proxy=%v",
			hp.routeAllowed("www.youtube.com", false), hp.routeAllowed("www.youtube.com", true))
	}
	if hp.routeAllowed("blocked.example", false) || hp.routeAllowed("blocked.example", true) {
		t.Fatalf("fixed block reopened by raw proxy")
	}
	env := s.healthEnv()
	if env.ProbeDirectAllowed["youtube"] || !env.ProbeProxyAllowed["youtube"] || !env.YouTubeViaProxy {
		t.Fatalf("health env fixed VPN mismatch: %+v", env)
	}
}

func TestPOL52StaticRawUserRouteAndFixedRulePrecedence(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{"raw.example": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{map[string]any{"domains": []any{"raw.example"}, "path": "auto"}},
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
	found := false
	for _, r := range in.ProfileRoutes {
		if r.Target == "raw.example" {
			if r.Path != "direct" {
				t.Fatalf("static raw xray route lost precedence: %+v", r)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("raw route not present in static profile routes: %+v", in.ProfileRoutes)
	}

	s2, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{
				map[string]any{"domains": []any{"auto.example"}, "path": "auto", "policy": map[string]any{"strategies": []any{"node:missing"}}},
				map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"},
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st2, _ := s2.store.Load()
	in2, err := s2.buildRoutingInput(st2, initialRouting(st2))
	if err != nil {
		t.Fatal(err)
	}
	fixedIdx, autoIdx := -1, -1
	for i, r := range in2.ProfileRoutes {
		switch r.Target {
		case "fixed.example":
			fixedIdx = i
			if r.Path != "proxy" {
				t.Fatalf("fixed rule path = %q", r.Path)
			}
		case "auto.example":
			autoIdx = i
			if r.Path != "block" || !r.Auto {
				t.Fatalf("exhausted automatic rule = %+v", r)
			}
		}
	}
	if fixedIdx < 0 || autoIdx < 0 || fixedIdx > autoIdx {
		t.Fatalf("fixed rule did not outrank automatic exhaustion: fixed=%d auto=%d routes=%+v", fixedIdx, autoIdx, in2.ProfileRoutes)
	}
}

func TestPOL53ForcedLegacyVPNConstrainsAutomaticRulesAndProbes(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["youtube_via_vpn"] = true
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
			"rules": []any{
				map[string]any{"service": "youtube", "path": "auto"},
				map[string]any{"domains": []any{"other.example"}, "path": "auto"},
			},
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
	ytIdx, otherIdx := -1, -1
	for i, r := range in.ProfileRoutes {
		if r.Target == "youtube.com" {
			ytIdx = i
			if r.Path != "proxy" || r.Auto {
				t.Fatalf("forced legacy VPN auto rule = %+v", r)
			}
		}
		if r.Target == "other.example" {
			otherIdx = i
			if r.Path != "adaptive" {
				t.Fatalf("unforced auto rule = %+v", r)
			}
		}
	}
	if ytIdx < 0 || otherIdx < 0 || ytIdx > otherIdx {
		t.Fatalf("forced VPN rule order: youtube=%d other=%d routes=%+v", ytIdx, otherIdx, in.ProfileRoutes)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, allowed, reason := a.PlanFlow(1, "www.youtube.com:443", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_forced" {
		t.Fatalf("forced legacy VPN bypassed in PlanFlow: %s %v %s", p, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "www.youtube.com", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" {
		t.Fatalf("forced legacy VPN bypassed in explain: %v", out)
	}
	key, kerr := a.key("www.youtube.com:443", false)
	if kerr != nil {
		t.Fatal(kerr)
	}
	if a.probePathAllowed(key, domainreach.PathDirect) {
		t.Fatal("direct adaptive probe allowed for forced legacy VPN")
	}
	if !a.probePathAllowed(key, domainreach.PathProxy) {
		t.Fatal("proxy adaptive probe denied for forced legacy VPN")
	}
	env := s.healthEnv()
	if env.ProbeDirectAllowed["youtube"] || !env.ProbeProxyAllowed["youtube"] {
		t.Fatalf("forced legacy VPN health permissions: %+v", env)
	}
}

func TestPOL54RuntimeAndExplainNormalizeIPv6MappedRules(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil,
			map[string]any{"domains": []any{"::ffff:192.0.2.10"}, "path": "vpn"},
			map[string]any{"domains": []any{"2001:DB8::1"}, "path": "block"},
		),
	})
	if p, allowed, reason := a.PlanFlow(1, "192.0.2.10:443", false); p != "proxy" || len(allowed) != 1 || reason != "policy_forced" {
		t.Fatalf("mapped literal rule not matched: %s %v %s", p, allowed, reason)
	}
	if p, allowed, reason := a.PlanFlow(2, "[2001:db8::1]:443", false); p != "" || len(allowed) != 0 || reason != "blocked" {
		t.Fatalf("IPv6 case-normalized block not matched: %s %v %s", p, allowed, reason)
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "::ffff:192.0.2.10", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" {
		t.Fatalf("explain mapped rule mismatch: %v", out)
	}
}

func TestPOL55QualityTestResolvedPolicyAndPinnedAddress(t *testing.T) {
	var hits atomic.Int64
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body := make([]byte, 8<<10)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	parsed, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	mapped := "https://[::ffff:127.0.0.1]:" + parsed.Port() + "/probe.bin"
	for _, tc := range []struct {
		name string
		rule map[string]any
	}{
		{"mapped_block_rule", map[string]any{"domains": []any{"127.0.0.1"}, "path": "block"}},
		{"mapped_vpn_rule", map[string]any{"domains": []any{"::ffff:127.0.0.1"}, "path": "vpn"}},
		{"protected_prefix", map[string]any{"domains": []any{"127.0.0.0/8"}, "path": "block"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := qServer(t, "", ts, cfg, automation.Defaults(), nil, mapped)
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{tc.rule}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			before := hits.Load()
			if _, perr := qStart(s, "op-pol55-"+tc.name, map[string]any{"bytes": json.Number("8192")}); perr == nil || qReasonCode(perr) != "path_forbidden" {
				t.Fatalf("forbidden mapped target accepted: %v", perr)
			}
			if hits.Load() != before {
				t.Fatalf("fixture contacted for forbidden target")
			}
			if used := s.qualityTestManager().budget.Used(); used != 0 {
				t.Fatalf("budget spent for forbidden target: %d", used)
			}
		})
	}

	t.Run("dns_resolved_protected_prefix", func(t *testing.T) {
		oldLookup := qualityLookupIPAddr
		var lookups atomic.Int64
		qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups.Add(1)
			if host != "probe.example" {
				return nil, &net.DNSError{Err: "unexpected host", Name: host, IsNotFound: true}
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
		target := "https://probe.example:" + parsed.Port() + "/probe.bin"
		s := qServer(t, "", ts, cfg, automation.Defaults(), func(a *QualityTestAdapter) {
			a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
		}, target)
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"127.0.0.0/8"}, "path": "block"},
			}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		before := hits.Load()
		if _, perr := qStart(s, "op-pol55-dns", map[string]any{"bytes": json.Number("8192")}); perr == nil || qReasonCode(perr) != "path_forbidden" {
			t.Fatalf("DNS-resolved protected prefix accepted: %v", perr)
		}
		if lookups.Load() != 1 || hits.Load() != before || s.qualityTestManager().budget.Used() != 0 {
			t.Fatalf("resolution/dial/budget before policy rejection: lookups=%d hits=%d", lookups.Load(), hits.Load()-before)
		}
	})

	t.Run("pinned_approved_address_not_reresolved", func(t *testing.T) {
		oldLookup := qualityLookupIPAddr
		var lookups atomic.Int64
		qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups.Add(1)
			if lookups.Load() > 1 {
				return nil, &net.DNSError{Err: "rebinding", Name: host, IsNotFound: true}
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		t.Cleanup(func() { qualityLookupIPAddr = oldLookup })
		target := "https://probe.example:" + parsed.Port() + "/probe.bin"
		s := qServer(t, "", ts, cfg, automation.Defaults(), func(a *QualityTestAdapter) {
			a.TLSConfig = &tls.Config{InsecureSkipVerify: true}
		}, target)
		if _, perr := qStart(s, "op-pol55-pinned", map[string]any{"bytes": json.Number("8192")}); perr != nil {
			t.Fatalf("allowed pinned target start: %v", perr)
		}
		final := qWait(t, s, "op-pol55-pinned")
		if final["state"] != "done" || qInt(t, final, "bytes_read") != 8192 {
			t.Fatalf("pinned target failed: %v", final)
		}
		if lookups.Load() != 1 {
			t.Fatalf("approved address re-resolved: %d lookups", lookups.Load())
		}
	})
}

func TestPOL56ComparisonAuthorizesTargetAndCandidatesBeforeBudget(t *testing.T) {
	ts, _ := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 128<<10)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	parsed, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	targetURL := "https://probe.example:" + parsed.Port() + "/probe.bin"
	oldLookup := qualityLookupIPAddr
	qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host == "probe.example" {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		return oldLookup(ctx, host)
	}
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })

	t.Run("blocked_target_no_dial_or_budget", func(t *testing.T) {
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: &tls.Config{InsecureSkipVerify: true}})
		var dials atomic.Int64
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{targetURL}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"127.0.0.0/8"}, "path": "block"},
			}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		k, _ := a.qualityKey("cdn.example:443", "proxy", false)
		a.compareExits(context.Background(), k)
		if dials.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
			t.Fatalf("blocked comparison target dialed/budgeted: dials=%d used=%d", dials.Load(), s.qualityTestManager().budget.Used())
		}
	})

	t.Run("unauthorized_alternate_not_probed", func(t *testing.T) {
		_, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			profile: policyProfile(map[string]any{"strategies": []any{"vpn"}},
				autoRule("probe.example")),
		})
		s := a.owner
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: &tls.Config{InsecureSkipVerify: true}})
		var mu sync.Mutex
		var tags []string
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			mu.Lock()
			tags = append(tags, tag)
			mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{targetURL}
		}); err != nil {
			t.Fatal(err)
		}
		k, _ := a.qualityKey("cdn.example:443", "proxy", false)
		a.compareExits(context.Background(), k)
		mu.Lock()
		defer mu.Unlock()
		if len(tags) == 0 || tags[0] != "proxy" {
			t.Fatalf("base proxy not authorized/probed: tags=%v", tags)
		}
		for _, tag := range tags {
			if tag == "alt-b" {
				t.Fatalf("policy-unauthorized alternate probed: tags=%v", tags)
			}
		}
	})

	t.Run("udp_candidate_authorized_before_dial", func(t *testing.T) {
		_, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}},
				autoRule("probe.example", "127.0.0.1")),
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
		udpKey, ok := a.qualityKey("game.example:3478", "proxy", true)
		if !ok {
			t.Fatal("udp key")
		}
		a.compareUDPExits(context.Background(), udpKey, false)
		if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-c" }); n != 0 {
			t.Fatalf("policy-unauthorized UDP alternate dialed %d times", n)
		}
		if n := d.count(func(c p1DialCall) bool { return c.tag == "proxy" }); n == 0 {
			t.Fatalf("authorized UDP base was not probed: unknown=%q", a.UDPUnknownReason(udpKey))
		}
		if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-b" }); n == 0 {
			t.Fatal("authorized UDP alternate was not probed")
		}
	})

	t.Run("direct_only_policy_blocks_proxy_comparison", func(t *testing.T) {
		_, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
				autoRule("probe.example")),
		})
		s := a.owner
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: &tls.Config{InsecureSkipVerify: true}})
		var dials atomic.Int64
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{targetURL}
		}); err != nil {
			t.Fatal(err)
		}
		k, _ := a.qualityKey("cdn.example:443", "proxy", false)
		a.compareExits(context.Background(), k)
		if dials.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
			t.Fatalf("proxy comparison under direct-only policy dialed: dials=%d used=%d", dials.Load(), s.qualityTestManager().budget.Used())
		}
	})
}

func TestPOL57PriorAuditVerdictDoesNotSuppressAlternativeProbe(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off", "active_checks": "off", "persist": false}
	}); err != nil {
		t.Fatal(err)
	}
	domains := routing.DefaultAuditDomains()
	if len(domains) == 0 {
		t.Fatal("no default audit domains")
	}
	target := domains[0]
	s.saveLayers(routing.Layers{Audit: []routing.Override{{Domain: target, Path: routing.PathProxy, Source: routing.SourceAudit}}})
	var direct atomic.Int64
	s.SetDomainProber(domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		if domain == target && !viaProxy {
			direct.Add(1)
		}
		return true, ""
	}))
	if _, perr := s.runRoutesAudit(context.Background(), "manual-audit-pol57", true, false); perr != nil {
		t.Fatal(perr)
	}
	if direct.Load() == 0 {
		t.Fatal("prior audit proxy verdict suppressed direct re-probe")
	}
}

func TestPOL58ExplainReservedPortMatchesPlanFlowEligibility(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}}, autoRule("reserved.example")),
	})
	a.Arm(map[int]bool{4443: true})
	if p, allowed, reason := a.PlanFlow(1, "reserved.example:4443", false); p != "" || len(allowed) != 0 || reason != "reserved_port" {
		t.Fatalf("PlanFlow reserved = %s %v %s", p, allowed, reason)
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "reserved.example", "port": json.Number("4443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "reserved_port" {
		t.Fatalf("explain reserved mismatch: %v", out)
	}
	okOut, perr := a.owner.dispatch("reachability.explain", map[string]any{"host": "reserved.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	if okOut["route"] != "direct" || okOut["reason"] != "policy_primary" {
		t.Fatalf("explain normal port mismatch: %v", okOut)
	}
}

func TestPOL60CatalogUDPCapabilityCarriedToAlternateExit(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"node:B"}},
			"rules":  []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
		st.Data["selection_mode"] = "auto"
		st.Data[settingQualityTestTargets] = []any{"https://example.com/probe.bin"}
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "udp": true},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	exits, _ := a.AlternateExits()
	found := false
	var configured []AlternateExit
	for _, x := range exits {
		if x.ID != "B" {
			continue
		}
		found = true
		hasUDP := false
		for _, p := range x.Protocols {
			if p == "udp" {
				hasUDP = true
			}
		}
		if !hasUDP {
			t.Fatalf("catalog udp=true not carried into alternate exit: %+v", x)
		}
		x.Tag = "alt-b"
		configured = append(configured, x)
	}
	if !found {
		t.Fatalf("alternate B not initialized from catalog: %+v routes=%+v", exits, in.ProfileRoutes)
	}
	a.ConfigureExitsWithUDP(configured, nil, nil)
	// Ensure a Ready session with armed policy sees the UDP-capable exit.
	if !a.armed.Load() {
		t.Fatal("session not armed")
	}
	primary, allowed, reason := a.PlanFlow(1, "auto.example:443", true)
	if primary != "alt-b" || len(allowed) != 1 || allowed[0] != "alt-b" {
		t.Fatalf("UDP policy node selection lost catalog udp capability: %s %v %s", primary, allowed, reason)
	}
}

func TestPOL61SelectPathOffIgnoresPolicyForAdaptiveProbes(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch": false, "select_path": false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, a, _ := policySession(t, policyOpts{
		auto:  auto,
		reach: map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}},
			autoRule("select-off.example")),
	})
	key, kerr := a.key("select-off.example:443", false)
	if kerr != nil {
		t.Fatal(kerr)
	}
	if !a.probePathAllowed(key, domainreach.PathDirect) || !a.probePathAllowed(key, domainreach.PathProxy) {
		t.Fatalf("select_path=false policy still restricts probes: direct=%v proxy=%v",
			a.probePathAllowed(key, domainreach.PathDirect), a.probePathAllowed(key, domainreach.PathProxy))
	}
	var checks atomic.Int64
	a.Check = func(ctx context.Context, h, p string) (bool, bool) { checks.Add(1); return true, true }
	a.Probe(context.Background(), key, domainreach.PathDirect)
	a.Probe(context.Background(), key, domainreach.PathProxy)
	if checks.Load() != 2 {
		t.Fatalf("select_path=false probes not scheduled/executed: %d", checks.Load())
	}
	if p, _, _ := a.PlanFlow(1, "select-off.example:443", false); p == "proxy" {
		t.Fatalf("select_path=false policy still selected proxy: %s", p)
	}
}

func TestPOL48PolicySuccessDoesNotReleaseOtherFlowReservation(t *testing.T) {
	start := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(start)
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{
			"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true,
		}, autoRule("owner.example")),
	})
	a.ObserveAt(a.Epoch(), "owner.example:443", "proxy", false, false)
	clk.set(start.Add(6 * time.Second))
	if p, allowed, _ := a.PlanFlow(1, "owner.example:443", false); p != "direct" || !slicesContains(allowed, "proxy") {
		t.Fatalf("flow1 did not reserve secondary trial: %s %v", p, allowed)
	}
	if _, allowed, _ := a.PlanFlow(2, "owner.example:443", false); slicesContains(allowed, "proxy") {
		t.Fatalf("flow2 bypassed flow1 trial reservation: %v", allowed)
	}
	// A success observation from another flow must not release flow1's trial.
	clk.set(start.Add(7 * time.Second))
	a.ObserveAt(a.Epoch(), "owner.example:443", "direct", false, true)
	if _, allowed, _ := a.PlanFlow(3, "owner.example:443", false); slicesContains(allowed, "proxy") {
		t.Fatalf("cross-flow success released flow1 reservation: %v", allowed)
	}
	// Only the owning flow binding/releasing clears its reservation.
	a.BindFlowUpstream(1, "direct")
	if _, allowed, _ := a.PlanFlow(4, "owner.example:443", false); !slicesContains(allowed, "proxy") {
		t.Fatalf("owner release did not free trial: %v", allowed)
	}
	a.ReleaseFlow(4)
}
