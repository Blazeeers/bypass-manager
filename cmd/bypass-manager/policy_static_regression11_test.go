package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func writeNamedNodeFixture(t *testing.T, dir, engine string) {
	t.Helper()
	node := testNode()
	node.Engine = engine
	node.Outbound = json.RawMessage(`{"protocol":"socks","settings":{"servers":[{"address":"b.invalid","port":1080}]}}`)
	if engine == "sing-box" {
		node.Outbound = json.RawMessage(`{"type":"socks","server":"b.invalid","server_port":1080}`)
	}
	raw, err := json.Marshal(map[string]component.Node{"B": node})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func namedNodeConfig(t *testing.T, engine, dir string, in *config.Input) map[string]any {
	t.Helper()
	node := testNode()
	node.Engine = engine
	node.Outbound = json.RawMessage(`{"protocol":"socks","settings":{"servers":[{"address":"a.invalid","port":1080}]}}`)
	if engine == "sing-box" {
		node.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
	}
	got, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func firstRuleTag(cfg map[string]any, engine, host string) string {
	var rules []map[string]any
	if engine == "xray" {
		rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	} else {
		rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
	}
	for _, rule := range rules {
		if _, hasSource := rule["sourceIP"].([]string); hasSource {
			continue
		}
		if _, hasSource := rule["source_ip_cidr"].([]string); hasSource {
			continue
		}
		matched := false
		if domains, ok := rule["domain"].([]string); ok {
			for _, raw := range domains {
				d := strings.TrimPrefix(raw, "domain:")
				if host == d || strings.HasSuffix(host, "."+d) {
					matched = true
					break
				}
			}
		}
		if suffixes, ok := rule["domain_suffix"].([]string); ok {
			for _, raw := range suffixes {
				d := strings.TrimPrefix(strings.TrimPrefix(raw, "."), "domain:")
				if host == d || strings.HasSuffix(host, "."+d) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		if out, ok := rule["outboundTag"].(string); ok {
			return out
		}
		if out, ok := rule["outbound"].(string); ok {
			return out
		}
	}
	return ""
}

func outboundServer(cfg map[string]any, engine, tag string) string {
	if engine == "xray" {
		for _, ob := range cfg["outbounds"].([]map[string]any) {
			if ob["tag"] != tag {
				continue
			}
			settings, _ := ob["settings"].(map[string]any)
			servers, _ := settings["servers"].([]any)
			if len(servers) > 0 {
				if first, ok := servers[0].(map[string]any); ok {
					addr, _ := first["address"].(string)
					return addr
				}
			}
		}
		return ""
	}
	for _, raw := range cfg["outbounds"].([]any) {
		ob, _ := raw.(map[string]any)
		if ob == nil || ob["tag"] != tag {
			continue
		}
		addr, _ := ob["server"].(string)
		return addr
	}
	return ""
}

func TestPOL98NamedServerRawOverrideBothEnginesRegression11(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name       string
			rawDomain  string
			ruleDomain string
		}{
			{"exact", "corp.example.org", "corp.example.org"},
			{"parent", "corp.example.org", "secure.corp.example.org"},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeNamedNodeFixture(t, dir, engine)
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{
						{Target: tc.ruleDomain, Path: "proxy", Server: "B", Auto: true, Policy: true},
						{Target: tc.rawDomain, Path: "proxy", Server: "B", Raw: true},
					},
					UserRoutes:     map[string]any{tc.rawDomain: map[string]any{"route": "proxy", "server": "B"}},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, engine, dir, in)
				tag := firstRuleTag(cfg, engine, tc.ruleDomain)
				if tag == "" || tag == "proxy" || tag == "direct" {
					t.Fatalf("%s first rule tag=%q want named B outbound", engine, tag)
				}
				if got := outboundServer(cfg, engine, tag); got != "b.invalid" {
					t.Fatalf("%s first matching outbound tag=%q server=%q want b.invalid", engine, tag, got)
				}
			})
		}
	}
}

func TestPOL64GameAndProcessPolicyBeatsRawBothEnginesRegression11(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, selector := range []string{"game", "process"} {
			t.Run(engine+"/"+selector, func(t *testing.T) {
				rule := config.ProfileRoute{Path: "proxy", Auto: true, Policy: true}
				if selector == "game" {
					rule.GamePort = 24900
				} else {
					rule.Process = "game.exe"
				}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{rule},
					ProfileOrdered: true,
					UserRoutes:     map[string]any{"play.example": "direct"},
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
				selectorIdx, rawIdx := -1, -1
				for i, r := range rules {
					raw, _ := json.Marshal(r)
					line := string(raw)
					if selectorIdx < 0 {
						if selector == "game" && strings.Contains(line, "game-24900") {
							selectorIdx = i
						}
						if selector == "process" && strings.Contains(line, "game.exe") {
							selectorIdx = i
						}
					}
					if rawIdx < 0 && strings.Contains(line, "play.example") &&
						(strings.Contains(line, `"outboundTag":"direct"`) || strings.Contains(line, `"outbound":"direct"`)) {
						rawIdx = i
					}
				}
				if selectorIdx < 0 || rawIdx < 0 || selectorIdx > rawIdx {
					t.Fatalf("%s/%s selector=%d raw=%d rules=%+v", engine, selector, selectorIdx, rawIdx, rules)
				}
				ruleTag := firstRuleTagForSelector(cfg, engine, selector)
				if ruleTag != "proxy" {
					t.Fatalf("%s/%s selector outbound=%q want proxy", engine, selector, ruleTag)
				}
			})
		}
	}
}

func firstRuleTagForSelector(cfg map[string]any, engine, selector string) string {
	var rules []map[string]any
	if engine == "xray" {
		rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	} else {
		rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
	}
	for _, rule := range rules {
		raw, _ := json.Marshal(rule)
		line := string(raw)
		if selector == "game" && strings.Contains(line, "game-24900") {
			if out, ok := rule["outboundTag"].(string); ok {
				return out
			}
			if out, ok := rule["outbound"].(string); ok {
				return out
			}
		}
		if selector == "process" && strings.Contains(line, "game.exe") {
			if out, ok := rule["outboundTag"].(string); ok {
				return out
			}
			if out, ok := rule["outbound"].(string); ok {
				return out
			}
		}
	}
	return ""
}

func TestPOL65ForcedRulePrecedesGameAndProcessBothEnginesRegression11(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, selector := range []string{"game", "process"} {
			t.Run(engine+"/"+selector, func(t *testing.T) {
				routes := []config.ProfileRoute{{Target: "youtube.com", Path: "proxy", Forced: true}}
				if selector == "game" {
					routes = append(routes, config.ProfileRoute{GamePort: 24900, Path: "direct", Auto: true})
				} else {
					routes = append(routes, config.ProfileRoute{Process: "game.exe", Path: "direct", Auto: true})
				}
				in := &config.Input{
					ProfileRoutes: routes, ProfileOrdered: true,
					RoutingMode: "blocked", DiscordVia: "zapret",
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
				forcedIdx, selectorIdx := -1, -1
				for i, rule := range rules {
					raw, _ := json.Marshal(rule)
					line := string(raw)
					if forcedIdx < 0 && strings.Contains(line, "youtube.com") &&
						(strings.Contains(line, `"outboundTag":"proxy"`) || strings.Contains(line, `"outbound":"proxy"`)) {
						forcedIdx = i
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
				if forcedIdx < 0 || selectorIdx < 0 || forcedIdx > selectorIdx {
					t.Fatalf("%s/%s forced=%d selector=%d rules=%+v", engine, selector, forcedIdx, selectorIdx, rules)
				}
			})
		}
	}
}
