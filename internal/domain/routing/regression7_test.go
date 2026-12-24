package routing

import "testing"

func TestPOL80AutomaticLayersRespectPolicyTransports(t *testing.T) {
	sel := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"direct"}},
		Rules:  []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}},
	}
	for name, layers := range map[string]Layers{
		"escalation_proxy": {Escalation: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceEscalation}}},
		"zapret_off_proxy": {ZapretOff: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceZapretOff}}},
		"audit_proxy":      {Audit: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceAudit}}},
	} {
		routes := sel.CompileWithOptions(layers, false, false, CompileOptions{SelectPath: true})
		if len(routes) != 1 || routes[0].Path == "proxy" || routes[0].Path != "direct" {
			t.Fatalf("%s introduced unlisted proxy: %+v", name, routes)
		}
	}
	// Explicit user overrides remain stronger.
	routes := sel.CompileWithOptions(Layers{User: map[string]Path{"auto.example": PathProxy}}, false, false, CompileOptions{SelectPath: true})
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("explicit user proxy override lost: %+v", routes)
	}
	// A policy listing VPN may use automatic proxy layer.
	mixed := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"direct", "vpn"}},
		Rules:  []ProfileRule{{Domains: []string{"auto.example"}, Path: "auto"}},
	}
	routes = mixed.CompileWithOptions(Layers{Escalation: []Override{{Domain: "auto.example", Path: PathProxy, Source: SourceEscalation}}}, false, false, CompileOptions{SelectPath: true})
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("listed escalation proxy rejected: %+v", routes)
	}
}

func TestPOL81FullTunnelCompileNeverDirects(t *testing.T) {
	sel := Selection{Rules: []ProfileRule{
		{Domains: []string{"direct.example"}, Path: "direct"},
		{Domains: []string{"zapret.example"}, Path: "zapret"},
		{Domains: []string{"vpn.example"}, Path: "vpn"},
		{Domains: []string{"auto.example"}, Path: "auto"},
		{Process: "game.exe", Path: "direct"},
		{GamePort: 24900, Path: "zapret"},
	}}
	routes := sel.CompileWithOptions(Layers{}, true, true, CompileOptions{SelectPath: true})
	if len(routes) == 0 {
		t.Fatal("no routes compiled")
	}
	for _, r := range routes {
		if r.Path == "direct" {
			t.Fatalf("full tunnel emitted direct route: %+v", r)
		}
	}
	for _, data := range []map[string]any{
		{
			"capture_mode": "tun_full", "routing_active": "p",
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
			}}},
		},
		{
			"tun_enabled": true, "routing_active": "p",
			"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{"domains": []any{"fixed.example"}, "path": "zapret"},
			}}},
		},
	} {
		if _, err := ResolveProfiles(data); err == nil {
			t.Fatalf("full tunnel profile accepted: %v", data)
		}
	}
	stale := map[string]any{
		"capture_mode": "existing_proxy", "tun_enabled": true, "routing_active": "p",
		"routing_profiles": map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{"domains": []any{"fixed.example"}, "path": "direct"},
		}}},
	}
	if _, err := ResolveProfiles(stale); err != nil {
		t.Fatalf("stale tun_enabled rejected existing_proxy profile: %v", err)
	}
}
