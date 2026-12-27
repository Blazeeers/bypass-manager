package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL109RawSuffixOrderAndProtectedRulesBothEnginesRegression13(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, pair := range []struct {
			parent, child string
		}{
			{"example.org", "bank.example.org"},
			{"a.example", "b.a.example"},
		} {
			t.Run(engine+"/"+pair.parent, func(t *testing.T) {
				in := &config.Input{
					ProfileOrdered: true,
					UserRoutes: map[string]any{
						pair.parent:        "direct",
						pair.child:         "proxy",
						"api.telegram.org": "direct",
						config.VerifyHost:  "direct",
					},
					RoutingMode: "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, engine, t.TempDir(), in)
				if got := firstRuleTag(cfg, engine, pair.child); got != "proxy" {
					t.Fatalf("%s child %s=%q want proxy", engine, pair.child, got)
				}
				if got := firstRuleTag(cfg, engine, pair.parent); got != "direct" {
					t.Fatalf("%s parent %s=%q want direct", engine, pair.parent, got)
				}
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					apiIdx, verifyIdx, rawIdx := -1, -1, -1
					for i, rule := range rules {
						raw, _ := json.Marshal(rule)
						line := string(raw)
						if apiIdx < 0 && strings.Contains(line, "api.telegram.org") && strings.Contains(line, `"outboundTag":"proxy"`) {
							apiIdx = i
						}
						if verifyIdx < 0 && strings.Contains(line, config.VerifyHost) && strings.Contains(line, `"outboundTag":"proxy"`) {
							verifyIdx = i
						}
						if rawIdx < 0 && strings.Contains(line, "domain:"+pair.parent) && strings.Contains(line, `"outboundTag":"direct"`) {
							rawIdx = i
						}
					}
					if apiIdx < 0 || verifyIdx < 0 || rawIdx < 0 || apiIdx > rawIdx || verifyIdx > rawIdx {
						t.Fatalf("protected rules not ahead raw: api=%d verify=%d raw=%d rules=%+v", apiIdx, verifyIdx, rawIdx, rules)
					}
				}
			})
		}
	}
}
