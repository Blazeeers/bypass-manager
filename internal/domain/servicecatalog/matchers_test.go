package servicecatalog

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMatchersExtendedSerializationAndNormalization(t *testing.T) {
	raw := map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":    "gamer",
				"name":  "Gamer",
				"class": "stream",
				"matchers": map[string]any{
					"domains":     []any{"Game.Example."},
					"suffixes":    []any{".CDN.Game.Example"},
					"ips":         []any{"203.0.113.10"},
					"cidrs":       []any{"198.51.100.77/24"},
					"protocols":   []any{"TCP", " any "},
					"ports":       []any{443},
					"port_ranges": []any{" 1000-2000 ", "443-443"},
					"processes":   []any{"arena.exe"},
					"game_ports":  []any{10830},
				},
				"ordered_paths": []any{"vpn"},
			},
		},
	}
	cat, err := Compile(raw)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	m := groupByID(t, cat, "gamer").Matchers
	if !reflect.DeepEqual(m.Domains, []string{"game.example"}) {
		t.Errorf("domains = %v", m.Domains)
	}
	if !reflect.DeepEqual(m.Suffixes, []string{"cdn.game.example"}) {
		t.Errorf("suffixes = %v", m.Suffixes)
	}
	if !reflect.DeepEqual(m.CIDRs, []string{"198.51.100.0/24"}) {
		t.Errorf("cidrs = %v", m.CIDRs)
	}
	if !reflect.DeepEqual(m.Protocols, []string{"tcp", "any"}) {
		t.Errorf("protocols = %v", m.Protocols)
	}
	if !reflect.DeepEqual(m.PortRanges, []string{"1000-2000", "443-443"}) {
		t.Errorf("port_ranges = %v", m.PortRanges)
	}
	// Сериализация/десериализация эффективного каталога сохраняет новые поля.
	blob, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	var back Catalog
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	g, ok := back.Group("gamer")
	if !ok || !reflect.DeepEqual(g.Matchers, m) {
		t.Errorf("roundtrip matchers = %+v, хотим %+v", g.Matchers, m)
	}
	// Повторная компиляция уже сериализованного каталога как пользовательского
	// слоя не меняет matchers (идемпотентность нормализации).
	var rawBack map[string]any
	if err := json.Unmarshal(blob, &rawBack); err != nil {
		t.Fatal(err)
	}
	delete(rawBack, "revision")
	groups, _ := rawBack["groups"].([]any)
	for _, item := range groups {
		if g, ok := item.(map[string]any); ok && g["id"] == "gamer" {
			rawBack["groups"] = []any{g}
			break
		}
	}
	again, err := Compile(rawBack)
	if err != nil {
		t.Fatalf("Compile(roundtrip): %v", err)
	}
	if !reflect.DeepEqual(groupByID(t, again, "gamer").Matchers, m) {
		t.Errorf("повторная нормализация изменила matchers")
	}
}

