package routing

import "testing"

func TestPOL85ExplicitZapretHonorsAutomaticProxyLayers(t *testing.T) {
	sel := Selection{Rules: []ProfileRule{{Domains: []string{"video.example"}, Path: "zapret"}}}
	for name, layers := range map[string]Layers{
		"escalation": {Escalation: []Override{{Domain: "video.example", Path: PathProxy, Source: SourceEscalation}}},
		"audit":      {Audit: []Override{{Domain: "video.example", Path: PathProxy, Source: SourceAudit}}},
		"zapret_off": {ZapretOff: []Override{{Domain: "video.example", Path: PathProxy, Source: SourceZapretOff}}},
	} {
		routes := sel.CompileWithOptions(layers, true, false, CompileOptions{SelectPath: true})
		if len(routes) != 1 || routes[0].Path != "proxy" {
			t.Fatalf("%s layer not honored for explicit zapret: %+v", name, routes)
		}
	}
	// Raw user proxy does not override the explicit zapret rule.
	routes := sel.CompileWithOptions(Layers{User: map[string]Path{"video.example": PathProxy}}, true, false, CompileOptions{SelectPath: true})
	if len(routes) != 1 || routes[0].Path != "direct" {
		t.Fatalf("explicit zapret lost to raw user proxy: %+v", routes)
	}
	// Without zapret availability the fixed rule safely falls back to proxy.
	routes = sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
	if len(routes) != 1 || routes[0].Path != "proxy" {
		t.Fatalf("stopped zapret fallback: %+v", routes)
	}
}
