package main

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func TestPR10Alias(t *testing.T) {
	for _, dual := range []bool{false, true} {
		p := &routing.ProfilePolicy{Strategies: []string{"direct", "vpn"}}
		sel := routing.Selection{Policy: p, Rules: []routing.ProfileRule{{Domains: []string{"192.0.2.7"}, Path: "direct"}}}
		if dual {
			sel.Rules = append(sel.Rules, routing.ProfileRule{Domains: []string{"demo.example", "192.0.2.7/32"}, Path: "auto", Policy: p})
		}
		in := &config.Input{ProfileRoutes: sel.CompileWithOptions(routing.Layers{}, false, false, routing.CompileOptions{SelectPath: true}), ProfileOrdered: true, RoutingMode: "blocked", DiscordVia: "zapret", DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort}
		node := testNode()
		node.Engine = "xray"
		node.Policy = &component.Policy{Rules: []component.TrafficRule{{Match: "cidr", Value: "192.0.2.7/32", Route: routes.RouteProxy, Priority: 10}}}
		dir := t.TempDir()
		raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
		if err != nil {
			t.Fatal(err)
		}
		cfg := raw.(map[string]any)
		if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
			t.Fatal(err)
		}
		if got := effectiveFirstIPOutbound(cfg, "xray", "192.0.2.7"); got != "block" {
			t.Errorf("dual=%v got %s want block", dual, got)
		}
	}
}

func TestXrayFallbackFlagsKeepDuplicateOrder(t *testing.T) {
	const ip = "192.0.2.7"
	in := &config.Input{ProfileOrdered: true, ProfileRoutes: []config.ProfileRoute{
		{Target: ip, Path: "direct", Auto: true, PolicyVPNFallback: true},
		{Target: ip, Path: "direct"},
	}}
	node := testNode()
	node.Engine = "xray"
	direct := map[string]any{"ip": []string{ip}, "outboundTag": "direct"}
	probe := map[string]any{"ip": []string{ip}, "outboundTag": "proxy"}
	flags := xrayFallbackFlags(t.TempDir(), node, in, []map[string]any{direct, probe, direct, direct})
	if len(flags) != 4 || flags[0] || flags[1] || !flags[2] || flags[3] {
		t.Fatalf("fallback flags = %v, want [false false true false]", flags)
	}
}
