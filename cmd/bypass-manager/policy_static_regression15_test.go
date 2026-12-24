package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL125XrayReadinessScopedFromClientProfileRegression15(t *testing.T) {
	dir := t.TempDir()
	node := testNode()
	node.Probe = "https://speed.cloudflare.com/__down?bytes=262144"
	in := &config.Input{
		ProfileRoutes:  []config.ProfileRoute{{Target: "speed.cloudflare.com", Path: "block", Auto: true}},
		ProfileOrdered: true,
		RoutingMode:    "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	clientTag := ""
	probeScoped := false
	for _, rule := range rules {
		source, _ := rule["sourceIP"].([]string)
		dedicated := len(source) == 1 && source[0] == "127.0.0.2/32"
		domains, _ := rule["domain"].([]string)
		matchesHost := false
		for _, d := range domains {
			if d == "domain:speed.cloudflare.com" || d == "full:speed.cloudflare.com" {
				matchesHost = true
			}
		}
		if matchesHost && !dedicated && clientTag == "" {
			clientTag, _ = rule["outboundTag"].(string)
		}
		if matchesHost && dedicated && rule["outboundTag"] == "proxy" {
			probeScoped = true
		}
	}
	if clientTag != "block" {
		t.Fatalf("client speed.cloudflare.com first outbound=%q want block rules=%+v", clientTag, rules)
	}
	if !probeScoped {
		t.Fatalf("missing dedicated readiness probe exception rules=%+v", rules)
	}
}

func TestPOL128FullTunnelFinalBlockBothEnginesRegression15(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			in := &config.Input{
				FinalBlock:    true,
				RoutingMode:   "blocked",
				DiscordVia:    "zapret",
				DroutePort:    config.DefaultDroutePort,
				XrayStatsPort: config.DefaultXrayStatsPort,
			}
			got, err := engineConfigFromDir(t.TempDir(), node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := got.(map[string]any)
			if engine == "xray" {
				if err := prepareXrayRuntime(cfg, t.TempDir(), node, 10810); err != nil {
					t.Fatal(err)
				}
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				blockIdx, builtinIdx := -1, -1
				for i, rule := range rules {
					if rule["outboundTag"] == "block" && rule["type"] == "field" && rule["network"] == "tcp,udp" && len(rule) == 3 && blockIdx < 0 {
						blockIdx = i
					}
					if domains, _ := rule["domain"].([]string); len(domains) == 1 && domains[0] == "domain:speed.cloudflare.com" && builtinIdx < 0 {
						builtinIdx = i
					}
				}
				if blockIdx < 0 || builtinIdx < 0 || blockIdx > builtinIdx {
					t.Fatalf("terminal block=%d builtin verify=%d rules=%+v", blockIdx, builtinIdx, rules)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if route["final"] != "block" {
					t.Fatalf("sing final=%v want block", route["final"])
				}
				blockOutbound := false
				for _, raw := range cfg["outbounds"].([]any) {
					if ob, ok := raw.(map[string]any); ok && ob["type"] == "block" && ob["tag"] == "block" {
						blockOutbound = true
					}
				}
				if !blockOutbound {
					t.Fatalf("sing missing block outbound: %+v", cfg["outbounds"])
				}
			}
		})
	}
}
