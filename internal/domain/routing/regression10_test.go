package routing

import "testing"

func TestPOL23ProbePrecedenceDistinguishesRulePolicyFromInheritedAuto(t *testing.T) {
	profilePolicy := &ProfilePolicy{Strategies: []string{"direct"}}
	cases := []struct {
		name   string
		target string
		parent ProfileRule
		child  ProfileRule
	}{
		{
			name:   "policy-parent-inherited-child",
			target: "api.deepseek.com",
			parent: ProfileRule{Domains: []string{"deepseek.com"}, Path: "auto", Policy: &ProfilePolicy{Strategies: []string{"vpn"}}},
			child:  ProfileRule{Domains: []string{"api.deepseek.com"}, Path: "auto"},
		},
		{
			name:   "inherited-parent-policy-child",
			target: "private.example.org",
			parent: ProfileRule{Domains: []string{"example.org"}, Path: "auto"},
			child:  ProfileRule{Domains: []string{"private.example.org"}, Path: "auto", Policy: &ProfilePolicy{Strategies: []string{"vpn"}}},
		},
	}
	for _, tc := range cases {
		for _, reverse := range []bool{false, true} {
			name := tc.name + "/parent-first"
			rules := []ProfileRule{tc.parent, tc.child}
			if reverse {
				name = tc.name + "/child-first"
				rules = []ProfileRule{tc.child, tc.parent}
			}
			t.Run(name, func(t *testing.T) {
				sel := Selection{Policy: profilePolicy, Rules: rules}
				if direct, proxy := sel.ProbePermissionsWithOptions(tc.target, false, false, ProbePermissionOptions{PolicyActive: true}); direct || !proxy {
					t.Fatalf("probe permissions = %t/%t, want proxy-only", direct, proxy)
				}
				routes := sel.CompileWithOptions(Layers{}, false, false, CompileOptions{SelectPath: true})
				if len(routes) == 0 || routes[0].Target == "" {
					t.Fatalf("compiled routes = %+v", routes)
				}
				first := ""
				for _, route := range routes {
					if matched, _ := MatchRuleDomain(route.Target, tc.target); matched {
						first = route.Path
						break
					}
				}
				if first == "" || first == "direct" {
					t.Fatalf("engine first route for %s = %q routes=%+v", tc.target, first, routes)
				}
			})
		}
	}
}

func TestPOL71UnknownDefaultPathProbeHonorsFallbackGate(t *testing.T) {
	sel := Selection{Policy: &ProfilePolicy{Strategies: []string{"direct"}}}
	for _, full := range []bool{false, true} {
		for _, fallbackDisabled := range []bool{false, true} {
			opt := ProbePermissionOptions{
				PolicyActive: true, FallbackDisabled: fallbackDisabled,
				UnknownMode: "default_path", UnknownPath: "direct",
			}
			direct, proxy := sel.ProbePermissionsWithOptions("unknown.example", false, full, opt)
			if direct != !full || proxy != !fallbackDisabled {
				t.Fatalf("full=%v fallbackDisabled=%v direct=%v proxy=%v, want %v/%v",
					full, fallbackDisabled, direct, proxy, !full, !fallbackDisabled)
			}
		}
		direct, proxy := sel.ProbePermissionsWithOptions("unknown.example", false, full, ProbePermissionOptions{
			PolicyActive: true, FallbackDisabled: true,
			UnknownMode: "default_path", UnknownPath: "proxy",
		})
		if direct || !proxy {
			t.Fatalf("full=%v declared proxy path permissions = %t/%t, want false/true", full, direct, proxy)
		}
		direct, proxy = sel.ProbePermissionsWithOptions("unknown.example", false, full, ProbePermissionOptions{
			PolicyActive: true, UnknownMode: "default_path", UnknownPath: "block",
		})
		if direct || proxy {
			t.Fatalf("full=%v declared block path permissions = %t/%t", full, direct, proxy)
		}
	}
}
