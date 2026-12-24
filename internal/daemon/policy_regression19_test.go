package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL128FinalBlockPrecedesBuiltinRoutesRegression19(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_full"
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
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
	if !in.FinalBlock {
		t.Fatal("FinalBlock not enabled")
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
	blockIdx, dohIdx, telegramIdx, verifyIdx := -1, -1, -1, -1
	for i, rule := range rules {
		if rule["outboundTag"] == "block" && rule["network"] == "tcp,udp" && blockIdx < 0 {
			blockIdx = i
		}
		if ips, _ := rule["ip"].([]string); len(ips) > 0 {
			for _, ip := range ips {
				if ip == "1.1.1.1" {
					dohIdx = i
				}
				if ip == "geoip:telegram" {
					telegramIdx = i
				}
			}
		}
		if domains, _ := rule["domain"].([]string); len(domains) == 1 && domains[0] == "domain:"+config.VerifyHost {
			verifyIdx = i
		}
	}
	if blockIdx < 0 || dohIdx < 0 || telegramIdx < 0 || verifyIdx < 0 ||
		blockIdx > dohIdx || blockIdx > telegramIdx || blockIdx > verifyIdx {
		t.Fatalf("terminal block=%d doh=%d telegram=%d verify=%d rules=%+v", blockIdx, dohIdx, telegramIdx, verifyIdx, rules)
	}
	for _, host := range []string{"1.1.1.1", "149.154.167.50", config.VerifyHost} {
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != "" || out["reason"] != "policy_exhausted" {
			t.Fatalf("%s explain=%v want policy_exhausted/block", host, out)
		}
	}
}

func TestPOL137TelegramPolicySelectsTGWSRegression19(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategies []any
		wantTgws   bool
	}{
		{"vpn-only", []any{"vpn"}, false},
		{"vpn-first", []any{"vpn", "tgws"}, false},
		{"tgws-first", []any{"tgws", "vpn"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{"service": "telegram", "path": "tgws", "policy": map[string]any{"strategies": tc.strategies}},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			s.SetTgwsController(fakeTgws{observed: "running"})
			st, _ := s.store.Load()
			settings := routing.SettingsFrom(st.Data)
			if gotTGWS := settings.TelegramMode == "tgws"; gotTGWS != tc.wantTgws {
				t.Fatalf("SettingsFrom TelegramMode=%q want tgws=%v", settings.TelegramMode, tc.wantTgws)
			}
			planner := s.plannerSettings(st.Data)
			if gotTGWS := planner.TelegramMode == "tgws"; gotTGWS != tc.wantTgws {
				t.Fatalf("planner TelegramMode=%q want tgws=%v", planner.TelegramMode, tc.wantTgws)
			}
			d := krouting.Plan(s.buildKernelInput(st))
			if tc.wantTgws {
				if d.Groups["telegram"] != "tgws" {
					t.Fatalf("telegram group=%q want tgws", d.Groups["telegram"])
				}
				return
			}
			if d.Groups["telegram"] == "tgws" {
				t.Fatalf("telegram group selected tgws: %+v", d.Groups)
			}
			for _, a := range d.Actions {
				if a.Target == "tgws" && (a.Kind == krouting.ActServiceStart || a.Kind == krouting.ActServiceRestart) {
					t.Fatalf("unexpected TGWS activation action: %+v", a)
				}
			}
		})
	}
}

func TestPOL56ComparisonReauthorizesAfterDNSAndBetweenProbesRegression19(t *testing.T) {
	oldLookup := qualityLookupIPAddr
	t.Cleanup(func() { qualityLookupIPAddr = oldLookup })

	t.Run("tcp-blocked-dns", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		parsedPort := strings.TrimPrefix(ts.URL, "https://")
		port := strings.Split(parsedPort, ":")[1]
		targetURL := "https://probe.example:" + strings.Split(port, "/")[0] + "/probe.bin"
		entered, release := make(chan struct{}), make(chan struct{})
		qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host != "probe.example" {
				return nil, errors.New("unexpected host")
			}
			close(entered)
			<-release
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile:      policyProfile(nil, autoRule("cdn.example")),
		})
		_ = tlsConfig
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: &tls.Config{InsecureSkipVerify: true}})
		var dials atomic.Int64
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		if _, err := s.store.Save(func(st *storage.State) { st.Data[settingQualityTestTargets] = []any{targetURL} }); err != nil {
			t.Fatal(err)
		}
		k, _ := a.qualityKey("cdn.example:443", "proxy", false)
		done := make(chan struct{})
		go func() { a.compareExits(context.Background(), k); close(done) }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("DNS lookup did not start")
		}
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, "pol56-tcp-block", st.Revision, map[string]any{
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"probe.example"}, "path": "block"},
			}}},
		}); perr != nil {
			t.Fatal(perr)
		}
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("TCP comparison did not finish")
		}
		if dials.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
			t.Fatalf("revoked TCP comparison dialed=%d budget=%d", dials.Load(), s.qualityTestManager().budget.Used())
		}
	})

	t.Run("tcp-revoke-between-probes", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(started) })
			<-release
			w.Write(make([]byte, 128<<10))
		})
		hostPort := strings.TrimPrefix(ts.URL, "https://")
		targetURL := "https://probe.example:" + strings.Split(hostPort, ":")[1] + "/probe.bin"
		qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile:      policyProfile(nil, autoRule("cdn.example")),
		})
		_ = tlsConfig
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: &tls.Config{InsecureSkipVerify: true}})
		var altDials atomic.Int64
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			if tag == "alt-b" {
				altDials.Add(1)
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		if _, err := s.store.Save(func(st *storage.State) { st.Data[settingQualityTestTargets] = []any{targetURL} }); err != nil {
			t.Fatal(err)
		}
		k, _ := a.qualityKey("cdn.example:443", "proxy", false)
		done := make(chan struct{})
		go func() { a.compareExits(context.Background(), k); close(done) }()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("baseline probe did not start")
		}
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, "pol56-tcp-between", st.Revision, map[string]any{
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"probe.example"}, "path": "block"},
			}}},
		}); perr != nil {
			t.Fatal(perr)
		}
		close(release)
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Fatal("TCP comparison did not finish")
		}
		if altDials.Load() != 0 {
			t.Fatalf("alternate dialed after revocation between probes: %d", altDials.Load())
		}
	})

	t.Run("udp-blocked-dns", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host != "probe.example" {
				return nil, errors.New("unexpected host")
			}
			close(entered)
			<-release
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile:      policyProfile(nil, autoRule("cdn.example")),
		})
		targetAddr := startP1Responder(t, udpresponder.Policy{})
		var calls atomic.Int64
		a.ConfigureExitsWithUDP([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, nil, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			calls.Add(1)
			return nil, errors.New("udp dial must not run")
		})
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data[settingQualityProfile] = p1Profile(0)
			st.Data[settingQualityUDPTarget] = "probe.example:" + strings.Split(targetAddr, ":")[1]
		}); err != nil {
			t.Fatal(err)
		}
		udpKey, ok := a.qualityKey("cdn.example:443", "proxy", true)
		if !ok {
			t.Fatal("udp key")
		}
		done := make(chan struct{})
		go func() { a.compareUDPExits(context.Background(), udpKey, false); close(done) }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("UDP DNS lookup did not start")
		}
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, "pol56-udp-block", st.Revision, map[string]any{
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"probe.example"}, "path": "block"},
			}}},
		}); perr != nil {
			t.Fatal(perr)
		}
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("UDP comparison did not finish")
		}
		if calls.Load() != 0 || s.qualityTestManager().budget.Used() != 0 {
			t.Fatalf("revoked UDP comparison dialed=%d budget=%d", calls.Load(), s.qualityTestManager().budget.Used())
		}
	})
}

