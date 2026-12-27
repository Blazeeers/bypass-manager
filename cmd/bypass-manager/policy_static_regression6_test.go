package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL64EngineOrderFixedSelectorsBeforeRawDomains(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			for _, selector := range []string{"game", "process"} {
				t.Run(selector, func(t *testing.T) {
					node := testNode()
					node.Engine = engine
					if engine == "sing-box" {
						node.Outbound = json.RawMessage(`{"type":"direct"}`)
					}
					routes := []config.ProfileRoute{
						{Target: "play.example", Path: "direct", Raw: true},
					}
					if selector == "game" {
						routes = append(routes, config.ProfileRoute{GamePort: 24900, Path: "proxy"})
					} else {
						routes = append(routes, config.ProfileRoute{Process: "game.exe", Path: "proxy"})
					}
					config.OrderProfile(routes)
					in := &config.Input{
						ProfileRoutes: routes,
						RoutingMode:   "blocked", DiscordVia: "zapret",
						DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
					}
					got, err := engineConfig(node, "A", 10810, in)
					if err != nil {
						t.Fatal(err)
					}
					cfg := got.(map[string]any)
					var rules []map[string]any
					if engine == "xray" {
						rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					} else {
						rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
					}
					fixedIdx, rawIdx := -1, -1
					needle := "game-24900"
					if selector == "process" {
						needle = "game.exe"
					}
					for i, rule := range rules {
						raw, _ := json.Marshal(rule)
						s := string(raw)
						if fixedIdx < 0 && strings.Contains(s, needle) {
							fixedIdx = i
						}
						if rawIdx < 0 && strings.Contains(s, "play.example") {
							rawIdx = i
						}
					}
					if fixedIdx < 0 || rawIdx < 0 || fixedIdx > rawIdx {
						t.Fatalf("%s/%s fixed=%d raw=%d rules=%v", engine, selector, fixedIdx, rawIdx, rules)
					}
				})
			}
		})
	}
}
