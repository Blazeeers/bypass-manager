package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func TestPOL179StaticPolicyVPNFallbackUnderNativeProxyRegression36(t *testing.T) {
	t.Run("nested-specialized-intersections", testPOL179NestedNativeIntersections)
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name        string
			strategies  []string
			zapret      bool
			fallbackOff bool
			mainDirect  bool
			wantBank    string
			wantSibling string
		}{
			{"direct-vpn", []string{"direct", "vpn"}, false, false, false, "proxy", "direct"},
			{"zapret-vpn", []string{"zapret", "vpn"}, true, false, false, "proxy", "direct"},
			{"no-fallback", []string{"direct", "vpn"}, false, true, false, "block", "direct"},
			{"direct-only-main", []string{"direct", "vpn"}, false, false, true, "block", "direct"},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				policy := &routing.ProfilePolicy{Strategies: tc.strategies}
				sel := routing.Selection{
					Policy: policy,
					Rules: []routing.ProfileRule{
						{Domains: []string{"bank.example", "sibling.example", "nativeblock.example"}, Path: "auto", Policy: policy},
						{Domains: []string{"fixed.example"}, Path: "direct"},
						{Domains: []string{"blocked.example"}, Path: "block"},
					},
				}
				compiled := sel.CompileWithOptions(routing.Layers{}, tc.zapret, false, routing.CompileOptions{
					SelectPath: true, Dynamic: false, FallbackDisabled: tc.fallbackOff,
					PolicyZapretAvailable: &tc.zapret,
				})
				for _, r := range compiled {
					if r.Target == "bank.example" && (r.Path != "direct" || r.PolicyVPNFallback == tc.fallbackOff) {
						t.Fatalf("compiled bank route=%+v want direct with PolicyVPNFallback=%v", r, !tc.fallbackOff)
					}
				}
				in := &config.Input{
					ProfileRoutes:  compiled,
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					if tc.mainDirect {
						node.Outbound = json.RawMessage(`{"type":"direct"}`)
					} else {
						node.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
					}
				} else if tc.mainDirect {
					node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
				}
				node.Policy = &component.Policy{Rules: []component.TrafficRule{
					{Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10},
					{Match: "exact", Value: "fixed.example", Route: routes.RouteProxy, Priority: 10},
					{Match: "exact", Value: "blocked.example", Route: routes.RouteBlock, Priority: 10},
					{Match: "exact", Value: "nativeblock.example", Route: routes.RouteBlock, Priority: 10},
				}}
				dir := t.TempDir()
				raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
				if err != nil {
					t.Fatal(err)
				}
				cfg := raw.(map[string]any)
				if engine == "xray" {
					if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
						t.Fatal(err)
					}
				}
				if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != tc.wantBank {
					t.Fatalf("%s/%s bank outbound=%q want %s rules=%+v", engine, tc.name, got, tc.wantBank, cfg)
				}
				if got := effectiveFirstOutbound(cfg, engine, "sibling.example"); got != tc.wantSibling {
					t.Fatalf("%s/%s sibling outbound=%q want %s", engine, tc.name, got, tc.wantSibling)
				}
				for _, host := range []string{"fixed.example", "blocked.example", "nativeblock.example"} {
					if got := effectiveFirstOutbound(cfg, engine, host); got != "block" {
						t.Fatalf("%s/%s %s outbound=%q want block", engine, tc.name, host, got)
					}
				}
				engineJSON, jerr := json.Marshal(cfg)
				if jerr != nil {
					t.Fatal(jerr)
				}
				if strings.Contains(string(engineJSON), "PolicyVPNFallback") || strings.Contains(string(engineJSON), "policy_vpn_fallback") {
					t.Fatalf("%s/%s serialized private route metadata: %s", engine, tc.name, engineJSON)
				}
				inputJSON, jerr := json.Marshal(in)
				if jerr != nil {
					t.Fatal(jerr)
				}
				if strings.Contains(string(inputJSON), "PolicyVPNFallback") || strings.Contains(string(inputJSON), "policy_vpn_fallback") {
					t.Fatalf("%s/%s serialized private compile metadata in input JSON: %s", engine, tc.name, inputJSON)
				}
			})
		}
	}
}

func TestPOL179ProcessGamePolicyRoutePreservedRegression36(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name string
			rule routing.ProfileRule
		}{
			{"process", routing.ProfileRule{Process: "game.exe", Path: "auto", Policy: &routing.ProfilePolicy{Strategies: []string{"direct", "vpn"}}}},
			{"gameport", routing.ProfileRule{GamePort: 24900, Path: "auto", Policy: &routing.ProfilePolicy{Strategies: []string{"direct", "vpn"}}}},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				sel := routing.Selection{Rules: []routing.ProfileRule{tc.rule}}
				compiled := sel.CompileWithOptions(routing.Layers{}, false, false, routing.CompileOptions{SelectPath: true, Dynamic: false})
				if len(compiled) != 1 || compiled[0].Path != "direct" || compiled[0].PolicyVPNFallback {
					t.Fatalf("compiled selector routes=%+v want one direct route without VPN fallback metadata", compiled)
				}
				in := &config.Input{
					ProfileRoutes:  compiled,
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
				}
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10,
				}}}
				dir := t.TempDir()
				raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
				if err != nil {
					t.Fatal(err)
				}
				cfg := raw.(map[string]any)
				if engine == "xray" {
					if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
						t.Fatal(err)
					}
				}
				if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != "block" {
					t.Fatalf("%s/%s process/game direct route bypassed native proxy: %q", engine, tc.name, got)
				}
			})
		}
	}
}