func TestPOL95UnmatchedObservationsDoNotBypassDynamicPolicyRegression19(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{
		Audit: []routing.Override{
			{Domain: "old.example", Path: routing.PathDirect, Source: routing.SourceAudit},
			{Domain: "stale.example", Path: routing.PathProxy, Source: routing.SourceAudit},
		},
		Escalation: []routing.Override{
			{Domain: "old.example", Path: routing.PathDirect, Source: routing.SourceEscalation},
		},
	})
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range in.DirectDomains {
		if d == "old.example" {
			t.Fatalf("stale audit direct emitted: %v", in.DirectDomains)
		}
	}
	for _, d := range in.PriorityProxyDomains {
		if d == "stale.example" {
			t.Fatalf("stale audit proxy emitted: %v", in.PriorityProxyDomains)
		}
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	if got := builtFirstRuleOutbound(t, built.Config, "old.example"); got == "direct" {
		t.Fatalf("Xray config emitted stale direct rule: %+v", built.Config["routing"])
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	for _, host := range []string{"old.example", "stale.example"} {
		p, allowed, reason := a.PlanFlow(1, host+":443", false)
		if p != "proxy" || len(allowed) == 0 || reason != "policy_primary" {
			t.Fatalf("%s PlanFlow=%q/%v/%q want proxy policy_primary", host, p, allowed, reason)
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != "proxy" || out["reason"] != "policy_primary" {
			t.Fatalf("%s explain=%v want proxy policy_primary", host, out)
		}
	}
}

func TestPOL14NamedCatalogExitUsesPoolLeaseRegression19(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "external:alias-a", "protocols": []any{"tcp", "udp"}},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}},
		},
		profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("named.example")),
	})
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	})
	dial := fakeUpstreamDialer(map[string]bool{}, map[string]string{"alt-upstream": "ALT|", "proxy-upstream": "PROXY|"}, nil)
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "named.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "ALT|")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n := findPoolNode(a, "B"); n != nil && n.Leases >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := findPoolNode(a, "B"); n == nil || n.Leases != 1 {
		t.Fatalf("named catalog exit has no lifetime lease: %+v", n)
	}
	a.nr.mu.Lock()
	if a.nr.flowNodes[1] != "B" {
		a.nr.mu.Unlock()
		t.Fatalf("flow node=%q want B", a.nr.flowNodes[1])
	}
	a.nr.mu.Unlock()
	st, _ := s.store.Load()
	if _, perr := patchSettings(t, s, "pol14-revoke-catalog", st.Revision, map[string]any{
		"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{
			map[string]any{"id": "A", "name": "A"},
		}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if n := findPoolNode(a, "B"); n == nil || n.Leases != 1 || n.Status == "cold" {
		t.Fatalf("lease lost on catalog revocation during flow: %+v", n)
	}
	c.Close()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n := findPoolNode(a, "B"); n == nil || n.Leases == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := findPoolNode(a, "B"); n != nil && n.Leases != 0 {
		t.Fatalf("lease remained after close: %+v", n)
	}
}

func TestPOL137InactiveSelectPathPreservesLegacyTGWSRegression20(t *testing.T) {
	for _, tc := range []struct {
		name string
		auto func(*testing.T) automation.Settings
	}{
		{"manual", func(t *testing.T) automation.Settings {
			auto := automation.Defaults()
			auto.Preset = automation.PresetManual
			auto.Overrides = automation.Switches{}
			auto.Custom = false
			return auto
		}},
		{"profile", func(t *testing.T) automation.Settings {
			auto := automation.Defaults()
			auto.Preset = automation.PresetProfile
			auto.Overrides = automation.Switches{}
			auto.Custom = false
			return auto
		}},
		{"automatic-select-off", func(t *testing.T) automation.Settings {
			return degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = tc.auto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
					map[string]any{
						"service": "telegram", "path": "tgws",
						"policy": map[string]any{"strategies": []any{"vpn", "tgws"}},
					},
				}}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			s.SetTgwsController(fakeTgws{observed: "running"})
			st, _ := s.store.Load()
			settings := routing.SettingsFrom(st.Data)
			if settings.TelegramMode != "tgws" {
				t.Fatalf("inactive select_path TelegramMode=%q want legacy tgws", settings.TelegramMode)
			}
			planner := s.plannerSettings(st.Data)
			if planner.TelegramMode != "tgws" {
				t.Fatalf("planner TelegramMode=%q want legacy tgws", planner.TelegramMode)
			}
			d := krouting.Plan(s.buildKernelInput(st))
			if d.Groups["telegram"] != "tgws" {
				t.Fatalf("telegram group=%q want legacy tgws", d.Groups["telegram"])
			}
			for _, a := range d.Actions {
				if a.Target == "tgws" {
					t.Fatalf("unexpected tgws action in manual/profile path: %+v", a)
				}
			}
		})
	}
}

func TestPOL95UnknownPolicyGateChangesRoutingFingerprintRegression20(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false}).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.saveLayers(routing.Layers{Audit: []routing.Override{{Domain: "old.example", Path: routing.PathDirect, Source: routing.SourceAudit}}})
	st, _ := s.store.Load()
	keyBefore := s.routingSettingsKey(st)
	inBefore, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range inBefore.DirectDomains {
		if d == "old.example" {
			found = true
		}
	}
	if !found {
		t.Fatalf("precondition: stale audit direct not emitted: %+v", inBefore.DirectDomains)
	}
	if _, perr := patchSettings(t, s, "pol95-select-on", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "select_path": true}},
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ = s.store.Load()
	keyAfter := s.routingSettingsKey(st)
	if keyBefore == keyAfter {
		t.Fatal("unknown-policy gate change did not change routingSettingsKey")
	}
	inAfter, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range inAfter.DirectDomains {
		if d == "old.example" {
			t.Fatalf("stale audit direct still emitted after select_path enabled: %v", inAfter.DirectDomains)
		}
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, reason := a.PlanFlow(1, "old.example:443", false); p != "proxy" || reason != "policy_primary" {
		t.Fatalf("PlanFlow=%q/%q want proxy/policy_primary", p, reason)
	}
}

