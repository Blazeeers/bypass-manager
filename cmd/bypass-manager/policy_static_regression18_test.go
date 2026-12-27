package main

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func TestPOL143GeositeOnlyNativeBlockWinsRegression31(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := testNode()
	node.Policy = &component.Policy{Rules: []component.TrafficRule{
		{Match: "exact", Value: "yt.be", Route: routes.RouteBlock, Priority: 10},
		{Match: "exact", Value: "bank.example", Route: routes.RouteDirect, Priority: 10},
	}}
	in := &config.Input{
		AdaptiveAll: true, StreamViaProxy: true,
		RoutingMode: "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
		t.Fatal(err)
	}
	activeNative, err := nativePolicyRulesFromNode(node, 10810)
	if err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	rules = insertAdaptiveCatchAll(rules, "xray", true, activeNative, false)
	if got := xrayRequestOutbound(rules, "yt.be", "127.0.0.1"); got != "block" {
		t.Fatalf("geosite-only native block member first outbound=%q want block rules=%+v", got, rules)
	}
	if got := xrayRequestOutbound(rules, "www.youtube.com", "127.0.0.1"); got != "proxy" {
		t.Fatalf("unrelated forced proxy member first outbound=%q want proxy rules=%+v", got, rules)
	}
	if got := xrayRequestOutbound(rules, "unknown.invalid", "127.0.0.1"); got != "adaptive" {
		t.Fatalf("unrelated relay traffic first outbound=%q want adaptive rules=%+v", got, rules)
	}
	if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.1"); got != "adaptive" {
		t.Fatalf("unrelated native direct first outbound=%q want adaptive rules=%+v", got, rules)
	}

	t.Run("native-exception-before-lower-block", func(t *testing.T) {
		node := testNode()
		node.Policy = &component.Policy{Rules: []component.TrafficRule{
			{Match: "exact", Value: "allowed.youtube.com", Route: routes.RouteDirect, Priority: 10},
			{Match: "suffix", Value: "youtube.com", Route: routes.RouteBlock, Priority: 5},
		}}
		raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
		if err != nil {
			t.Fatal(err)
		}
		cfg := raw.(map[string]any)
		if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
			t.Fatal(err)
		}
		activeNative, err := nativePolicyRulesFromNode(node, 10810)
		if err != nil {
			t.Fatal(err)
		}
		rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
		rules = insertAdaptiveCatchAll(rules, "xray", true, activeNative, false)
		if got := xrayRequestOutbound(rules, "allowed.youtube.com", "127.0.0.1"); got == "block" || got == "" {
			t.Fatalf("native exception first outbound=%q want permitted preference rules=%+v", got, rules)
		}
		if got := xrayRequestOutbound(rules, "other.youtube.com", "127.0.0.1"); got != "block" {
			t.Fatalf("native lower block sibling first outbound=%q want block rules=%+v", got, rules)
		}
	})

	t.Run("combined-geosite-native-direct-suffix-block", func(t *testing.T) {
		node := testNode()
		node.Policy = &component.Policy{Rules: []component.TrafficRule{
			{Match: "exact", Value: "bank.example", Route: routes.RouteDirect, Priority: 10},
			{Match: "suffix", Value: "example", Route: routes.RouteBlock, Priority: 5},
		}}
		raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
		if err != nil {
			t.Fatal(err)
		}
		cfg := raw.(map[string]any)
		if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
			t.Fatal(err)
		}
		activeNative, err := nativePolicyRulesFromNode(node, 10810)
		if err != nil {
			t.Fatal(err)
		}
		rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
		rules = insertAdaptiveCatchAll(rules, "xray", true, activeNative, false)
		if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.1"); got != "adaptive" {
			t.Fatalf("guarded native exception first outbound=%q want adaptive rules=%+v", got, rules)
		}
		if got := xrayRequestOutbound(rules, "other.example", "127.0.0.1"); got != "block" {
			t.Fatalf("native suffix block first outbound=%q want block rules=%+v", got, rules)
		}
		if got := xrayRequestOutbound(rules, "unrelated.invalid", "127.0.0.1"); got != "adaptive" {
			t.Fatalf("unrelated traffic first outbound=%q want adaptive rules=%+v", got, rules)
		}
		// The projected guard itself must not carry a literal native direct/proxy action.
		guardFound := false
		for _, rule := range rules {
			if got := xrayRequestOutbound([]map[string]any{rule}, "bank.example", "127.0.0.1"); got != "adaptive" {
				continue
			}
			domains, _ := rule["domain"].([]string)
			if len(domains) > 0 {
				for _, d := range domains {
					if d == "full:bank.example" {
						guardFound = true
					}
				}
			}
		}
		if !guardFound {
			t.Fatalf("no adaptive guard projected for native exception rules=%+v", rules)
		}
	})
}

