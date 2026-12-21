package routing

import "testing"

// TestWinnerTable — табличное сравнение фактического победителя для
// пересекающихся правил (план §2, этап 2).
func TestWinnerTable(t *testing.T) {
	rules := []RoutingRule{
		{Domains: []string{"arena.example"}, Path: "vpn"},
		{Domains: []string{"auth.arena.example"}, Path: "auto"},
		{GamePort: 10830, Path: "auto"},
		{Process: "arena.exe", Path: "auto"},
		{Domains: []string{"billing.arena.example"}, Path: "block"},
	}
	matchers := CompileMatchers(rules)
	cases := []struct {
		name     string
		dest     Destination
		want     string // ожидаемый путь победителя
		wantKind MatcherKind
		ok       bool
	}{
		{"длинный доменный суффикс побеждает", Destination{Host: "auth.arena.example"}, "auto", MatcherDomain, true},
		{"короткий домен", Destination{Host: "cdn.arena.example"}, "vpn", MatcherDomain, true},
		{"block высший приоритет", Destination{Host: "billing.arena.example"}, "block", MatcherDomain, true},
		{"игровой порт без домена", Destination{Host: "", Port: 10830}, "auto", MatcherGamePort, true},
		{"процесс", Destination{Host: "", Process: "arena.exe"}, "auto", MatcherProcess, true},
		{"нераспознанный процесс — нет маршрута", Destination{Host: "", Process: "unknown.exe"}, "", 0, false},
	}
	for _, c := range cases {
		w, ok := Winner(matchers, c.dest)
		if ok != c.ok {
			t.Errorf("%s: ok=%v, хотим %v", c.name, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if w.Path != c.want {
			t.Errorf("%s: путь=%q, хотим %q", c.name, w.Path, c.want)
		}
		if w.Kind != c.wantKind {
			t.Errorf("%s: kind=%d, хотим %d", c.name, w.Kind, c.wantKind)
		}
	}
}

// TestWinnerLongestSuffix — самое длинное совпадение DNS-суффикса побеждает.
func TestWinnerLongestSuffix(t *testing.T) {
	matchers := CompileMatchers([]RoutingRule{
		{Domains: []string{"example.com"}, Path: "vpn"},
		{Domains: []string{"sub.example.com"}, Path: "direct"},
		{Domains: []string{"deep.sub.example.com"}, Path: "auto"},
	})
	w, ok := Winner(matchers, Destination{Host: "deep.sub.example.com"})
	if !ok || w.Path != "auto" {
		t.Errorf("ожидался auto (самый длинный суффикс), получено %+v", w)
	}
	w, _ = Winner(matchers, Destination{Host: "other.example.com"})
	if w.Path != "vpn" {
		t.Errorf("ожидался vpn (example.com), получено %+v", w)
	}
}

// TestCompileMatchersDeterministic — порядок детерминирован (индекс массива).
func TestCompileMatchersDeterministic(t *testing.T) {
	rules := []RoutingRule{
		{Process: "a.exe", Path: "auto"},
		{GamePort: 53, Path: "vpn"},
		{Domains: []string{"x.example"}, Path: "direct"},
	}
	m := CompileMatchers(rules)
	if len(m) != 3 {
		t.Fatalf("ожидалось 3 матчера, получено %d", len(m))
	}
	for i, x := range m {
		if x.Index != i {
			t.Errorf("матчер %d: Index=%d", i, x.Index)
		}
	}
}

// TestStaticPlanFingerprint — отпечаток детерминирован и зависит от набора.
func TestStaticPlanFingerprint(t *testing.T) {
	profiles := map[string]RoutingProfile{
		"gaming": {Name: "Игры", Rules: []RoutingRule{
			{Process: "arena.exe", GamePort: 10830, Path: "auto"},
			{Domains: []string{"billing.arena.example"}, Path: "vpn"},
		}},
	}
	fp1 := StaticPlanFingerprint(profiles, "gaming", "profiles")
	fp2 := StaticPlanFingerprint(profiles, "gaming", "profiles")
	if fp1 != fp2 || fp1 == "" {
		t.Error("отпечаток должен быть детерминирован и непустым")
	}
	// Изменение набора матчеров меняет отпечаток.
	profiles2 := map[string]RoutingProfile{
		"gaming": {Rules: []RoutingRule{{Domains: []string{"other.example"}, Path: "vpn"}}},
	}
	if StaticPlanFingerprint(profiles2, "gaming", "profiles") == fp1 {
		t.Error("изменение набора должно менять отпечаток")
	}
	// Динамические решения (reachability) не влияют: тот же профиль, другой mode-ключ
	// не должен входить — проверяем стабильность при том же входе.
	if StaticPlanFingerprint(profiles, "gaming", "profiles") != fp1 {
		t.Error("отпечаток нестабилен")
	}
}

// TestAutoRuleRequiresSelector — негативная проверка: auto без process/game_port.
func TestAutoRuleRequiresSelector(t *testing.T) {
	r := RoutingRule{Path: "auto", Domains: []string{"x.example"}}
	if r.Valid() {
		t.Error("auto без process/game_port невалиден")
	}
	// В off-режиме такое правило не должно тихо терять смысл — проверка на
	// уровне NormaliseRoutingProfiles (невалидное правило отклоняется).
	_, err := NormaliseRoutingProfiles(map[string]any{
		"p": map[string]any{"rules": []any{map[string]any{"path": "auto", "domains": []any{"x.example"}}}},
	})
	if err == nil {
		t.Error("auto без селектора должен отклоняться при нормализации")
	}
}