func TestPOL135InactivePolicyKeepsLegacyRawOrderRegression20(t *testing.T) {
	cases := []struct {
		name       string
		auto       func(*testing.T) automation.Settings
		withPolicy bool
		wantSuffix bool
	}{
		{"manual-no-policy", func(t *testing.T) automation.Settings {
			auto := automation.Defaults()
			auto.Preset = automation.PresetManual
			auto.Overrides = automation.Switches{}
			auto.Custom = false
			return auto
		}, false, false},
		{"manual-with-policy", func(t *testing.T) automation.Settings {
			auto := automation.Defaults()
			auto.Preset = automation.PresetManual
			auto.Overrides = automation.Switches{}
			auto.Custom = false
			return auto
		}, true, false},
		{"profile-with-policy", func(t *testing.T) automation.Settings {
			auto := automation.Defaults()
			auto.Preset = automation.PresetProfile
			auto.Overrides = automation.Switches{}
			auto.Custom = false
			return auto
		}, true, false},
		{"automatic-select-off-with-policy", func(t *testing.T) automation.Settings {
			return degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false})
		}, true, false},
		{"automatic-select-on-with-policy", func(t *testing.T) automation.Settings {
			return degradeSwitchAuto(t)
		}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			profile := map[string]any{"rules": []any{}}
			if tc.withPolicy {
				profile["policy"] = map[string]any{"strategies": []any{"vpn"}}
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = tc.auto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "off"}
				st.Data["xray_routes"] = map[string]any{"example.org": "direct", "sub.example.org": "proxy"}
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
			if in.RawSuffixOrder != tc.wantSuffix {
				t.Fatalf("RawSuffixOrder=%v want %v", in.RawSuffixOrder, tc.wantSuffix)
			}
			in.Port = 10810
			in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
			built, err := config.BuildConfig(*in)
			if err != nil {
				t.Fatal(err)
			}
			want := "direct"
			if tc.wantSuffix {
				want = "proxy"
			}
			if got := builtFirstRuleOutbound(t, built.Config, "sub.example.org"); got != want {
				t.Fatalf("sub.example.org first outbound=%q want %q rules=%+v", got, want, built.Config["routing"])
			}
		})
	}
}

func TestPOL140AvoidFilteringRecomputesPolicyDecisionRegression20(t *testing.T) {
	primary, allowed, reason := FilterAvoidDecision("proxy", []string{"proxy"}, "policy_primary", "proxy", true)
	if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" || !DecisionStrict(reason) {
		t.Fatalf("exhausted avoid=%q/%v/%q strict=%v", primary, allowed, reason, DecisionStrict(reason))
	}
	primary, allowed, reason = FilterAvoidDecision("proxy", []string{"proxy", "alt-b"}, "policy_primary", "proxy", true)
	if primary != "alt-b" || len(allowed) != 1 || allowed[0] != "alt-b" || reason != "policy_failover" || DecisionStrict(reason) {
		t.Fatalf("failover avoid=%q/%v/%q strict=%v", primary, allowed, reason, DecisionStrict(reason))
	}
	primary, allowed, reason = FilterAvoidDecision("direct", []string{"direct"}, "", "direct", false)
	if primary != "" || len(allowed) != 0 || reason != "avoided_upstream_unavailable" || DecisionStrict(reason) {
		t.Fatalf("non-policy avoid preserved=%q/%v/%q strict=%v", primary, allowed, reason, DecisionStrict(reason))
	}
	primary, allowed, reason = FilterAvoidDecision("proxy", []string{"proxy"}, "quality_degraded", "proxy", true)
	if primary != "" || len(allowed) != 0 || reason != "policy_exhausted" || !DecisionStrict(reason) {
		t.Fatalf("policy quality_degraded avoid=%q/%v/%q strict=%v", primary, allowed, reason, DecisionStrict(reason))
	}
	primary, allowed, reason = FilterAvoidDecision("proxy", []string{"proxy"}, "policy_forced", "proxy", false)
	if primary != "" || len(allowed) != 0 || reason != "policy_forced" || DecisionStrict(reason) {
		t.Fatalf("legacy forced avoid=%q/%v/%q strict=%v", primary, allowed, reason, DecisionStrict(reason))
	}
}

func TestPOL136NativeProxyIntersectsAdaptiveRelayRegression21(t *testing.T) {
	cases := []struct {
		name       string
		strategies []any
		wantBlock  bool
	}{
		{"direct-only", []any{"direct"}, true},
		{"direct-then-vpn", []any{"direct", "vpn"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile:      policyProfile(map[string]any{"strategies": tc.strategies}, autoRule("bank.example")),
			})
			a.SetNativePolicyRules([]NativePolicyRule{{Action: "proxy", ExactDomains: []string{"bank.example"}}})
			p, allowed, reason := a.PlanFlow(900, "bank.example:443", false)
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != p || out["reason"] != reason {
				t.Fatalf("explain=%v/%v want PlanFlow=%q/%q", out["route"], out["reason"], p, reason)
			}
			explainAllowed, _ := out["allowed"].([]string)
			if len(explainAllowed) != len(allowed) || (len(allowed) > 0 && explainAllowed[0] != allowed[0]) {
				t.Fatalf("explain allowed=%v want %v", explainAllowed, allowed)
			}
			if tc.wantBlock {
				if p != "" || len(allowed) != 0 || reason != "policy_exhausted" || out["exhausted"] != true {
					t.Fatalf("blocked parity=%q/%v/%q out=%v", p, allowed, reason, out)
				}
			} else if p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "policy_failover" {
				t.Fatalf("proxy parity=%q/%v/%q", p, allowed, reason)
			}
			var directCalls, proxyCalls atomic.Int64
			base := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, nil)
			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch addr {
				case "direct-upstream":
					directCalls.Add(1)
				case "proxy-upstream":
					proxyCalls.Add(1)
				}
				return base(ctx, network, addr)
			}
			_, addr := newPolicyRelay(t, a, dial)
			c, err := dialPolicySOCKSServer(t, addr, "bank.example:443")
			if tc.wantBlock {
				if err == nil || err.Error() != "socks rep=2" {
					t.Fatalf("direct-only under native proxy err=%v want strict block", err)
				}
				if directCalls.Load() != 0 || proxyCalls.Load() != 0 {
					t.Fatalf("blocked intersection dialed direct=%d proxy=%d", directCalls.Load(), proxyCalls.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			readExactly(t, c, "PROXY|")
			c.Close()
			if directCalls.Load() != 0 || proxyCalls.Load() != 1 {
				t.Fatalf("native proxy intersection dialed direct=%d proxy=%d want 0/1", directCalls.Load(), proxyCalls.Load())
			}
		})
	}
}

func TestPOL144NativeConstraintLegacyExplainParityRegression22(t *testing.T) {
	for _, tc := range []struct {
		name        string
		profileRule map[string]any
		native      NativePolicyRule
	}{
		{"native-block-vpn", map[string]any{"domains": []any{"bank.example"}, "path": "vpn"},
			NativePolicyRule{Action: "block", ExactDomains: []string{"bank.example"}}},
		{"native-proxy-direct", map[string]any{"domains": []any{"bank.example"}, "path": "direct"},
			NativePolicyRule{Action: "proxy", ExactDomains: []string{"bank.example"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile:      policyProfile(nil, tc.profileRule),
			})
			a.SetNativePolicyRules([]NativePolicyRule{tc.native})
			p, allowed, reason, owned := a.PlanFlowOwned(900, "bank.example:443", false)
			if owned {
				t.Fatal("fixed legacy rule unexpectedly reported policy ownership")
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != p || out["reason"] != reason {
				t.Fatalf("legacy explain=%v/%v want %q/%q", out["route"], out["reason"], p, reason)
			}
			explainAllowed, _ := out["allowed"].([]string)
			if len(explainAllowed) != len(allowed) || (len(allowed) > 0 && explainAllowed[0] != allowed[0]) {
				t.Fatalf("legacy explain allowed=%v want %v", explainAllowed, allowed)
			}
		})
	}
}