func TestPOL162MixedPolicyExplicitRawProxyBlocksChildBothEnginesRegression31(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine+"/direct-main", func(t *testing.T) {
			policy := &routing.ProfilePolicy{Strategies: []string{"vpn", "direct"}}
			sel := routing.Selection{
				Policy: policy,
				Rules: []routing.ProfileRule{{
					Domains: []string{"bank.example.org"}, Path: "auto", Policy: policy,
				}},
			}
			compiled := sel.CompileWithOptions(routing.Layers{
				User: map[string]routing.Path{"example.org": routing.PathProxy},
			}, false, false, routing.CompileOptions{Dynamic: true, SelectPath: true})
			var child *config.ProfileRoute
			for i := range compiled {
				if compiled[i].Target == "bank.example.org" {
					child = &compiled[i]
					break
				}
			}
			if child == nil || !child.RequiresVPN || child.FallbackDirect {
				t.Fatalf("mixed-policy child=%+v want RequiresVPN without FallbackDirect", child)
			}
			in := &config.Input{
				ProfileRoutes: append(append([]config.ProfileRoute(nil), compiled...),
					config.ProfileRoute{Target: "example.org", Path: "proxy", Raw: true}),
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			node := namedDirectOrVPNNode(engine, true)
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != "block" {
				t.Fatalf("%s mixed-policy child outbound=%q want block", engine, got)
			}
			if got := effectiveFirstOutbound(cfg, engine, "mail.example.org"); got != "proxy" {
				t.Fatalf("%s sibling outbound=%q want proxy", engine, got)
			}
		})

		t.Run(engine+"/real-vpn-named-exit", func(t *testing.T) {
			dir := t.TempDir()
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": namedDirectOrVPNNode(engine, false)})
			policy := &routing.ProfilePolicy{Strategies: []string{"vpn", "direct"}}
			sel := routing.Selection{
				Policy: policy,
				Rules: []routing.ProfileRule{{
					Domains: []string{"bank.example.org"}, Path: "auto", Policy: policy,
				}},
			}
			compiled := sel.CompileWithOptions(routing.Layers{
				User: map[string]routing.Path{"example.org": routing.PathProxy},
			}, false, false, routing.CompileOptions{
				Dynamic: true, SelectPath: true, UserServers: map[string]string{"example.org": "B"},
			})
			in := &config.Input{
				ProfileRoutes: append(append([]config.ProfileRoute(nil), compiled...),
					config.ProfileRoute{Target: "example.org", Path: "proxy", Server: "B", Raw: true}),
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			main := namedDirectOrVPNNode(engine, true)
			raw, err := engineConfigFromDir(dir, main, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				if err := prepareXrayRuntime(cfg, dir, main, 10810, in); err != nil {
					t.Fatal(err)
				}
			}
			for _, host := range []string{"bank.example.org", "mail.example.org"} {
				tag := effectiveFirstOutbound(cfg, engine, host)
				if tag == "" || tag == "block" || tag == "proxy" || tag == "direct" {
					t.Fatalf("%s real named host %s tag=%q want named exit", engine, host, tag)
				}
				if got := outboundServer(cfg, engine, tag); got != "b.invalid" {
					t.Fatalf("%s real named host %s server=%q want b.invalid", engine, host, got)
				}
			}
		})
	}
}

func TestPOL159ExistingProxyAllModeUnknownVPNPrivateGeodataRegression32(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := testNode()
	for _, tc := range []struct {
		name        string
		eligible    bool
		unknownVPN  bool
		wantPrivate bool
	}{
		{"eligible-vpn", true, true, true},
		{"eligible-nonvpn", true, false, false},
		{"ineligible", false, false, false},
		{"ineligible-vpn-flag", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &config.Input{
				RoutingMode: "all", DiscordVia: "zapret",
				UnknownPolicyEligible: tc.eligible, UnknownPolicyVPN: tc.unknownVPN,
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			if in.CaptureMode() != "existing_proxy" || in.FullTunnel() {
				t.Fatalf("precondition capture=%s full=%v want non-TUN existing_proxy", in.CaptureMode(), in.FullTunnel())
			}
			raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
				t.Fatal(err)
			}
			rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
			sawPrivateDomain, sawPrivateIP, sawRU := false, false, false
			for _, rule := range rules {
				if rule["outboundTag"] != "direct" {
					continue
				}
				if domains, ok := rule["domain"].([]string); ok {
					for _, d := range domains {
						switch d {
						case "geosite:private":
							sawPrivateDomain = true
						case "geosite:category-ru":
							sawRU = true
						}
					}
				}
				if ips, ok := rule["ip"].([]string); ok {
					for _, ip := range ips {
						switch ip {
						case "geoip:private":
							sawPrivateIP = true
						case "geoip:ru":
							sawRU = true
						}
					}
				}
			}
			if !sawPrivateDomain || !sawPrivateIP {
				t.Fatalf("private geodata missing domain=%v ip=%v rules=%+v", sawPrivateDomain, sawPrivateIP, rules)
			}
			if tc.wantPrivate && sawRU {
				t.Fatalf("VPN-enforcing unknown policy kept public RU direct geo rules: %+v", rules)
			}
			if !tc.wantPrivate && !sawRU {
				t.Fatalf("legacy/non-VPN control lost RU direct geo rules: %+v", rules)
			}
		})
	}
}