func testPOL179NestedNativeIntersections(t *testing.T) {
	cases := []struct {
		name        string
		strategies  []string
		zapret      bool
		fallbackOff bool
		mainDirect  bool
		allowed     bool
	}{
		{name: "direct-vpn", strategies: []string{"direct", "vpn"}, allowed: true},
		{name: "zapret-vpn", strategies: []string{"zapret", "vpn"}, zapret: true, allowed: true},
		{name: "no-fallback", strategies: []string{"direct", "vpn"}, fallbackOff: true},
		{name: "direct-only-main", strategies: []string{"direct", "vpn"}, mainDirect: true},
	}
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range cases {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				policy := &routing.ProfilePolicy{Strategies: tc.strategies}
				sel := routing.Selection{
					Policy: policy,
					Rules: []routing.ProfileRule{
						{Domains: []string{"example.org"}, Path: "auto", Policy: policy},
						{Domains: []string{"192.0.2.0/24"}, Path: "auto", Policy: policy},
					},
				}
				compiled := sel.CompileWithOptions(routing.Layers{}, tc.zapret, false, routing.CompileOptions{
					SelectPath: true, Dynamic: false, FallbackDisabled: tc.fallbackOff,
					PolicyZapretAvailable: &tc.zapret,
				})
				in := &config.Input{
					ProfileRoutes:  compiled,
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				baseNode := testNode()
				baseNode.Engine = engine
				if engine == "sing-box" {
					if tc.mainDirect {
						baseNode.Outbound = json.RawMessage(`{"type":"direct"}`)
					} else {
						baseNode.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
					}
				} else if tc.mainDirect {
					baseNode.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
				}
				build := func(rules ...component.TrafficRule) map[string]any {
					node := baseNode
					node.Policy = &component.Policy{Rules: rules}
					dir := t.TempDir()
					raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
					if err != nil {
						t.Fatal(err)
					}
					cfg := raw.(map[string]any)
					if engine == "xray" {
						if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
							t.Fatal(err)
						}
					}
					return cfg
				}
				restricted := func() string {
					if tc.allowed {
						return "proxy"
					}
					return "block"
				}
				narrow := build(
					component.TrafficRule{Match: "exact", Value: "bank.example.org", Route: routes.RouteProxy, Priority: 10},
					component.TrafficRule{Match: "cidr", Value: "192.0.2.7/32", Route: routes.RouteProxy, Priority: 10},
				)
				if got := effectiveFirstOutbound(narrow, engine, "bank.example.org"); got != restricted() {
					t.Fatalf("%s/%s bank=%q want %s", engine, tc.name, got, restricted())
				}
				if got := effectiveFirstOutbound(narrow, engine, "www.example.org"); got != "direct" {
					t.Fatalf("%s/%s www=%q want direct", engine, tc.name, got)
				}
				if got := effectiveFirstIPOutbound(narrow, engine, "192.0.2.7"); got != restricted() {
					t.Fatalf("%s/%s 192.0.2.7=%q want %s", engine, tc.name, got, restricted())
				}
				if got := effectiveFirstIPOutbound(narrow, engine, "192.0.2.8"); got != "direct" {
					t.Fatalf("%s/%s 192.0.2.8=%q want direct", engine, tc.name, got)
				}

				priority := build(
					component.TrafficRule{Match: "cidr", Value: "192.0.2.1/32", Route: routes.RouteBlock, Priority: 20},
					component.TrafficRule{Match: "cidr", Value: "192.0.2.0/25", Route: routes.RouteProxy, Priority: 10},
				)
				if got := effectiveFirstIPOutbound(priority, engine, "192.0.2.1"); got != "block" {
					t.Fatalf("%s/%s 192.0.2.1=%q want block", engine, tc.name, got)
				}
				if got := effectiveFirstIPOutbound(priority, engine, "192.0.2.2"); got != restricted() {
					t.Fatalf("%s/%s 192.0.2.2=%q want %s", engine, tc.name, got, restricted())
				}
				if got := effectiveFirstIPOutbound(priority, engine, "192.0.2.200"); got != "direct" {
					t.Fatalf("%s/%s 192.0.2.200=%q want direct", engine, tc.name, got)
				}
			})
		}
	}
}