func TestPOL135RawSuffixGateFingerprintTransitionsRegression21(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false}).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["xray_routes"] = map[string]any{"example.org": "direct", "sub.example.org": "proxy"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	keyOff := s.routingSettingsKey(st)
	inOff, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if inOff.RawSuffixOrder {
		t.Fatal("select_path=false unexpectedly enabled raw suffix order")
	}
	patch := func(id string, on bool) {
		t.Helper()
		st, _ := s.store.Load()
		if _, perr := patchSettings(t, s, id, st.Revision, map[string]any{
			"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "select_path": on}},
		}); perr != nil {
			t.Fatal(perr)
		}
	}
	patch("pol135-on", true)
	st, _ = s.store.Load()
	keyOn := s.routingSettingsKey(st)
	if keyOn == keyOff {
		t.Fatal("select_path=false->true did not change routingSettingsKey")
	}
	inOn, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !inOn.RawSuffixOrder {
		t.Fatal("select_path=true did not enable raw suffix order")
	}
	patch("pol135-off", false)
	st, _ = s.store.Load()
	if keyBack := s.routingSettingsKey(st); keyBack != keyOff {
		t.Fatalf("select_path=true->false key=%q want original %q", keyBack, keyOff)
	}
}

func TestPOL14ReservationNotReadyUntilConfirmedRegression20(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "external:alias-a", "protocols": []any{"tcp", "udp"}},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}},
		},
		profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("named.example")),
	})
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return nil, context.Canceled
	})
	// CONNECT reservation alone (also the silent-UDP sequence) must not mark
	// the alternate ready or allocate a lease.
	a.BindFlowUpstream(77, "alt-b")
	if n := findPoolNode(a, "B"); n == nil || string(n.Status) == "ready" || n.Leases != 0 {
		t.Fatalf("premature readiness after CONNECT reservation: %+v", n)
	}
	a.nr.mu.Lock()
	reserved := a.nr.flows[77] != ""
	a.nr.mu.Unlock()
	if !reserved {
		t.Fatal("CONNECT did not track flow reservation")
	}
	a.FailFlowUpstream(77, "alt-b")
	if n := findPoolNode(a, "B"); n != nil && (string(n.Status) == "ready" || n.Leases != 0) {
		t.Fatalf("reservation failure left ready/lease state: %+v", n)
	}
	// TCP CONNECT followed by reset before first reply through the real relay.
	resetDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "alt-upstream" {
			return nil, errors.New("unexpected upstream " + addr)
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			head := make([]byte, 2)
			if _, err := io.ReadFull(server, head); err != nil {
				return
			}
			if _, err := io.ReadFull(server, make([]byte, int(head[1]))); err != nil {
				return
			}
			if _, err := server.Write([]byte{5, 2}); err != nil {
				return
			}
			auth := make([]byte, 2)
			if _, err := io.ReadFull(server, auth); err != nil {
				return
			}
			if _, err := io.ReadFull(server, make([]byte, int(auth[1]))); err != nil {
				return
			}
			plen := make([]byte, 1)
			if _, err := io.ReadFull(server, plen); err != nil {
				return
			}
			if _, err := io.ReadFull(server, make([]byte, int(plen[0]))); err != nil {
				return
			}
			if _, err := server.Write([]byte{1, 0}); err != nil {
				return
			}
			req := make([]byte, 4)
			if _, err := io.ReadFull(server, req); err != nil {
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
				if _, err := io.ReadFull(server, lb); err != nil {
					return
				}
				skip = int(lb[0])
			default:
				return
			}
			if _, err := io.ReadFull(server, make([]byte, skip+2)); err != nil {
				return
			}
			_, _ = server.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		}()
		return client, nil
	}
	_, addr := newPolicyRelay(t, a, resetDial)
	c, err := dialPolicySOCKSServer(t, addr, "named.example:443")
	if err == nil {
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, _ = c.Read(make([]byte, 1))
		c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.nr.mu.Lock()
		active := len(a.nr.flows) != 0
		a.nr.mu.Unlock()
		n := findPoolNode(a, "B")
		if !active && (n == nil || n.Leases == 0) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := findPoolNode(a, "B"); n != nil && (string(n.Status) == "ready" || n.Leases != 0) {
		t.Fatalf("reset-before-reply left ready/lease state: %+v", n)
	}
	// Confirmed transfer promotes and issues a real lease, then release cleans up.
	a.BindFlowUpstream(88, "alt-b")
	a.ConfirmFlowUpstream(88, "alt-b")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n := findPoolNode(a, "B"); n != nil && string(n.Status) == "ready" && n.Leases == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := findPoolNode(a, "B"); n == nil || string(n.Status) != "ready" || n.Leases != 1 {
		t.Fatalf("confirmed transfer did not issue lease: %+v", n)
	}
	a.ReleaseFlow(88)
	if n := findPoolNode(a, "B"); n != nil && n.Leases != 0 {
		t.Fatalf("lease remained after release: %+v", n)
	}
}

func TestPOL147UnknownPolicyWithNativeDirectMatchesExplainRegression23(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategies []any
		want       string
		wantReason string
	}{
		{"vpn-only", []any{"vpn"}, "proxy", "policy_primary"},
		{"direct-only", []any{"direct"}, "direct", "policy_primary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a, _ := policySession(t, policyOpts{
				qualityClock: clk,
				reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile:      policyProfile(map[string]any{"strategies": tc.strategies}),
			})
			a.SetNativePolicyRules([]NativePolicyRule{{Action: "direct", ExactDomains: []string{"bank.example"}}})
			p, allowed, reason := a.PlanFlow(900, "bank.example:443", false)
			if p != tc.want || len(allowed) == 0 || allowed[0] != tc.want || reason != tc.wantReason {
				t.Fatalf("PlanFlow=%q/%v/%q want %s/%s", p, allowed, reason, tc.want, tc.wantReason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != p || out["reason"] != reason {
				t.Fatalf("explain=%v/%v want PlanFlow=%q/%q", out["route"], out["reason"], p, reason)
			}
		})
	}
}

func TestPOL139NativeExceptionBeforeLowerBlockRelayRegression23(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile:      policyProfile(map[string]any{"strategies": []any{"vpn"}}, autoRule("example.org")),
	})
	a.SetNativePolicyRules([]NativePolicyRule{
		{Action: "proxy", ExactDomains: []string{"bank.example.org"}},
		{Action: "block", SuffixDomains: []string{"example.org"}},
	})
	p, allowed, reason := a.PlanFlow(900, "bank.example.org:443", false)
	if p != "proxy" || len(allowed) == 0 || reason == "policy_exhausted" {
		t.Fatalf("exception PlanFlow=%q/%v/%q want proxy", p, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example.org", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" {
		t.Fatalf("exception explain=%v want proxy", out)
	}
	sp, sad, sreason := a.PlanFlow(901, "other.example.org:443", false)
	if sp != "" || len(sad) != 0 || sreason != "blocked" {
		t.Fatalf("sibling PlanFlow=%q/%v/%q want blocked", sp, sad, sreason)
	}
	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "other.example.org", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "blocked" {
		t.Fatalf("sibling explain=%v", out)
	}
}

func TestPOL67AdaptiveProbeAddressIntersectsNativeRestrictionsRegression23(t *testing.T) {
	oldLookup := adaptiveProbeLookupIP
	t.Cleanup(func() { adaptiveProbeLookupIP = oldLookup })
	for _, action := range []string{"proxy", "block"} {
		t.Run(action, func(t *testing.T) {
			adaptiveProbeLookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
				if host != "probe.example" {
					return nil, &net.DNSError{Err: "unexpected host", Name: host, IsNotFound: true}
				}
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			_, a, _ := policySession(t, policyOpts{
				reach: map[string]any{"mode": "all_captured", "active_checks": "configured", "persist": false, "probe_workers": 1, "probes_per_minute": 1},
				profile: policyProfile(map[string]any{"strategies": []any{"direct"}},
					autoRule("probe.example")),
			})
			a.SetNativePolicyRules([]NativePolicyRule{{Action: action, Prefixes: []netip.Prefix{netip.MustParsePrefix("93.184.216.0/24")}}})
			var pinnedCalls atomic.Int64
			a.CheckPinned = func(ctx context.Context, h string, addr netip.Addr, p string) (bool, bool) {
				pinnedCalls.Add(1)
				return true, true
			}
			key, err := a.key("probe.example:443", false)
			if err != nil {
				t.Fatal(err)
			}
			res := a.Probe(context.Background(), key, domainreach.PathDirect)
			if res.OK || pinnedCalls.Load() != 0 || a.probes.Load() != 0 {
				t.Fatalf("native %s CIDR dialed probe: res=%+v pinned=%d", action, res, pinnedCalls.Load())
			}
		})
	}
}

func TestPOL144ExhaustedPolicyReasonPreservedWithNativeBlockRegression23(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile:      policyProfile(map[string]any{"strategies": []any{"zapret"}}, autoRule("exhausted.example")),
	})
	a.SetNativePolicyRules([]NativePolicyRule{{Action: "block", ExactDomains: []string{"exhausted.example"}}})
	p, allowed, reason := a.PlanFlow(900, "exhausted.example:443", false)
	if p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
		t.Fatalf("PlanFlow=%q/%v/%q want policy_exhausted", p, allowed, reason)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "exhausted.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("explain route=%v reason=%v want policy_exhausted", out["route"], out["reason"])
	}
	if out["exhausted"] != true {
		t.Fatalf("explain exhausted=%v want true", out["exhausted"])
	}
}

