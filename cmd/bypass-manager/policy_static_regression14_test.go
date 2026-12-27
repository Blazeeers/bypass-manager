package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL115DRouteCannotBypassFixedRestrictionsRegression14(t *testing.T) {
	for _, gameProxy := range []bool{false, true} {
		name := map[bool]string{false: "droute-direct", true: "droute-proxy"}[gameProxy]
		t.Run(name, func(t *testing.T) {
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "bank.example", Path: "proxy"},
					{Target: "deny.example", Path: "block"},
				},
				ProfileOrdered: true,
				GameViaProxy:   gameProxy,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
			rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
			drouteIdx, bankIdx, denyIdx := -1, -1, -1
			for i, rule := range rules {
				raw, _ := json.Marshal(rule)
				line := string(raw)
				if drouteIdx < 0 && containsBytes(raw, []byte(`"inboundTag":["droute"]`)) {
					drouteIdx = i
				}
				if bankIdx < 0 && containsBytes(raw, []byte("domain:bank.example")) && containsBytes(raw, []byte(`"outboundTag":"proxy"`)) {
					bankIdx = i
				}
				if denyIdx < 0 && containsBytes(raw, []byte("domain:deny.example")) && containsBytes(raw, []byte(`"outboundTag":"block"`)) {
					denyIdx = i
				}
				_ = line
			}
			if drouteIdx < 0 || bankIdx < 0 || denyIdx < 0 || bankIdx > drouteIdx || denyIdx > drouteIdx {
				t.Fatalf("fixed restrictions not before droute: bank=%d deny=%d droute=%d rules=%+v", bankIdx, denyIdx, drouteIdx, rules)
			}
			if got := firstRuleTag(cfg, "xray", "bank.example"); got != "proxy" {
				t.Fatalf("droute bank first outbound=%q want proxy", got)
			}
			if got := firstRuleTag(cfg, "xray", "deny.example"); got != "block" {
				t.Fatalf("droute deny first outbound=%q want block", got)
			}
		})
	}
}

func TestPOL116ExplicitBlockAndExhaustionBeatProtectedBuiltinsRegression14(t *testing.T) {
	t.Run("explicit-block", func(t *testing.T) {
		in := &config.Input{
			ProfileRoutes: []config.ProfileRoute{
				{Target: "telegram.org", Path: "block"},
				{Target: config.VerifyHost, Path: "block"},
			},
			ProfileOrdered: true,
			RoutingMode:    "blocked", DiscordVia: "zapret",
			DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
		}
		cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
		if got := firstRuleTag(cfg, "xray", "api.telegram.org"); got != "block" {
			t.Fatalf("blocked Telegram API first outbound=%q want block", got)
		}
		if got := firstRuleTag(cfg, "xray", config.VerifyHost); got != "block" {
			t.Fatalf("blocked verify host first outbound=%q want block", got)
		}
	})

	t.Run("telegram-exhaustion-with-raw-direct", func(t *testing.T) {
		for _, path := range []string{"block", "adaptive"} {
			t.Run(path, func(t *testing.T) {
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{{
						Target: "telegram.org", Path: path, Auto: true, Policy: true,
					}},
					ProfileOrdered: true,
					UserRoutes:     map[string]any{"api.telegram.org": "direct"},
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
				if got := firstRuleTag(cfg, "xray", "api.telegram.org"); got != path {
					t.Fatalf("Telegram policy first outbound=%q want %s", got, path)
				}
			})
		}
	})

	t.Run("raw-direct-still-below-protected", func(t *testing.T) {
		in := &config.Input{
			ProfileOrdered: true,
			UserRoutes: map[string]any{
				"api.telegram.org": "direct",
				config.VerifyHost:  "direct",
			},
			RoutingMode: "blocked", DiscordVia: "zapret",
			DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
		}
		cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
		if got := firstRuleTag(cfg, "xray", "api.telegram.org"); got != "proxy" {
			t.Fatalf("raw direct bypassed Telegram protected rule: %q", got)
		}
		if got := firstRuleTag(cfg, "xray", config.VerifyHost); got != "proxy" {
			t.Fatalf("raw direct bypassed verify protected rule: %q", got)
		}
	})
}

