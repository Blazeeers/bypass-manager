package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL82RawChildRestrictionUnderPolicyParentBothEngines(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name       string
			parentPath string
			wantChild  string
			wantSib    string
		}{
			{"static", "direct", "proxy", "direct"},
			{"captured", "adaptive", "proxy", "adaptive"},
			{"static-incompatible", "direct", "direct", "direct"},
			{"captured-incompatible", "adaptive", "adaptive", "adaptive"},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				compatible := tc.wantChild == "proxy"
				rawPath := "proxy"
				routes := []config.ProfileRoute{
					{Target: "secure.corp.example", Path: rawPath, Raw: true, RawBlocked: !compatible},
					{Target: "corp.example", Path: tc.parentPath, Auto: true, Policy: true},
				}
				in := &config.Input{
					ProfileRoutes:  routes,
					ProfileOrdered: true,
					UserRoutes:     map[string]any{"secure.corp.example": rawPath},
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				if got := engineFirstOutbound(t, engine, in, "secure.corp.example"); got != tc.wantChild {
					t.Fatalf("%s child first outbound=%q want %s", engine, got, tc.wantChild)
				}
				if got := engineFirstOutbound(t, engine, in, "mail.corp.example"); got != tc.wantSib {
					t.Fatalf("%s sibling first outbound=%q want %s", engine, got, tc.wantSib)
				}
			})
		}
	}
}

func TestPOL91LegacyOrderSurvivesUnrelatedRawInBothEngines(t *testing.T) {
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
					UserRoutes:    map[string]any{"other.example": "direct"},
					RoutingMode:   "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"direct"}`)
				}
				if got := engineFirstOutbound(t, engine, in, "public.example.org"); got != want {
					t.Fatalf("%s legacy first outbound=%q want %s", engine, got, want)
				}
			})
		}
	}
}