func TestPOL149DirectOnlyNodeRejectedAsVPNRegression24(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outbound map[string]any
	}{
		{"xray-freedom", map[string]any{"protocol": "freedom", "settings": map[string]any{}}},
		{"sing-direct", map[string]any{"type": "direct"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules":  []any{autoRule("unknown.example")},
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
			in.Server = config.Server{Name: "A", Outbound: tc.outbound}
			a := s.newAdaptive(st, "A", in)
			if a == nil {
				t.Fatal("adaptive session not created")
			}
			a.Ready()
			p, allowed, reason := a.PlanFlow(1, "unknown.example:443", false)
			if p != "" || len(allowed) != 0 || reason != "policy_exhausted" {
				t.Fatalf("PlanFlow=%q/%v/%q want policy_exhausted", p, allowed, reason)
			}
			dec := a.staticPolicyDecision(routing.ProfilePolicy{Strategies: []string{"vpn"}})
			if dec.Primary != "" || len(dec.Allowed) != 0 || dec.Reason != "policy_exhausted" {
				t.Fatalf("static decision=%q/%v/%q want policy_exhausted", dec.Primary, dec.Allowed, dec.Reason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "unknown.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "" || out["reason"] != "policy_exhausted" {
				t.Fatalf("explain=%v want policy_exhausted", out)
			}
			var dials atomic.Int64
			dial := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, &dials)
			_, addr := newPolicyRelay(t, a, dial)
			if _, derr := dialPolicySOCKSServer(t, addr, "unknown.example:443"); derr == nil || derr.Error() != "socks rep=2" {
				t.Fatalf("direct-only VPN-only relay err=%v want rep=2", derr)
			}
			if dials.Load() != 0 {
				t.Fatalf("direct-only outbound dialed %d times", dials.Load())
			}
			a.Retire()
			if s.mainOutboundIsDirect() {
				t.Fatal("retired session left stale main-direct capability")
			}
			// Static startup publishes the confirmed engine transport capability.
			s.publishExecutorMainOutbound(true)
			if _, serr := s.store.Save(func(st *storage.State) {
				st.Data["reachability"] = map[string]any{"mode": "off"}
			}); serr != nil {
				t.Fatal(serr)
			}
			out, perr = s.dispatch("reachability.explain", map[string]any{
				"host": "unknown.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "" || out["reason"] != "policy_exhausted" {
				t.Fatalf("static explain=%v want policy_exhausted", out)
			}
		})
	}
}

func TestPOL150LegacyDialUsesNativeDirectConstraintRegression24(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto.DefaultPath = automation.PathProxy
	var aerr error
	auto, aerr = auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch":    false,
		"unknown_destinations": "default_path",
	}})
	if aerr != nil {
		t.Fatal(aerr)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:    auto,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil),
	})
	a.SetNativePolicyRules([]NativePolicyRule{{Action: "direct", ExactDomains: []string{"bank.example"}}})
	p, allowed, reason := a.PlanFlow(1, "bank.example:443", false)
	if p != "direct" || len(allowed) == 0 || allowed[0] != "direct" {
		t.Fatalf("PlanFlow=%q/%v/%q want direct", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(1, "bank.example:443", "direct", false) {
		t.Fatal("legacy dial authorization rejected planning-approved direct native exception")
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "direct" {
		t.Fatalf("explain=%v want direct", out)
	}
	var directCalls, proxyCalls atomic.Int64
	base := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, nil)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "direct-upstream":
			directCalls.Add(1)
		case "proxy-upstream":
			proxyCalls.Add(1)
		}
		return base(ctx, network, addr)
	}
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "bank.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "DIRECT|")
	c.Close()
	if directCalls.Load() != 1 || proxyCalls.Load() != 0 {
		t.Fatalf("relay dialed direct=%d proxy=%d want 1/0", directCalls.Load(), proxyCalls.Load())
	}
}

func TestPOL147PolicyManagedUnknownMethodRegression24(t *testing.T) {
	_, managed, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}}),
	})
	if !managed.PolicyManagedUnknown() {
		t.Fatal("policy-managed all_captured session reported false")
	}
	_, noPolicy, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil),
	})
	if noPolicy.PolicyManagedUnknown() {
		t.Fatal("no-policy session reported policy-managed unknown")
	}
	manual := degradeAuto(t, map[string]any{"ask_before_switch": false})
	manual.Preset = automation.PresetManual
	manual.Overrides = automation.Switches{}
	manual.Custom = false
	_, manualSession, _ := policySession(t, policyOpts{
		auto:    manual,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}}),
	})
	if manualSession.PolicyManagedUnknown() {
		t.Fatal("manual session reported policy-managed unknown")
	}
}

func TestPOL151MixedCaseNullPolicyRejectedRegression24(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, perr := patchSettings(t, s, "pol151-init", 0, map[string]any{
		"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{}}},
		"routing_active":   "p",
	}); perr != nil {
		t.Fatal(perr)
	}
	st, _ := s.store.Load()
	rev := st.Revision
	bad := []map[string]any{
		{"routing_profiles": map[string]any{"inactive": map[string]any{"rules": []any{}, "Policy": nil}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"rules": []any{}, "POLICY": map[string]any{"strategies": []any{"vpn"}}}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"rules": []any{map[string]any{"domains": []any{"x.example"}, "path": "auto", "Policy": nil}}}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"rules": []any{map[string]any{"domains": []any{"x.example"}, "path": "auto", "Policy": map[string]any{"strategies": []any{"vpn"}}}}}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"Rules": []any{map[string]any{"domains": []any{"x.example"}, "path": "auto", "Policy": nil}}}}},
		{"routing_profiles": map[string]any{"inactive": map[string]any{"RULES": []any{map[string]any{"domains": []any{"x.example"}, "path": "auto", "Policy": nil}}}}},
	}
	for i, patch := range bad {
		if _, perr := patchSettings(t, s, "pol151-bad-"+strconv.Itoa(i), int(rev), patch); perr == nil || string(perr.Kind) != "INVALID_PARAMS" {
			t.Fatalf("bad patch %d accepted or wrong error: %v", i, perr)
		}
		cur, _ := s.store.Load()
		if cur.Revision != rev {
			t.Fatalf("revision changed on rejected patch %d: %d != %d", i, cur.Revision, rev)
		}
	}
}

