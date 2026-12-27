package routing

import "testing"

func TestPOL23LegacyProbeOrderMatchesCompiledOrderRegression11(t *testing.T) {
	vpn := ProfileRule{Domains: []string{"deepseek.com"}, Path: "vpn"}
	direct := ProfileRule{Domains: []string{"api.deepseek.com"}, Path: "direct"}
	for _, tc := range []struct {
		name  string
		rules []ProfileRule
		want  string
	}{
		{"vpn-first", []ProfileRule{vpn, direct}, "proxy"},
		{"direct-first", []ProfileRule{direct, vpn}, "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sel := Selection{Rules: tc.rules}
			routes := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
			first := ""
			for _, route := range routes {
				if matched, _ := MatchRuleDomain(route.Target, "api.deepseek.com"); matched {
					first = route.Path
					break
				}
			}
			if first != tc.want {
				t.Fatalf("compiled first route=%q want %s rules=%+v", first, tc.want, routes)
			}
			d, p := sel.ProbePermissionsWithOptions("api.deepseek.com", false, false, ProbePermissionOptions{PolicyActive: true})
			if d != (tc.want == "direct") || !p {
				t.Fatalf("probe permissions=%v/%v for engine %s", d, p, tc.want)
			}
		})
	}
}
