package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func ruleForDomain(t *testing.T, cfg map[string]any, domain string) string {
	t.Helper()
	raw, _ := json.Marshal(cfg["routing"])
	var routing struct {
		Rules []struct {
			Outbound string   `json:"outboundTag"`
			Domain   []string `json:"domain"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &routing); err != nil {
		t.Fatal(err)
	}
	for _, r := range routing.Rules {
		for _, d := range r.Domain {
			if d == "domain:"+domain || d == domain || strings.HasSuffix(d, ":"+domain) {
				return r.Outbound
			}
		}
	}
	return ""
}

func TestBuildConfigServiceRoutes(t *testing.T) {
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, RoutingMode: "blocked",
		ServiceRoutes: []ServiceRoute{
			{ID: "custom", Domains: []string{"custom.example"}, Path: "proxy"},
			{ID: "demo_media", Domains: []string{"demo.invalid"}, Path: "direct"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ruleForDomain(t, built.Config, "custom.example"); got != "proxy" {
		t.Errorf("custom.example → %q, хотим proxy", got)
	}
	if got := ruleForDomain(t, built.Config, "demo.invalid"); got != "direct" {
		t.Errorf("demo.invalid → %q, хотим direct", got)
	}
}