func TestPOL153FixedVPNRejectedOnDirectOnlyMainRegression25(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule map[string]any
	}{
		{"vpn", map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, a, _ := policySession(t, policyOpts{
				reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: policyProfile(nil, tc.rule),
			})
			a.SetMainOutboundDirect(true)
			p, allowed, reason := a.PlanFlow(1, "fixed.example:443", false)
			if p != "" || len(allowed) != 0 || reason != "proxy_forbidden" {
				t.Fatalf("PlanFlow=%q/%v/%q want proxy_forbidden", p, allowed, reason)
			}
			if a.UpstreamAuthorizedAttempt(1, "fixed.example:443", "proxy", false) {
				t.Fatal("pending dial authorized proxy on direct-only main")
			}
			if a.UpstreamAuthorized("proxy", false) {
				t.Fatal("UpstreamAuthorized(proxy) true on direct-only main")
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{
				"host": "fixed.example", "port": json.Number("443"), "transport": "tcp",
			})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "" || out["reason"] != "proxy_forbidden" {
				t.Fatalf("explain=%v want proxy_forbidden", out)
			}
			var dials atomic.Int64
			dial := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, &dials)
			_, addr := newPolicyRelay(t, a, dial)
			if _, derr := dialPolicySOCKSServer(t, addr, "fixed.example:443"); derr == nil || derr.Error() != "socks rep=2" {
				t.Fatalf("relay err=%v want rep=2", derr)
			}
			if dials.Load() != 0 {
				t.Fatalf("direct-only fixed VPN dialed %d upstreams", dials.Load())
			}
		})
	}
}

func TestPOL152DirectOnlyMainKeepsAuthorizedAlternateExitRegression25(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile:      policyProfile(map[string]any{"strategies": []any{"vpn", "node:B"}}, autoRule("backup.example")),
		exits:        []AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	a.SetMainOutboundDirect(true)
	p, allowed, reason := a.PlanFlow(1, "backup.example:443", false)
	if p != "alt-b" || len(allowed) == 0 || allowed[0] != "alt-b" {
		t.Fatalf("PlanFlow=%q/%v/%q want alt-b", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(1, "backup.example:443", "alt-b", false) {
		t.Fatal("authorized alternate exit rejected after direct-only main")
	}
	if a.UpstreamAuthorized("proxy", false) {
		t.Fatal("main proxy authorized on direct-only main")
	}
}

func TestPOL154HealthProbePermissionsDirectOnlyMainRegression25(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}},
			map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"},
			autoRule("www.youtube.com")),
	})
	a.SetMainOutboundDirect(true)
	st, _ := s.store.Load()
	settings := routing.SettingsFrom(st.Data)
	hp := s.newHealthProbePolicy(st, settings, false)
	if hp.routeAllowed("fixed.example", true) || hp.routeAllowed("fixed.example", false) {
		t.Fatalf("fixed VPN granted probe permission on direct-only main: direct=%v proxy=%v",
			hp.routeAllowed("fixed.example", false), hp.routeAllowed("fixed.example", true))
	}
	env := s.healthEnv()
	if env.ProbeProxyAllowed["youtube"] || env.ProbeDirectAllowed["youtube"] {
		t.Fatalf("health env granted VPN-only probe on direct-only main: %+v", env)
	}
}

func TestPOL150FixedVPNSurvivesNativeDirectExceptionRegression25(t *testing.T) {
	s, a, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, map[string]any{"domains": []any{"bank.example"}, "path": "vpn"}),
	})
	a.SetNativePolicyRules([]NativePolicyRule{{Action: "direct", ExactDomains: []string{"bank.example"}}})
	p, allowed, reason := a.PlanFlow(1, "bank.example:443", false)
	if p != "proxy" || len(allowed) == 0 || allowed[0] != "proxy" || reason != "policy_forced" {
		t.Fatalf("PlanFlow=%q/%v/%q want proxy/policy_forced", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(1, "bank.example:443", "proxy", false) {
		t.Fatal("pending dial rejected fixed VPN proxy after native direct exception")
	}
	if a.UpstreamAuthorizedAttempt(1, "bank.example:443", "direct", false) {
		t.Fatal("pending dial authorized direct for fixed VPN restriction")
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" {
		t.Fatalf("explain=%v want proxy/policy_forced", out)
	}
	var directCalls, proxyCalls atomic.Int64
	base := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, nil)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "direct-upstream":
			directCalls.Add(1)
		case "proxy-upstream":
			proxyCalls.Add(1)
		}
		return base(ctx, network, addr)
	}
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "bank.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "PROXY|")
	c.Close()
	if directCalls.Load() != 0 || proxyCalls.Load() != 1 {
		t.Fatalf("relay dialed direct=%d proxy=%d want 0/1", directCalls.Load(), proxyCalls.Load())
	}
}

type lifecycleFakeExecutor struct {
	status ExecutorStatus
}

func (e *lifecycleFakeExecutor) Start(_ context.Context, cand ExecutorCandidate) (ExecutorStatus, error) {
	e.status.Running = true
	e.status.Generation = cand.Generation
	return e.status, nil
}
func (e *lifecycleFakeExecutor) Stop(context.Context) (ExecutorStatus, error) {
	e.status.Running = false
	return e.status, nil
}
func (e *lifecycleFakeExecutor) Status() ExecutorStatus { return e.status }

func TestPOL128DirectOnlyMainFullTunnelInputRegression26(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_full"
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.publishExecutorMainOutbound(true)
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.UnknownPolicyEligible || !in.UnknownPolicyVPN || !in.FinalBlock {
		t.Fatalf("direct-only full-tunnel input=%+v want eligible VPN FinalBlock", in)
	}
	s.publishExecutorMainOutbound(false)
	in, err = s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.UnknownPolicyEligible || !in.UnknownPolicyVPN || in.FinalBlock {
		t.Fatalf("real-VPN full-tunnel input=%+v want eligible VPN without FinalBlock", in)
	}
}

