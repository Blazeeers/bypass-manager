package servicecatalog

import (
	"reflect"
	"testing"
)

func groupByID(t *testing.T, cat Catalog, id string) Group {
	t.Helper()
	g, ok := cat.Group(id)
	if !ok {
		t.Fatalf("группа %q отсутствует", id)
	}
	return g
}

func TestBuiltinCatalog(t *testing.T) {
	cat, err := Compile(nil)
	if err != nil {
		t.Fatalf("Compile(nil): %v", err)
	}
	if cat.Version != Version || cat.Revision == "" {
		t.Fatalf("версия/ревизия: %+v", cat)
	}
	for _, id := range []string{"proxy", "youtube", "discord", "telegram", "audit", "demo_media"} {
		if !cat.HasGroup(id) {
			t.Errorf("нет встроенной группы %q", id)
		}
	}
	demo := groupByID(t, cat, "demo_media")
	if !reflect.DeepEqual(demo.Matchers.Domains, []string{"demo.invalid"}) ||
		!reflect.DeepEqual(demo.OrderedPaths, []string{"zapret", "vpn"}) || demo.Fallback != "vpn" ||
		demo.Class != "stream" || !demo.Removable {
		t.Errorf("demo_media = %+v", demo)
	}
	yt := groupByID(t, cat, "youtube")
	if yt.Legacy != LegacyStreamA || !reflect.DeepEqual(yt.OrderedPaths, []string{"zapret", "vpn"}) {
		t.Errorf("youtube = %+v", yt)
	}
	if len(cat.Domains("youtube")) == 0 || len(cat.PlannedGroups()) < 4 {
		t.Errorf("домены/планируемые группы пусты")
	}
	if !cat.HasEvidenceItem("vpn") || cat.HasEvidenceItem("evil") {
		t.Errorf("HasEvidenceItem")
	}
}

func TestOverrideDemoChainAndBack(t *testing.T) {
	base, err := Compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	vpn, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{"id": "demo_media", "ordered_paths": []any{"vpn"}},
		},
	})
	if err != nil {
		t.Fatalf("override demo vpn: %v", err)
	}
	demo := groupByID(t, vpn, "demo_media")
	if !reflect.DeepEqual(demo.OrderedPaths, []string{"vpn"}) || demo.Fallback != "vpn" {
		t.Errorf("demo после override = %+v", demo)
	}
	if reflect.DeepEqual(groupByID(t, vpn, "youtube"), groupByID(t, base, "youtube")) != true {
		t.Errorf("youtube изменён")
	}
	if vpn.Revision == base.Revision {
		t.Errorf("ревизия не изменилась после переопределения")
	}
	direct, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{"id": "demo_media", "ordered_paths": []any{"direct"}},
		},
	})
	if err != nil {
		t.Fatalf("override demo direct: %v", err)
	}
	demo = groupByID(t, direct, "demo_media")
	if !reflect.DeepEqual(demo.OrderedPaths, []string{"direct"}) || demo.Fallback != "direct" {
		t.Errorf("demo direct = %+v", demo)
	}
	if !demo.UsesMechanism("direct") {
		t.Errorf("механизм direct не добавлен: %+v", demo.Mechanisms)
	}
	back, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{"id": "demo_media", "ordered_paths": []any{"zapret", "vpn"}, "fallback": "vpn"},
		},
	})
	if err != nil {
		t.Fatalf("override demo back: %v", err)
	}
	if !reflect.DeepEqual(groupByID(t, back, "demo_media"), groupByID(t, base, "demo_media")) || back.Revision != base.Revision {
		t.Errorf("возврат к встроенной цепочке не совпал с builtin")
	}
}

