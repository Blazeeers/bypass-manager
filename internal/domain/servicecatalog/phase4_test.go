package servicecatalog

import (
	"reflect"
	"testing"
)

// Приёмка 4: вымышленная группа с тремя путями добавляется данными, без Go-кода.
func TestCatalogDataDrivenThreePaths(t *testing.T) {
	cat, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            "stream_three",
				"name":          "Three",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"three.example"}},
				"ordered_paths": []any{"zapret", "tgws", "vpn"},
				"fallback":      "vpn",
				"probe_policy":  map[string]any{"paths": []any{"direct", "zapret", "vpn"}},
			},
			map[string]any{
				"id":            "stream_three_renamed",
				"name":          "Three",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"three.example"}},
				"ordered_paths": []any{"zapret", "tgws", "vpn"},
				"fallback":      "vpn",
				"probe_policy":  map[string]any{"paths": []any{"direct", "zapret", "vpn"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	g := groupByID(t, cat, "stream_three")
	if !reflect.DeepEqual(g.OrderedPaths, []string{"zapret", "tgws", "vpn"}) || g.Fallback != "vpn" {
		t.Fatalf("три пути не сохранены: %+v", g)
	}
	r := groupByID(t, cat, "stream_three_renamed")
	if !reflect.DeepEqual(g.Matchers, r.Matchers) || !reflect.DeepEqual(g.OrderedPaths, r.OrderedPaths) || g.Fallback != r.Fallback {
		t.Errorf("переименование ID изменило правило: %+v vs %+v", g, r)
	}
}

// Приёмка 4: встроенную группу можно переопределить данными, убрать старый
// домен и откатить каталог к встроенному состоянию.
func TestOverrideBuiltinGroupRemovesOldDomainAndRollsBack(t *testing.T) {
	base, err := Compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(base.Domains("youtube"), "youtube.com") {
		t.Fatalf("ожидался встроенный домен youtube.com в %v", base.Domains("youtube"))
	}
	over, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            "youtube",
				"matchers":      map[string]any{"domains": []any{"video.example"}},
				"ordered_paths": []any{"vpn", "direct"},
				"fallback":      "direct",
			},
		},
	})
	if err != nil {
		t.Fatalf("override youtube: %v", err)
	}
	g := groupByID(t, over, "youtube")
	if !reflect.DeepEqual(g.OrderedPaths, []string{"vpn", "direct"}) || g.Fallback != "direct" {
		t.Errorf("цепочка не переопределена: %+v", g)
	}
	if containsString(over.Domains("youtube"), "youtube.com") {
		t.Errorf("старый домен youtube.com остался после переопределения матчеров: %v", over.Domains("youtube"))
	}
	if g.DomainSource != "" || g.DomainTree {
		t.Errorf("старый domain_source не сброшен: %+v", g)
	}
	back, err := Compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, base) {
		t.Errorf("откат к builtin не совпал")
	}
}

// Приёмка 4: цепочка legacy-группы (telegram) меняется данными каталога.
func TestOverrideLegacyMessengerChainAllowed(t *testing.T) {
	cat, err := Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{"id": "telegram", "ordered_paths": []any{"xray"}},
		},
	})
	if err != nil {
		t.Fatalf("override telegram: %v", err)
	}
	g := groupByID(t, cat, "telegram")
	if !reflect.DeepEqual(g.OrderedPaths, []string{"xray"}) || g.Fallback != "xray" {
		t.Errorf("telegram = %+v", g)
	}
}