func TestPOL115AutoPolicyConstrainsDRouteRegression14(t *testing.T) {
	for _, gameProxy := range []bool{false, true} {
		for _, tc := range []struct {
			name       string
			strategies []string
			rulePolicy bool
			path       string
		}{
			{"inherited-vpn-static", []string{"vpn"}, false, "proxy"},
			{"rule-vpn-static", []string{"vpn"}, true, "proxy"},
			{"inherited-direct-static", []string{"direct"}, false, "direct"},
			{"rule-direct-static", []string{"direct"}, true, "direct"},
			{"inherited-vpn-dynamic", []string{"vpn"}, false, "adaptive"},
			{"rule-vpn-dynamic", []string{"vpn"}, true, "adaptive"},
			{"inherited-direct-dynamic", []string{"direct"}, false, "adaptive"},
			{"rule-direct-dynamic", []string{"direct"}, true, "adaptive"},
		} {
			name := tc.name + map[bool]string{false: "/droute-direct", true: "/droute-proxy"}[gameProxy]
			t.Run(name, func(t *testing.T) {
				route := config.ProfileRoute{Target: "bank.example", Path: tc.path, Auto: true, Policy: tc.rulePolicy}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{route},
					ProfileOrdered: true,
					GameViaProxy:   gameProxy,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, "xray", t.TempDir(), in)
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				bankIdx, drouteIdx := -1, -1
				for i, rule := range rules {
					raw, _ := json.Marshal(rule)
					if bankIdx < 0 && containsBytes(raw, []byte("domain:bank.example")) && containsBytes(raw, []byte(`"outboundTag":"`+tc.path+`"`)) {
						bankIdx = i
					}
					if drouteIdx < 0 && containsBytes(raw, []byte(`"inboundTag":["droute"]`)) {
						drouteIdx = i
					}
				}
				if bankIdx < 0 || drouteIdx < 0 || bankIdx > drouteIdx {
					t.Fatalf("policy route not before droute: bank=%d droute=%d rules=%+v", bankIdx, drouteIdx, rules)
				}
			})
		}
	}
}

func TestPOL91LegacyDeclarationOrderActualSelectorsBothEnginesRegression14(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, order := range []string{"auto-first", "fixed-first"} {
			t.Run(engine+"/"+order, func(t *testing.T) {
				routes := []config.ProfileRoute{
					{Target: "public.example.org", Path: "direct", Auto: true},
					{Target: "example.org", Path: "proxy"},
				}
				want := "direct"
				if order == "fixed-first" {
					routes = []config.ProfileRoute{
						{Target: "example.org", Path: "proxy"},
						{Target: "public.example.org", Path: "direct", Auto: true},
					}
					want = "proxy"
				}
				in := &config.Input{
					ProfileRoutes: routes,
					RoutingMode:   "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := namedNodeConfig(t, engine, t.TempDir(), in)
				if got := firstRuleTag(cfg, engine, "public.example.org"); got != want {
					t.Fatalf("%s/%s first match=%q want %q rules=%+v", engine, order, got, want, cfg)
				}
			})
		}
	}
}

func TestPOL116OverlappingPolicyParentPreservesChildRegression14(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "chat.telegram.org", Path: "proxy", Auto: true, Policy: true},
					{Target: "telegram.org", Path: "direct", Auto: true},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := namedNodeConfig(t, engine, t.TempDir(), in)
			if got := firstRuleTag(cfg, engine, "chat.telegram.org"); got != "proxy" {
				t.Fatalf("%s chat first match=%q want proxy", engine, got)
			}
			if got := firstRuleTag(cfg, engine, "api.telegram.org"); got != "direct" {
				t.Fatalf("%s api first match=%q want direct", engine, got)
			}
			if got := firstRuleTag(cfg, engine, "sibling.telegram.org"); got != "direct" {
				t.Fatalf("%s sibling first match=%q want direct", engine, got)
			}
		})
	}
}