func TestPOL153LegacyDefaultProxyDirectOnlyContextRegression26(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto.DefaultPath = automation.PathProxy
	var aerr error
	auto, aerr = auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"ask_before_switch":    false,
		"unknown_destinations": "default_path",
	}})
	if aerr != nil {
		t.Fatal(aerr)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:    auto,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil),
	})
	a.SetMainOutboundDirect(true)
	a.SetNativePolicyRules([]NativePolicyRule{{Action: "direct", ExactDomains: []string{"bank.example"}}})

	// Unrestricted legacy default proxy remains available in diagnostics.
	if p, allowed, reason := a.PlanFlow(2, "other.example:443", false); p != "proxy" || len(allowed) == 0 || reason != reasonDefaultPath {
		t.Fatalf("unrestricted default proxy=%q/%v/%q want proxy/default_path", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(2, "other.example:443", "proxy", false) {
		t.Fatal("unrestricted legacy proxy revalidation rejected on direct-only main")
	}

	p, allowed, reason := a.PlanFlow(1, "bank.example:443", false)
	if p != "direct" || len(allowed) == 0 || allowed[0] != "direct" {
		t.Fatalf("native direct PlanFlow=%q/%v/%q want direct", p, allowed, reason)
	}
	if !a.UpstreamAuthorizedAttempt(1, "bank.example:443", "direct", false) {
		t.Fatal("direct-only legacy dial authorization rejected native direct exception")
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "direct" {
		t.Fatalf("explain=%v want direct", out)
	}
	var directCalls, proxyCalls atomic.Int64
	base := fakeUpstreamDialer(map[string]bool{}, map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, nil)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "direct-upstream":
			directCalls.Add(1)
		case "proxy-upstream":
			proxyCalls.Add(1)
		}
		return base(ctx, network, addr)
	}
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "bank.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "DIRECT|")
	c.Close()
	if directCalls.Load() != 1 || proxyCalls.Load() != 0 {
		t.Fatalf("relay dialed direct=%d proxy=%d want 1/0", directCalls.Load(), proxyCalls.Load())
	}
}

func TestPOL154MainOutboundCapabilityLifecycleRegression26(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["capture_mode"] = "tun_full"
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "n1", "endpoint": "127.0.0.1:443"}}}
		st.Data["applied_node"] = "n1"
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules": []any{
				map[string]any{"domains": []any{"fixed.example"}, "path": "vpn"},
				autoRule("www.youtube.com"),
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	ex := &lifecycleFakeExecutor{status: ExecutorStatus{MainOutboundDirect: true, MainOutboundKnown: true}}
	s.SetSessionExecutor(ex)
	if perr := s.confirmSessionExecutor(context.Background()); perr != nil {
		t.Fatal(perr)
	}
	if !s.mainOutboundIsDirect() {
		t.Fatal("confirmed static startup did not publish direct-only capability")
	}
	st, _ := s.store.Load()
	settings := routing.SettingsFrom(st.Data)
	hp := s.newHealthProbePolicy(st, settings, false)
	if hp.routeAllowed("fixed.example", true) || hp.routeAllowed("fixed.example", false) {
		t.Fatalf("fixed VPN probe allowed on direct-only main: direct=%v proxy=%v",
			hp.routeAllowed("fixed.example", false), hp.routeAllowed("fixed.example", true))
	}
	if hp.routeAllowed("www.youtube.com", true) || hp.routeAllowed("www.youtube.com", false) {
		t.Fatalf("VPN-only policy probe allowed on direct-only main: direct=%v proxy=%v",
			hp.routeAllowed("www.youtube.com", false), hp.routeAllowed("www.youtube.com", true))
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "unknown.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("static direct-only explain=%v want policy_exhausted", out)
	}
	if err := s.stopSessionExecutor(); err != nil {
		t.Fatal(err)
	}
	if s.mainOutboundIsDirect() {
		t.Fatal("confirmed stop left stale direct-only capability")
	}
	out, perr = s.dispatch("reachability.explain", map[string]any{
		"host": "unknown.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" {
		t.Fatalf("post-stop static explain=%v want proxy", out)
	}

	// Unrestricted legacy diagnostics are not disabled by direct-only main.
	legacy, legacySession, _ := policySession(t, policyOpts{
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil),
	})
	legacySession.SetMainOutboundDirect(true)
	lst, _ := legacy.store.Load()
	lhp := legacy.newHealthProbePolicy(lst, routing.SettingsFrom(lst.Data), false)
	if !lhp.routeAllowed("api.deepseek.com", true) || !lhp.routeAllowed("api.deepseek.com", false) {
		t.Fatalf("unrestricted legacy health diagnostics disabled: direct=%v proxy=%v",
			lhp.routeAllowed("api.deepseek.com", false), lhp.routeAllowed("api.deepseek.com", true))
	}

	// A retiring predecessor must not clobber a successor's capability.
	successorSession := buildPolicySession(t, legacy, newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC()), nil)
	defer successorSession.Retire()
	successorSession.SetMainOutboundDirect(true)
	legacySession.Retire()
	if !legacy.mainOutboundIsDirect() {
		t.Fatal("retiring predecessor clobbered successor capability")
	}
}

func TestPOL157StaticPolicyExhaustionProcessGameRegression26(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rule   map[string]any
		params map[string]any
	}{
		{"process", map[string]any{"process": "game.exe", "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}},
			map[string]any{"host": "game.example", "port": json.Number("443"), "transport": "tcp", "process": "game.exe"}},
		{"game_port", map[string]any{"game_port": 24900, "path": "auto", "policy": map[string]any{"strategies": []any{"vpn"}}},
			map[string]any{"host": "game.example", "port": json.Number("443"), "transport": "tcp", "game_port": json.Number("24900")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, a, _ := policySession(t, policyOpts{
				reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
				profile: policyProfile(nil, tc.rule),
			})
			a.SetMainOutboundDirect(true)
			out, perr := s.dispatch("reachability.explain", tc.params)
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != "" || out["reason"] != "policy_exhausted" || out["exhausted"] != true {
				t.Fatalf("explain=%v want policy_exhausted/exhausted", out)
			}
			if allowed, _ := out["allowed"].([]string); len(allowed) != 0 {
				t.Fatalf("exhausted explain allowed=%v", allowed)
			}
		})
	}
}

