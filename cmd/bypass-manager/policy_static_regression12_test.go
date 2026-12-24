package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL105InheritedGameProcessRawRestrictionBothEnginesRegression12(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, selector := range []string{"game", "process"} {
			t.Run(engine+"/"+selector, func(t *testing.T) {
				selectorRoute := config.ProfileRoute{Path: "direct", Auto: true}
				if selector == "game" {
					selectorRoute.GamePort = 24900
				} else {
					selectorRoute.Process = "game.exe"
				}
				routes := []config.ProfileRoute{
					{Target: "play.example", Path: "proxy", Raw: true},
					selectorRoute,
				}
				in := &config.Input{
					ProfileRoutes:  routes,
					ProfileOrdered: true,
					UserRoutes:     map[string]any{"play.example": "proxy"},
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"direct"}`)
				}
				got, err := engineConfigFromDir("", node, "A", 10810, in)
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
				rawIdx, selectorIdx := -1, -1
				for i, r := range rules {
					raw, _ := json.Marshal(r)
					line := string(raw)
					if rawIdx < 0 && strings.Contains(line, "play.example") && strings.Contains(line, `"proxy"`) {
						rawIdx = i
					}
					if selectorIdx < 0 {
						if selector == "game" && strings.Contains(line, "game-24900") {
							selectorIdx = i
						}
						if selector == "process" && strings.Contains(line, "game.exe") {
							selectorIdx = i
						}
					}
				}
				if rawIdx < 0 || selectorIdx < 0 || rawIdx > selectorIdx {
					t.Fatalf("%s/%s raw=%d selector=%d rules=%+v", engine, selector, rawIdx, selectorIdx, rules)
				}
			})
		}
	}
}
