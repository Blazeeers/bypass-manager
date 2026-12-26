package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func TestEquivalentHostBlockUnderMandatoryProxy(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct{ ip, suffix, network, neighbor string }{
			{"192.0.2.7", "/32", "192.0.2.0/24", "192.0.2.8"},
			{"2001:db8::7", "/128", "2001:db8::/64", "2001:db8::8"},
		} {
			for _, block := range []string{tc.ip, tc.ip + tc.suffix} {
				other := tc.ip
				if block == tc.ip {
					other += tc.suffix
				}
				for _, order := range []string{"block-first", "auto-first"} {
					t.Run(engine+"/"+block+"/"+order, func(t *testing.T) {
						policy := &routing.ProfilePolicy{Strategies: []string{"direct", "vpn"}}
						rules := []routing.ProfileRule{
							{Domains: []string{block}, Path: "block"},
							{Domains: []string{other}, Path: "auto", Policy: policy},
							{Domains: []string{tc.network}, Path: "auto", Policy: policy},
						}
						if order == "auto-first" {
							rules[0], rules[1] = rules[1], rules[0]
						}
						sel := routing.Selection{Policy: policy, Rules: rules}
						in := &config.Input{
							ProfileRoutes:  sel.CompileWithOptions(routing.Layers{}, false, false, routing.CompileOptions{SelectPath: true}),
							ProfileOrdered: true,
							RoutingMode:    "blocked",
							DiscordVia:     "zapret",
							DroutePort:     config.DefaultDroutePort,
							XrayStatsPort:  config.DefaultXrayStatsPort,
						}
						node := testNode()
						node.Engine = engine
						if engine == "sing-box" {
							node.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
						}
						node.Policy = &component.Policy{Rules: []component.TrafficRule{
							{Match: "cidr", Value: tc.network, Route: routes.RouteProxy, Priority: 10},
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
						if got := effectiveFirstIPOutbound(cfg, engine, tc.ip); got != "block" {
							t.Errorf("%s: got %q, want block", tc.ip, got)
						}
						if got := effectiveFirstIPOutbound(cfg, engine, tc.neighbor); got != "proxy" {
							t.Errorf("%s: got %q, want proxy", tc.neighbor, got)
						}
					})
				}
			}
		}
	}
}
