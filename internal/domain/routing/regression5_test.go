package routing

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func TestPOL16ExplicitEmptyExhaustionRejected(t *testing.T) {
	for _, raw := range []string{
		`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"],"exhaustion":""}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[]},"inactive":{"rules":[],"policy":{"strategies":["vpn"],"exhaustion":""}}},"routing_active":"a"}`,
		`{"routing_profiles":{"a":{"rules":[{"domains":["x.example"],"path":"auto","policy":{"strategies":["vpn"],"exhaustion":""}}]}},"routing_active":"a"}`,
	} {
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveProfiles(data); err == nil {
			t.Fatalf("explicit empty exhaustion accepted: %s", raw)
		}
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(`{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["direct"]}}},"routing_active":"a"}`), &data); err != nil {
		t.Fatal(err)
	}
	sel, err := ResolveProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := sel.Policy.WithDefaults().Exhaustion; got != "block" {
		t.Fatalf("omitted exhaustion default = %q, want block", got)
	}
}

func TestPOL54NormalizedIPv6AndMappedMatching(t *testing.T) {
	sel := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"direct"}},
		Rules: []ProfileRule{
			{Domains: []string{"203.0.113.0/24"}, Path: "block"},
			{Domains: []string{"::ffff:198.51.100.7"}, Path: "vpn"},
			{Domains: []string{"2001:DB8::1"}, Path: "vpn"},
		},
	}
	for _, tc := range []struct {
		target      string
		direct      bool
		proxy       bool
		description string
	}{
		{"203.0.113.9", false, false, "plain CIDR block"},
		{"::ffff:203.0.113.9", false, false, "mapped target under CIDR"},
		{"198.51.100.7", false, true, "mapped rule matches unmapped target"},
		{"::ffff:198.51.100.7", false, true, "mapped literal rule"},
		{"2001:db8::1", false, true, "case-normalized IPv6 literal"},
	} {
		d, p := sel.ProbePermissions(tc.target, false, false)
		if d != tc.direct || p != tc.proxy {
			t.Fatalf("%s (%s): direct=%v proxy=%v, want %v/%v", tc.description, tc.target, d, p, tc.direct, tc.proxy)
		}
	}
	if matched, spec := MatchRuleDomain("::ffff:203.0.113.0/120", "203.0.113.9"); !matched || spec != 24 {
		t.Fatalf("mapped prefix normalization: matched=%v spec=%d", matched, spec)
	}
}

func TestPOL59AutomaticResolvedBlockKeepsAutomaticPriority(t *testing.T) {
	sel := Selection{
		Policy: &ProfilePolicy{Strategies: []string{"direct"}},
		Rules: []ProfileRule{
			{Domains: []string{"fixed.example"}, Path: "vpn"},
			{Domains: []string{"auto.example"}, Path: "auto"},
		},
	}
	routes := sel.CompileWithOptions(Layers{}, false, true, CompileOptions{SelectPath: true})
	if len(routes) != 2 || routes[0].Target != "fixed.example" || routes[0].Path != "proxy" ||
		routes[1].Target != "auto.example" || routes[1].Path != "block" || !routes[1].Auto {
		t.Fatalf("compile order with automatic block = %+v", routes)
	}
	entries := []config.ProfileRoute{
		{Target: "auto-block.example", Path: "block", Auto: true},
		{Target: "fixed-proxy.example", Path: "proxy"},
		{Target: "fixed-block.example", Path: "block"},
	}
	config.OrderProfile(entries)
	if entries[0].Target != "fixed-block.example" || entries[1].Target != "fixed-proxy.example" || entries[2].Target != "auto-block.example" {
		t.Fatalf("OrderProfile explicit/automatic order = %+v", entries)
	}
}

func TestPOL62NodeIDValidationUsesCatalogDomain(t *testing.T) {
	validIDs := []string{"Node Upper", "A B C", strings.Repeat("x", 256)}
	for _, id := range validIDs {
		p := `{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["node:` + id + `"]}}},"routing_active":"a"}`
		var data map[string]any
		if err := json.Unmarshal([]byte(p), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveProfiles(data); err != nil {
			t.Fatalf("node id %q rejected: %v", id, err)
		}
	}
	for _, id := range []string{"", "   ", strings.Repeat("x", 257)} {
		p := `{"routing_profiles":{"a":{"rules":[],"policy":{"strategies":["node:` + id + `"]}}},"routing_active":"a"}`
		var data map[string]any
		if err := json.Unmarshal([]byte(p), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveProfiles(data); err == nil {
			t.Fatalf("invalid node id %q accepted", id)
		}
	}
}
