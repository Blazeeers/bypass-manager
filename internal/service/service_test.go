package service

import (
	"strings"
	"testing"
)

func TestCanonicalID(t *testing.T) {
	if got := CanonicalID("tgwsproxy"); got != "tg-ws-proxy" {
		t.Errorf("CanonicalID(tgwsproxy) = %q, хотим tg-ws-proxy", got)
	}
	if got := CanonicalID("zapret2"); got != "zapret2" {
		t.Errorf("CanonicalID(zapret2) = %q, хотим zapret2", got)
	}
	if got := CanonicalID("tg-ws-proxy"); got != "tg-ws-proxy" {
		t.Errorf("CanonicalID(tg-ws-proxy) = %q", got)
	}
}

func TestKnownIDs(t *testing.T) {
	found := map[string]bool{}
	for _, id := range KnownIDs {
		found[id] = true
	}
	for _, want := range []string{"zapret2", "tg-ws-proxy"} {
		if !found[want] {
			t.Errorf("KnownIDs не содержит %q", want)
		}
	}
}

func validProfile() Profile {
	return Profile{
		ID: "general", Version: "1.0.0", EngineGen: 2, OS: "linux",
		MinVersion: "2.0.0", MaxVersion: "2.9.9",
		Resources: []string{"lua/general.lua"},
		Checksums: map[string]string{"lua/general.lua": strings.Repeat("a", 64)},
	}
}

func TestProfileValidate(t *testing.T) {
	p := validProfile()
	if err := p.Validate(); err != nil {
		t.Fatalf("валидный профиль отклонён: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(p *Profile)
	}{
		{"пустой id", func(p *Profile) { p.ID = "" }},
		{"битая версия", func(p *Profile) { p.Version = "1.0" }},
		{"поколение 0", func(p *Profile) { p.EngineGen = 0 }},
		{"неизвестная ОС", func(p *Profile) { p.OS = "darwin" }},
		{"min > max", func(p *Profile) { p.MinVersion, p.MaxVersion = "3.0.0", "2.0.0" }},
		{"пустые ресурсы", func(p *Profile) { p.Resources = nil }},
		{"ресурс без суммы", func(p *Profile) { p.Checksums = map[string]string{} }},
		{"сумма вне ресурсов", func(p *Profile) {
			p.Checksums["extra.lua"] = strings.Repeat("b", 64)
		}},
	}
	for _, c := range cases {
		p := validProfile()
		c.mutate(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: некорректный профиль принят", c.name)
		}
	}
}