func TestAddCustomGroupAndRemove(t *testing.T) {
	cat, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":    "custom",
				"name":  "Custom",
				"class": "stream",
				"matchers": map[string]any{
					"domains":    []any{"custom.example"},
					"suffixes":   []any{"cdn.custom.example"},
					"ips":        []any{"203.0.113.10"},
					"cidrs":      []any{"203.0.113.0/24"},
					"protocols":  []any{"tcp", "https"},
					"ports":      []any{443},
					"processes":  []any{"custom.exe"},
					"game_ports": []any{10830},
				},
				"ordered_paths": []any{"vpn"},
				"requires":      []any{"vpn"},
				"probe_policy":  map[string]any{"paths": []any{"vpn"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("compile custom: %v", err)
	}
	g := groupByID(t, cat, "custom")
	if g.Fallback != "vpn" || !reflect.DeepEqual(g.Mechanisms, []string{"vpn"}) || !g.Removable {
		t.Errorf("custom = %+v", g)
	}
	if got := cat.Domains("custom"); !reflect.DeepEqual(got, []string{"custom.example", "cdn.custom.example"}) {
		t.Errorf("Domains(custom) = %v", got)
	}
	if !cat.HasGroup("youtube") {
		t.Errorf("встроенная группа пропала")
	}
	removed, err := Compile(map[string]any{
		"version": 1,
		"remove":  []any{"demo_media"},
	})
	if err != nil {
		t.Fatalf("remove demo_media: %v", err)
	}
	if removed.HasGroup("demo_media") {
		t.Errorf("demo_media не удалена")
	}
	// Пользовательскую группу тоже можно удалить.
	cat2, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{"id": "custom", "matchers": map[string]any{"domains": []any{"custom.example"}}, "ordered_paths": []any{"vpn"}},
		},
		"remove": []any{"demo_media"},
	})
	if err != nil || !cat2.HasGroup("custom") {
		t.Fatalf("compile custom+remove: %v", err)
	}
}

func TestValidationErrors(t *testing.T) {
	bad := []struct {
		name string
		raw  any
	}{
		{"не объект", "vpn"},
		{"версия", map[string]any{"version": 2}},
		{"неизвестный механизм", map[string]any{"groups": []any{
			map[string]any{"id": "demo_media", "ordered_paths": []any{"shell"}},
		}}},
		{"shell в пути", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn; rm -rf /"}},
		}}},
		{"shell в id", map[string]any{"groups": []any{
			map[string]any{"id": "bad;rm", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"shell в процессе", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"processes": []any{"app;rm"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"пустой id", map[string]any{"groups": []any{
			map[string]any{"id": "", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"пустой ordered_paths", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{}},
		}}},
		{"нет matchers", map[string]any{"groups": []any{
			map[string]any{"id": "x", "ordered_paths": []any{"vpn"}},
		}}},
		{"пустые matchers", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный домен", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"http://bad domain"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный суффикс", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"suffixes": []any{"*.bad.example"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный ip", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"ips": []any{"999.1.1.1"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный cidr", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"cidrs": []any{"10.0.0.0/99"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный протокол", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"protocols": []any{"icmp"}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный порт", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"ports": []any{0}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"мусорный игровой порт", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"game_ports": []any{80}}, "ordered_paths": []any{"vpn"}},
		}}},
		{"лишнее поле", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}, "shell": "rm"},
		}}},
		{"fallback не из цепочки", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}, "fallback": "direct"},
		}}},
		{"нельзя менять класс привязанной группы", map[string]any{"groups": []any{
			map[string]any{"id": "youtube", "class": "messenger"},
		}}},
		{"удалить legacy", map[string]any{"remove": []any{"youtube"}}},
		{"удалить неизвестную", map[string]any{"remove": []any{"nope"}}},
		{"дубликат группы", map[string]any{"groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}},
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"y.example"}}, "ordered_paths": []any{"vpn"}},
		}}},
	}
	for _, tc := range bad {
		if _, err := Compile(tc.raw); err == nil {
			t.Errorf("%s: ошибки нет", tc.name)
		}
	}
}
