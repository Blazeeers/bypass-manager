package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

func TestPOL116ChildBlocksBeatProtectedBuiltinsBothEnginesRegression30(t *testing.T) {
	hosts := []string{"child.api.telegram.org", "edge." + config.VerifyHost}
	for _, engine := range []string{"xray", "sing-box"} {
		for _, gameProxy := range []bool{false, true} {
			t.Run(engine+map[bool]string{false: "/droute-direct", true: "/droute-proxy"}[gameProxy], func(t *testing.T) {
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{
						{Target: "child.api.telegram.org", Path: "block"},
						{Target: "edge." + config.VerifyHost, Path: "block"},
					},
					ProfileOrdered: true,
					GameViaProxy:   gameProxy,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, engine, t.TempDir(), in)
				for _, host := range hosts {
					if got := effectiveFirstOutbound(cfg, engine, host); got != "block" {
						t.Fatalf("%s child %s first outbound=%q want block", engine, host, got)
					}
				}
				if engine != "xray" {
					return
				}
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				blockIdx, drouteIdx := -1, -1
				for i, rule := range rules {
					raw, _ := json.Marshal(rule)
					if blockIdx < 0 && containsBytes(raw, []byte("domain:child.api.telegram.org")) && containsBytes(raw, []byte(`"outboundTag":"block"`)) {
						blockIdx = i
					}
					if drouteIdx < 0 && containsBytes(raw, []byte(`"inboundTag":["droute"]`)) {
						drouteIdx = i
					}
				}
				if blockIdx < 0 || drouteIdx < 0 || blockIdx > drouteIdx {
					t.Fatalf("child block=%d droute=%d want block first rules=%+v", blockIdx, drouteIdx, rules)
				}
			})
		}
	}
	// Compatible raw direct children still stay below the protected built-ins.
	in := &config.Input{
		ProfileOrdered: true,
		UserRoutes: map[string]any{
			"child.api.telegram.org":    "direct",
			"edge." + config.VerifyHost: "direct",
		},
		RoutingMode: "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
	for _, host := range hosts {
		if got := effectiveFirstOutbound(cfg, "xray", host); got != "proxy" {
			t.Fatalf("raw direct child %s bypassed protected rule: %q", host, got)
		}
	}
}

func TestPOL143OpaqueGeoipStaysBehindNativeAndRelayRegression30(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := testNode()
	node.Policy = &component.Policy{Rules: []component.TrafficRule{{
		Match: "exact", Value: "native-block.example", Route: routes.RouteBlock, Priority: 10,
	}}}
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
	catchIdx, nativeIdx, geoIdx, forcedIdx := -1, -1, -1, -1
	for i, rule := range rules {
		if rule["outboundTag"] == "adaptive" && rule["network"] == "tcp,udp" && catchIdx < 0 {
			catchIdx = i
		}
		if nativeIdx < 0 && nativeRulePath(rule, "xray") == "block" {
			raw, _ := json.Marshal(rule)
			if containsBytes(raw, []byte("native-block.example")) {
				nativeIdx = i
			}
		}
		if ips, _ := rule["ip"].([]string); len(ips) > 0 {
			for _, ip := range ips {
				if ip == "geoip:telegram" && geoIdx < 0 {
					geoIdx = i
				}
			}
		}
		if domains, _ := rule["domain"].([]string); len(domains) > 0 && rule["outboundTag"] == "proxy" {
			for _, d := range domains {
				if d == "geosite:youtube" && forcedIdx < 0 {
					forcedIdx = i
				}
			}
		}
	}
	if catchIdx < 0 || nativeIdx < 0 || geoIdx < 0 || forcedIdx < 0 {
		t.Fatalf("indices forced=%d catch=%d native=%d geo=%d rules=%+v", forcedIdx, catchIdx, nativeIdx, geoIdx, rules)
	}
	if !(nativeIdx < forcedIdx && forcedIdx < catchIdx && nativeIdx < geoIdx) {
		t.Fatalf("order forced=%d catch=%d native=%d geo=%d want native<forced<catch and native<geo rules=%+v",
			forcedIdx, catchIdx, nativeIdx, geoIdx, rules)
	}
}

