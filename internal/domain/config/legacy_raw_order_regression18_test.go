package config

import (
	"strings"
	"testing"
)

func firstRawDomainTag(t *testing.T, built BuiltConfig, host string) (string, int) {
	t.Helper()
	for i, rule := range rulesOf(t, built) {
		domains := ruleDomains(rule)
		for _, raw := range domains {
			d := strings.TrimPrefix(strings.TrimPrefix(raw, "domain:"), "full:")
			if host == d || strings.HasSuffix(host, "."+d) {
				return outboundTag(rule), i
			}
		}
	}
	return "", -1
}

func TestPOL135LegacyRawOrderPreservedWithoutPolicyRegression18(t *testing.T) {
	legacy := Input{
		Server: testServer(), Port: 10810,
		UserRoutes: map[string]any{"example.org": "direct", "sub.example.org": "proxy"},
	}
	built, err := BuildConfig(legacy)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := firstRawDomainTag(t, built, "sub.example.org")
	if tag != "direct" {
		t.Fatalf("legacy overlapping raw routes sub outbound=%q want direct", tag)
	}
	directIdx, proxyIdx := -1, -1
	for i, rule := range rulesOf(t, built) {
		for _, d := range ruleDomains(rule) {
			switch d {
			case "domain:example.org":
				if outboundTag(rule) == "direct" && directIdx < 0 {
					directIdx = i
				}
			case "domain:sub.example.org":
				if outboundTag(rule) == "proxy" && proxyIdx < 0 {
					proxyIdx = i
				}
			}
		}
	}
	if directIdx < 0 || proxyIdx < 0 || directIdx > proxyIdx {
		t.Fatalf("legacy direct rule=%d proxy rule=%d, want direct before proxy", directIdx, proxyIdx)
	}

	// Policy/profile-enabled mode keeps longest-suffix specificity.
	ordered := legacy
	ordered.ProfileOrdered = true
	built, err = BuildConfig(ordered)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ = firstRawDomainTag(t, built, "sub.example.org")
	if tag != "proxy" {
		t.Fatalf("policy-enabled overlapping raw routes sub outbound=%q want proxy", tag)
	}
}

func TestPOL135PreserveOrderKeepsRawLegacySuffixRegression27(t *testing.T) {
	legacy := Input{
		Server: testServer(), Port: 10810,
		ProfilePreserveOrder: true,
		ProfileRoutes: []ProfileRoute{
			{Target: "sub.auto.example", Path: "proxy", Raw: true},
			{Target: "auto.example", Path: "adaptive", Auto: true},
		},
		UserRoutes: map[string]any{"example.org": "direct", "sub.example.org": "proxy"},
	}
	built, err := BuildConfig(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if tag, _ := firstRawDomainTag(t, built, "sub.example.org"); tag != "direct" {
		t.Fatalf("preserve-order raw sub outbound=%q want direct", tag)
	}
	if tag, _ := firstRawDomainTag(t, built, "sub.auto.example"); tag != "proxy" {
		t.Fatalf("preserve-order promoted raw outbound=%q want proxy", tag)
	}
	legacy.ProfilePreserveOrder = false
	legacy.ProfileOrdered = true
	built, err = BuildConfig(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if tag, _ := firstRawDomainTag(t, built, "sub.example.org"); tag != "proxy" {
		t.Fatalf("canonical ordered raw sub outbound=%q want proxy", tag)
	}
}