func TestPOL167StaticNativeSnapshotLifecycleBothEnginesRegression32(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := namedDirectOrVPNNode(engine, false)
			node.Policy = &component.Policy{Rules: []component.TrafficRule{
				{Match: "exact", Value: "blocked.example", Route: routes.RouteBlock, Priority: 10},
				{Match: "exact", Value: "api.example", Route: routes.RouteProxy, Priority: 9},
				{Match: "ip", Value: "203.0.113.7", Route: routes.RouteProxy, Priority: 8},
				{Match: "cidr", Value: "198.51.100.0/24", Route: routes.RouteBlock, Priority: 7},
			}}
			rules, err := nativePolicyRulesFromNode(node, 10810)
			if err != nil {
				t.Fatal(err)
			}
			if len(rules) != 4 {
				t.Fatalf("%s native extraction len=%d want 4 rules=%+v", engine, len(rules), rules)
			}
			if rules[0].Action != "block" || len(rules[0].ExactDomains) != 1 || rules[0].ExactDomains[0] != "blocked.example" {
				t.Fatalf("%s native block rule=%+v", engine, rules[0])
			}
			if rules[1].Action != "proxy" || len(rules[1].ExactDomains) != 1 || rules[1].ExactDomains[0] != "api.example" {
				t.Fatalf("%s native proxy rule=%+v", engine, rules[1])
			}
			if rules[2].Action != "proxy" || len(rules[2].Prefixes) != 1 ||
				!rules[2].Prefixes[0].Contains(netip.MustParseAddr("203.0.113.7")) {
				t.Fatalf("%s native proxy prefix=%+v", engine, rules[2])
			}
			if rules[3].Action != "block" || len(rules[3].Prefixes) != 1 ||
				!rules[3].Prefixes[0].Contains(netip.MustParseAddr("198.51.100.9")) {
				t.Fatalf("%s native block prefix=%+v", engine, rules[3])
			}

			run, _ := newFakeExternalRun(100, false)
			run.engine = engine
			run.nativePolicyRules = rules
			s := &externalSession{
				run:      run,
				finished: make(chan struct{}),
				state: daemon.ExecutorStatus{
					Generation: 1, Engine: engine, MainOutboundKnown: true,
					NativePolicyRules: rules, Running: true, Path: "verified",
				},
			}
			if st := s.health(); len(st.NativePolicyRules) != 4 || st.NativePolicyRules[0].ExactDomains[0] != "blocked.example" {
				t.Fatalf("%s initial health native rules=%+v", engine, st.NativePolicyRules)
			}

			rules2 := []daemon.NativePolicyRule{{Action: "block", ExactDomains: []string{"reload.example"}}}
			run2, _ := newFakeExternalRun(101, false)
			run2.engine = engine
			run2.nativePolicyRules = rules2
			s.installRun(run2)
			st := s.health()
			if len(st.NativePolicyRules) != 1 || st.NativePolicyRules[0].ExactDomains[0] != "reload.example" {
				t.Fatalf("%s reloaded native rules=%+v want reload.example", engine, st.NativePolicyRules)
			}

			ctx, cancel := context.WithCancel(context.Background())
			s.watchCtx = ctx
			s.watchCancel = cancel
			go func() {
				defer close(s.finished)
				s.watch(true, func(string, time.Duration) {})
			}()
			time.Sleep(20 * time.Millisecond)
			cancel()
			select {
			case <-s.finished:
			case <-time.After(2 * time.Second):
				t.Fatal("external watch did not stop")
			}
			st = s.health()
			if st.Running || len(st.NativePolicyRules) != 0 {
				t.Fatalf("%s stopped session kept native rules running=%v rules=%+v", engine, st.Running, st.NativePolicyRules)
			}
		})
	}
}