func TestPOL163ReadinessRespectsExplicitBlocksBothEnginesRegression30(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			node.Probe = "https://explicit.example/health"
			node.Probe2 = "https://sub.parent.example/health"
			node.DataProbe = "https://probe.native.example/health"
			node.Policy = &component.Policy{Rules: []component.TrafficRule{{
				Match: "suffix", Value: "native.example", Route: routes.RouteBlock, Priority: 10,
			}}}
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "explicit.example", Path: "block"},
					{Target: "parent.example", Path: "block"},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			probeOutbound := func(cfg map[string]any, host string) string {
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					return xrayRequestOutbound(rules, host, "127.0.0.2/32")
				}
				route := cfg["route"].(map[string]any)
				return singRequestOutbound(route["rules"].([]map[string]any), route["final"], host, "127.0.0.2/32")
			}
			for _, host := range []string{"explicit.example", "sub.parent.example", "probe.native.example"} {
				if got := probeOutbound(cfg, host); got != "block" {
					t.Fatalf("%s explicit-block readiness %s outbound=%q want block", engine, host, got)
				}
			}

			// Automatic policy exhaustion is not an explicit block: the
			// configured readiness exception stays available (POL125).
			nodeAuto := testNode()
			nodeAuto.Engine = engine
			if engine == "sing-box" {
				nodeAuto.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			nodeAuto.Probe = "https://exhausted.example/health"
			inAuto := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "exhausted.example", Path: "block", Auto: true, Policy: true},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfgAuto := buildPreparedEngineConfigRaw(t, nodeAuto, inAuto)
			if got := probeOutbound(cfgAuto, "exhausted.example"); got != "proxy" {
				t.Fatalf("%s automatic exhaustion readiness outbound=%q want proxy", engine, got)
			}
		})
	}
}

func namedDirectOrVPNNode(engine string, direct bool) component.Node {
	node := testNode()
	node.Engine = engine
	node.Probe = "https://b.invalid/probe"
	if direct {
		if engine == "sing-box" {
			node.Outbound = json.RawMessage(`{"type":"direct"}`)
		} else {
			node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
		}
		return node
	}
	if engine == "sing-box" {
		node.Outbound = json.RawMessage(`{"type":"socks","server":"b.invalid","server_port":1080}`)
	} else {
		node.Outbound = json.RawMessage(`{"protocol":"socks","settings":{"servers":[{"address":"b.invalid","port":1080}]}}`)
	}
	return node
}

func TestPOL162BroaderRawProxyProtectsNarrowAutoBothEnginesRegression30(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine+"/direct-main", func(t *testing.T) {
			node := namedDirectOrVPNNode(engine, true)
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "bank.example.org", Path: "proxy", Auto: true, Policy: true, RequiresVPN: true},
					{Target: "example.org", Path: "proxy", Raw: true},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != "block" {
				t.Fatalf("%s protected child outbound=%q want block", engine, got)
			}
			if got := effectiveFirstOutbound(cfg, engine, "mail.example.org"); got != "proxy" {
				t.Fatalf("%s sibling outbound=%q want proxy", engine, got)
			}
		})

		t.Run(engine+"/real-vpn-named-exit", func(t *testing.T) {
			dir := t.TempDir()
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": namedDirectOrVPNNode(engine, false)})
			main := namedDirectOrVPNNode(engine, true)
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "bank.example.org", Path: "proxy", Server: "B", Auto: true, Policy: true, RequiresVPN: true},
					{Target: "example.org", Path: "proxy", Server: "B", Raw: true},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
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
			siblingTag := effectiveFirstOutbound(cfg, engine, "mail.example.org")
			if siblingTag == "" || siblingTag == "block" || siblingTag == "proxy" || siblingTag == "direct" {
				t.Fatalf("%s named sibling tag=%q", engine, siblingTag)
			}
			for _, host := range []string{"bank.example.org", "mail.example.org"} {
				tag := effectiveFirstOutbound(cfg, engine, host)
				if tag == "" || tag == "block" || tag == "proxy" || tag == "direct" {
					t.Fatalf("%s real named host %s tag=%q", engine, host, tag)
				}
				if got := outboundServer(cfg, engine, tag); got != "b.invalid" {
					t.Fatalf("%s real named host %s server=%q want b.invalid", engine, host, got)
				}
			}
		})

		t.Run(engine+"/direct-vpn-named-exit", func(t *testing.T) {
			dir := t.TempDir()
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": namedDirectOrVPNNode(engine, true)})
			main := namedDirectOrVPNNode(engine, true)
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "bank.example.org", Path: "proxy", Server: "B", Auto: true, Policy: true, RequiresVPN: true},
					{Target: "example.org", Path: "proxy", Server: "B", Raw: true},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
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
			if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != "block" {
				t.Fatalf("%s direct-only named child outbound=%q want block", engine, got)
			}
			if tag := effectiveFirstOutbound(cfg, engine, "mail.example.org"); tag == "" || tag == "block" || tag == "proxy" || tag == "direct" {
				t.Fatalf("%s explicit raw named sibling=%q want named outbound", engine, tag)
			}
		})
	}
}