func TestMatchersExtendedValidation(t *testing.T) {
	group := func(matchers map[string]any) map[string]any {
		return map[string]any{
			"version": 1,
			"groups": []any{
				map[string]any{
					"id":            "x",
					"class":         "stream",
					"matchers":      matchers,
					"ordered_paths": []any{"vpn"},
				},
			},
		}
	}
	bad := []struct {
		name     string
		matchers map[string]any
	}{
		{"диапазон from>to", map[string]any{"port_ranges": []any{"2000-1000"}}},
		{"диапазон с нулём", map[string]any{"port_ranges": []any{"0-10"}}},
		{"диапазон выше 65535", map[string]any{"port_ranges": []any{"1-70000"}}},
		{"диапазон не число", map[string]any{"port_ranges": []any{"abc"}}},
		{"диапазон лишний дефис", map[string]any{"port_ranges": []any{"1-2-3"}}},
		{"диапазон пустая граница", map[string]any{"port_ranges": []any{"1-"}}},
		{"диапазон пробел внутри", map[string]any{"port_ranges": []any{"1 - 2"}}},
		{"диапазон повтор", map[string]any{"port_ranges": []any{"10-20", "10-20"}}},
		{"порт 0", map[string]any{"ports": []any{0}}},
		{"порт 65536", map[string]any{"ports": []any{65536}}},
		{"порт не число", map[string]any{"ports": []any{"443"}}},
		{"неизвестный протокол", map[string]any{"protocols": []any{"icmp"}}},
		{"пустой протокол", map[string]any{"protocols": []any{" "}}},
		{"пустой процесс", map[string]any{"processes": []any{""}}},
		{"процесс с пробелом", map[string]any{"processes": []any{" arena.exe"}}},
		{"процесс с путём", map[string]any{"processes": []any{"C:/x/arena.exe"}}},
		{"процесс shell", map[string]any{"processes": []any{"arena.exe;calc"}}},
		{"процесс pipe", map[string]any{"processes": []any{"arena|calc"}}},
		{"процесс слишком длинный", map[string]any{"processes": []any{string(make([]byte, 200))}}},
		{"мусорный IP", map[string]any{"ips": []any{"999.0.0.1"}}},
		{"мусорный CIDR", map[string]any{"cidrs": []any{"10.0.0.0/33"}}},
		{"лишнее поле matcher", map[string]any{"ports": []any{443}, "port_ranges": []any{"1-2"}, "extra": true}},
	}
	for _, tc := range bad {
		if _, err := Compile(group(tc.matchers)); err == nil {
			t.Errorf("%s: ошибки нет", tc.name)
		}
	}
	// Валидные границы принимаются.
	for _, ok := range []map[string]any{
		{"port_ranges": []any{"1-1", "65535-65535"}},
		{"protocols": []any{"any", "udp"}},
		{"processes": []any{"arena.exe", "My-Launcher_2"}},
	} {
		if _, err := Compile(group(ok)); err != nil {
			t.Errorf("валидный matcher отклонён %v: %v", ok, err)
		}
	}
}

func TestDestinationMatchesSelectors(t *testing.T) {
	cat, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":    "selectors",
				"class": "stream",
				"matchers": map[string]any{
					"domains":     []any{"exact.example"},
					"suffixes":    []any{"svc.example"},
					"ips":         []any{"203.0.113.10"},
					"cidrs":       []any{"198.51.100.0/24"},
					"protocols":   []any{"udp"},
					"ports":       []any{443},
					"port_ranges": []any{"1000-2000"},
					"processes":   []any{"arena.exe"},
					"game_ports":  []any{10830},
				},
				"ordered_paths": []any{"vpn"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, ok := cat.Group("selectors")
	if !ok {
		t.Fatal("нет группы")
	}
	yes := []Destination{
		{Host: "exact.example"},
		{Host: "a.svc.example"},
		{Host: "svc.example"},
		{IP: "203.0.113.10"},
		{Host: "203.0.113.10"},
		{IP: "198.51.100.77"},
		{Port: 443},
		{Port: 1500},
		{Protocol: "UDP"},
		{Process: "ARENA.EXE"},
		{GamePort: 10830},
	}
	for _, d := range yes {
		if matched, ok := cat.Match(d); !ok || matched.ID != "selectors" {
			t.Errorf("не совпало: %+v", d)
		}
	}
	no := []Destination{
		{Host: "sub.exact.example"},
		{Host: "other.example"},
		{IP: "203.0.113.11"},
		{IP: "198.51.101.1"},
		{Port: 444},
		{Port: 2500},
		{Protocol: "tcp"},
		{Process: "other.exe"},
		{GamePort: 10831},
		{},
	}
	for _, d := range no {
		if g.Matches(d) {
			t.Errorf("ложное совпадение: %+v", d)
		}
	}
	// Protocol "any" совпадает с любым непустым протоколом.
	if !(Matchers{Protocols: []string{"any"}}).Matches(Destination{Protocol: "tcp"}) {
		t.Error("any должен совпадать с tcp")
	}
	// Targets переносит домены/суффиксы/IP/CIDR для профилей.
	targets := cat.Targets("selectors")
	for _, want := range []string{"exact.example", "svc.example", "203.0.113.10", "198.51.100.0/24"} {
		found := false
		for _, got := range targets {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Targets не содержит %q: %v", want, targets)
		}
	}
}
