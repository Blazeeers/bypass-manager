package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func engineFirstOutbound(t *testing.T, engine string, in *config.Input, host string) string {
	t.Helper()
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
		if action, ok := rule["action"].(string); ok && action == "reject" {
			return "block"
		}
	}
	return ""
}

func TestPOL88SingAndXrayKeepRulePolicyOverFilteredRaw(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name string
			path string
			want string
		}{
			{"static", "proxy", "proxy"},
			{"captured", "adaptive", "adaptive"},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{{
						Target: "rule.example", Path: tc.path, Auto: true, Policy: true,
					}},
					UserRoutes:     map[string]any{"rule.example": "direct"},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				if got := engineFirstOutbound(t, engine, in, "rule.example"); got != tc.want {
					t.Fatalf("%s first outbound=%q want %s", engine, got, tc.want)
				}
			})
		}
	}
}

func TestPOL90ParentProxyPreservedInBothEngines(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, dynamic := range []bool{false, true} {
			childPath, parentPath, wantChat := "direct", "direct", "direct"
			if dynamic {
				childPath, parentPath, wantChat = "adaptive", "adaptive", "adaptive"
			}
			t.Run(engine+map[bool]string{false: "/static", true: "/captured"}[dynamic], func(t *testing.T) {
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{
						{Target: "chat.corp.example", Path: childPath, Auto: true, Policy: true},
						{Target: "corp.example", Path: "proxy", Raw: true},
						{Target: "corp.example", Path: parentPath, Auto: true},
					},
					UserRoutes:     map[string]any{"corp.example": "proxy"},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				if got := engineFirstOutbound(t, engine, in, "chat.corp.example"); got != wantChat {
					t.Fatalf("%s chat first outbound=%q want %s", engine, got, wantChat)
				}
				if got := engineFirstOutbound(t, engine, in, "mail.corp.example"); got != "proxy" {
					t.Fatalf("%s mail first outbound=%q want proxy", engine, got)
				}
			})
		}
	}
}

func TestPOL91LegacyDeclarationOrderInBothEngines(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, order := range []string{"vpn-first", "direct-first"} {
			routes := []config.ProfileRoute{
				{Target: "example.org", Path: "proxy"},
				{Target: "public.example.org", Path: "direct"},
			}
			want := "proxy"
			if order == "direct-first" {
				routes = []config.ProfileRoute{
					{Target: "public.example.org", Path: "direct"},
					{Target: "example.org", Path: "proxy"},
				}
				want = "direct"
			}
			t.Run(engine+"/"+order, func(t *testing.T) {
				in := &config.Input{
					ProfileRoutes: routes,
					RoutingMode:   "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				if got := engineFirstOutbound(t, engine, in, "public.example.org"); got != want {
					t.Fatalf("%s legacy first outbound=%q want %s", engine, got, want)
				}
			})
		}
	}
}
