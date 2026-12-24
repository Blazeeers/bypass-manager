package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func TestPolicyStaticNodeAndTGWSDoNotSubstituteProxy(t *testing.T) {
	cases := []struct {
		name       string
		strategies []string
		wantXray   string
		wantSing   string
	}{
		{"node-only", []string{"node:missing"}, "block", "reject"},
		{"tgws-only", []string{"tgws"}, "block", "reject"},
		{"tgws-vpn", []string{"tgws", "vpn"}, "proxy", "reject"},
	}
	for _, tc := range cases {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				sel := routing.Selection{
					Policy: &routing.ProfilePolicy{Strategies: tc.strategies},
					Rules:  []routing.ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}},
				}
				in := &config.Input{
					ProfileRoutes: sel.Compile(routing.Layers{}, false, false),
					RoutingMode:   "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				node := testNode()
				if engine == "sing-box" {
					node.Engine = "sing-box"
					node.Outbound = json.RawMessage(`{"type":"direct"}`)
				}
				got, err := engineConfigFromDir("", node, "alias", 10810, in)
				if err != nil {
					t.Fatal(err)
				}
				cfg := got.(map[string]any)
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					found := false
					for _, rule := range rules {
						raw, _ := json.Marshal(rule)
						if containsBytes(raw, []byte("auto.example")) {
							found = true
							if rule["outboundTag"] != tc.wantXray {
								t.Fatalf("xray outboundTag=%v want %s rule=%s", rule["outboundTag"], tc.wantXray, raw)
							}
						}
					}
					if !found {
						t.Fatalf("xray rule not found: %v", rules)
					}
				} else {
					rules := cfg["route"].(map[string]any)["rules"].([]map[string]any)
					found := false
					for _, rule := range rules {
						raw, _ := json.Marshal(rule)
						if containsBytes(raw, []byte("auto.example")) {
							found = true
							action, _ := rule["action"].(string)
							out, _ := rule["outbound"].(string)
							if (tc.wantSing == "reject" && action != "reject") || (tc.wantSing == "proxy" && out != "proxy") {
								t.Fatalf("sing rule=%s want %s", raw, tc.wantSing)
							}
						}
					}
					if !found {
						t.Fatalf("sing rule not found: %v", rules)
					}
				}
			})
		}
	}
}

func containsBytes(b, sub []byte) bool {
	return len(sub) == 0 || (len(b) >= len(sub) && indexBytes(b, sub) >= 0)
}

func indexBytes(b, sub []byte) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		ok := true
		for j := range sub {
			if b[i+j] != sub[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}