func TestPOL135LegacyPreserveOrderStateRegression27(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{map[string]any{"domains": []any{"auto.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
		st.Data["xray_routes"] = map[string]any{
			"sub.auto.example": "proxy",
			"example.org":      "direct",
			"sub.example.org":  "proxy",
		}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.ProfilePreserveOrder || in.ProfileOrdered || in.RawSuffixOrder {
		t.Fatalf("legacy preserve flags ordered=%v preserve=%v suffix=%v", in.ProfileOrdered, in.ProfilePreserveOrder, in.RawSuffixOrder)
	}
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
	firstOutbound := func(host string) string {
		for _, rule := range rules {
			domains, _ := rule["domain"].([]string)
			for _, raw := range domains {
				d := strings.TrimPrefix(strings.TrimPrefix(raw, "domain:"), "full:")
				if host == d || strings.HasSuffix(host, "."+d) {
					if tag, ok := rule["outboundTag"].(string); ok {
						return tag
					}
				}
			}
		}
		return ""
	}
	if got := firstOutbound("sub.example.org"); got != "direct" {
		t.Fatalf("legacy raw nested outbound=%q want direct", got)
	}
	if got := firstOutbound("sub.auto.example"); got != "proxy" {
		t.Fatalf("promoted raw outbound=%q want proxy", got)
	}
}

func TestPOL153NativeProxyDirectOnlyMainRegression27(t *testing.T) {
	auto := degradeAuto(t, map[string]any{
		"ask_before_switch": false, "unknown_destinations": "default_path", "fallback": true,
	})
	auto.DefaultPath = automation.PathDirect
	_, a, _ := policySession(t, policyOpts{
		auto:    auto,
		reach:   map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil),
	})
	a.SetMainOutboundDirect(true)
	a.SetNativePolicyRules([]NativePolicyRule{{Action: "proxy", ExactDomains: []string{"bank.example"}}})
	p, allowed, reason := a.PlanFlow(1, "bank.example:443", false)
	if p != "" || len(allowed) != 0 || reason == "" {
		t.Fatalf("PlanFlow=%q/%v/%q want blocked without direct-only proxy", p, allowed, reason)
	}
	for _, tag := range []string{"proxy", "direct"} {
		if a.UpstreamAuthorizedAttempt(1, "bank.example:443", tag, false) {
			t.Fatalf("pending dial authorized %s under native mandatory proxy on direct-only main", tag)
		}
	}
	out, perr := a.owner.dispatch("reachability.explain", map[string]any{
		"host": "bank.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != reason {
		t.Fatalf("explain=%v want blocked parity %q", out, reason)
	}
}

func TestPOL156RawProxyCoveredByVPNPolicyRequiresVPNRegression27(t *testing.T) {
	auto := degradeSwitchAuto(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn"}},
			"rules":  []any{map[string]any{"domains": []any{"example.org"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
		st.Data["xray_routes"] = map[string]any{
			"bank.example.org": "proxy",
			"example.org":      "proxy",
			"unrelated.test":   "proxy",
		}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]config.ProfileRoute{}
	for _, r := range in.ProfileRoutes {
		if r.Raw {
			seen[r.Target] = r
		}
	}
	for _, host := range []string{"bank.example.org", "example.org"} {
		r, ok := seen[host]
		if !ok || !r.RequiresVPN || r.FallbackDirect {
			t.Fatalf("covered raw proxy %s route=%+v want RequiresVPN", host, r)
		}
	}
	if r, ok := seen["unrelated.test"]; ok && r.RequiresVPN {
		t.Fatalf("unrelated raw route widened: %+v", r)
	}
}

func TestPOL157StaticExplainFallbackDirectDirectOnlyMainRegression27(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeSwitchAuto(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  []any{autoRule("fallback.example")},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	s.publishExecutorMainOutbound(true)
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range in.ProfileRoutes {
		if r.Target == "fallback.example" {
			found = true
			if r.Path != "proxy" || !r.FallbackDirect || r.RequiresVPN {
				t.Fatalf("compiled fallback route=%+v want FallbackDirect proxy", r)
			}
		}
	}
	if !found {
		t.Fatalf("missing fallback route: %+v", in.ProfileRoutes)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{
		"host": "fallback.example", "port": json.Number("443"), "transport": "tcp",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	allowed, _ := out["allowed"].([]string)
	if out["route"] != "direct" || len(allowed) != 1 || allowed[0] != "direct" ||
		out["reason"] != "policy_failover" || out["exhausted"] == true {
		t.Fatalf("fallback explain=%v want direct/[direct]/policy_failover", out)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if view == nil || view["primary"] != "direct" || view["reason"] != "policy_failover" ||
		skippedReason(view, "vpn") != "vpn_forbidden" {
		t.Fatalf("fallback effective_policy=%v want primary direct/skipped vpn_forbidden", view)
	}
}

func TestPOL156ProcessGamePromotedRawRequiresVPNRegression28(t *testing.T) {
	for _, selector := range []struct {
		name string
		rule map[string]any
	}{
		{"process", map[string]any{"process": "game.exe", "path": "auto"}},
		{"game_port", map[string]any{"game_port": 24900, "path": "auto"}},
	} {
		t.Run(selector.name, func(t *testing.T) {
			auto := degradeSwitchAuto(t)
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules":  []any{selector.rule},
				}}
				st.Data["routing_active"] = "p"
				st.Data["xray_routes"] = map[string]any{"play.example": "proxy"}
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
				if r.Target == "play.example" {
					found = true
					if !r.Raw || r.Path != "proxy" || !r.RequiresVPN || r.FallbackDirect {
						t.Fatalf("promoted raw route=%+v want Raw proxy RequiresVPN", r)
					}
				}
			}
			if !found {
				t.Fatalf("missing promoted raw route: %+v", in.ProfileRoutes)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			a.SetMainOutboundDirect(true)
			if p, allowed, _ := a.PlanFlow(1, "play.example:443", false); p != "" || len(allowed) != 0 {
				t.Fatalf("PlanFlow selected %q/%v for VPN-only promoted raw route", p, allowed)
			}
		})
	}
}

func TestPOL160InactiveRulePolicyKeepsRawChildOrderRegression28(t *testing.T) {
	build := func(t *testing.T, withPolicy bool) (*Server, *config.Input, *AdaptiveSession) {
		t.Helper()
		auto := degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false})
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		rule := map[string]any{"domains": []any{"example.org"}, "path": "auto"}
		if withPolicy {
			rule["policy"] = map[string]any{"strategies": []any{"direct"}}
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = auto.ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{rule}}}
			st.Data["routing_active"] = "p"
			st.Data["xray_routes"] = map[string]any{"example.org": "direct", "bank.example.org": "proxy"}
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
		return s, in, a
	}
	withoutSrv, withoutIn, withoutA := build(t, false)
	_ = withoutSrv
	defer withoutA.Retire()
	withSrv, withIn, withA := build(t, true)
	_ = withSrv
	defer withA.Retire()
	orderChildFirst := func(in *config.Input) bool {
		child, parent := -1, -1
		for i, r := range in.ProfileRoutes {
			if r.Target == "bank.example.org" {
				child = i
				if r.RawBlocked || r.RequiresVPN || r.FallbackDirect {
					t.Fatalf("inactive policy affected raw child=%+v", r)
				}
			}
			if r.Target == "example.org" && r.Raw {
				parent = i
			}
		}
		return child >= 0 && parent >= 0 && child < parent
	}
	if !orderChildFirst(withoutIn) || !orderChildFirst(withIn) {
		t.Fatalf("raw child order differs: without=%+v with=%+v", withoutIn.ProfileRoutes, withIn.ProfileRoutes)
	}
	for name, a := range map[string]*AdaptiveSession{"without": withoutA, "with": withA} {
		if p, _, _ := a.PlanFlow(1, "bank.example.org:443", false); p != "proxy" {
			t.Fatalf("%s inactive policy PlanFlow=%q want proxy", name, p)
		}
	}
}

func TestPOL162ExplicitRawProxyNeverGetsFallbackDirectRegression28(t *testing.T) {
	auto := degradeSwitchAuto(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules":  []any{map[string]any{"domains": []any{"corp.example"}, "path": "auto"}},
		}}
		st.Data["routing_active"] = "p"
		st.Data["xray_routes"] = map[string]any{"corp.example": "proxy"}
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range in.ProfileRoutes {
		if r.Target == "corp.example" && r.Raw {
			if r.FallbackDirect {
				t.Fatalf("explicit raw proxy inherited FallbackDirect: %+v", r)
			}
			if !r.RequiresVPN {
				t.Fatalf("explicit raw proxy lacks RequiresVPN: %+v", r)
			}
		}
	}
}

func TestPOL161ExplainUsesSelectedNamedOutboundCapabilityRegression28(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"rules": []any{map[string]any{"domains": []any{"bank.example"}, "path": "vpn", "server": "B"}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"host": "bank.example", "port": json.Number("443"), "transport": "tcp"}
	s.publishExecutorOutboundCapabilities(false, map[string]bool{"B": true})
	out, perr := s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "" || out["reason"] != "proxy_forbidden" {
		t.Fatalf("direct-only secondary explain=%v want proxy_forbidden", out)
	}
	s.publishExecutorOutboundCapabilities(true, map[string]bool{"B": false})
	out, perr = s.dispatch("reachability.explain", params)
	if perr != nil {
		t.Fatal(perr)
	}
	if out["route"] != "proxy" || out["reason"] != "policy_forced" {
		t.Fatalf("real VPN secondary explain=%v want proxy/policy_forced", out)
	}
}
