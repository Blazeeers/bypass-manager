package transfer

import (
	"reflect"
	"strings"
	"testing"
)

func TestSettingsFrom(t *testing.T) {
	cfg := map[string]any{
		"routing_mode":      "all",
		"xray_links":        "vless://secret",
		"xray_subscription": "https://sub",
		"xray_routes":       map[string]any{},
		"unknown":           1,
	}
	safe := SettingsFrom(cfg, false, []string{"routing_mode", "xray_links", "xray_subscription", "xray_routes"})
	if safe["routing_mode"] != "all" {
		t.Errorf("известный ключ: %v", safe)
	}
	if _, ok := safe["xray_links"]; ok {
		t.Error("секрет не должен попадать в safe-режиме")
	}
	if _, ok := safe["xray_routes"]; ok {
		t.Error("routes — отдельной секцией")
	}
	if _, ok := safe["unknown"]; ok {
		t.Error("неизвестные ключи не переносятся")
	}
	full := SettingsFrom(cfg, true, []string{"xray_links"})
	if full["xray_links"] != "vless://secret" {
		t.Error("full-режим с секретами")
	}
}

func TestRoutesForExport(t *testing.T) {
	cfg := map[string]any{
		"xray_routes": map[string]any{
			"example.com": map[string]any{"route": "proxy", "server": "srv1"},
			"test.com":    "direct",
		},
	}
	full := RoutesForExport(cfg, true)
	obj, ok := full["example.com"].(map[string]any)
	if !ok || obj["server"] != "srv1" {
		t.Errorf("full: объект с сервером: %v", full["example.com"])
	}
	safe := RoutesForExport(cfg, false)
	if safe["example.com"] != "proxy" {
		t.Errorf("safe: только маршрут: %v", safe["example.com"])
	}
	if safe["test.com"] != "direct" {
		t.Errorf("safe: direct: %v", safe["test.com"])
	}
}

func TestCoerceSetting(t *testing.T) {
	if ok, v, _, _ := CoerceSetting("true", false); !ok || v != true {
		t.Errorf("bool из строки: %v %v", ok, v)
	}
	if ok, v, _, _ := CoerceSetting("443", 0); !ok || v != 443 {
		t.Errorf("int из строки: %v %v", ok, v)
	}
	if ok, _, reason, _ := CoerceSetting("abc", 0); ok || reason == "" {
		t.Error("мусор в числовом ключе — отказ")
	}
	ok, kept, _, dropped := CoerceSetting([]any{"a", 5, "b"}, []string{})
	if !ok || !reflect.DeepEqual(kept, []string{"a", "b"}) || dropped != 1 {
		t.Errorf("список строк: %v %v %v", ok, kept, dropped)
	}
}

func TestModeSetting(t *testing.T) {
	if ModeSetting("all") != "all" || ModeSetting("BLOCKED") != "blocked" {
		t.Error("известные режимы")
	}
	if ModeSetting("мусор") != "" {
		t.Error("неизвестный режим — отказ (пустая строка)")
	}
	if ModeSetting(42) != "" {
		t.Error("не-строка — отказ")
	}
}

func TestDecode(t *testing.T) {
	data, size, errStr := Decode(`{"a": 1}`)
	if errStr != "" || data["a"] != float64(1) || size <= 0 {
		t.Errorf("валидный JSON: %v %d %q", data, size, errStr)
	}
	if _, _, errStr := Decode(`{битый`); errStr != "invalid_json" {
		t.Errorf("битый JSON: %q", errStr)
	}
	if _, _, errStr := Decode(`[1,2]`); errStr != "invalid_payload" {
		t.Errorf("не объект: %q", errStr)
	}
	if _, _, errStr := Decode(strings.Repeat("x", MaxBytes+1)); errStr != "payload_too_large" {
		t.Errorf("слишком большой: %q", errStr)
	}
	if _, _, errStr := Decode(42); errStr != "invalid_payload" {
		t.Errorf("не вход: %q", errStr)
	}
}

func TestCountLinks(t *testing.T) {
	text := "vless://abc@host test.com trojan://x ss://y"
	if CountLinks(text) != 3 {
		t.Errorf("ссылки: %d", CountLinks(text))
	}
	nested := map[string]any{"list": []any{"vmess://a", map[string]any{"s": "ss://b"}}}
	if CountLinks(nested) != 2 {
		t.Errorf("рекурсивно: %d", CountLinks(nested))
	}
	if CountLinks(42) != 0 {
		t.Error("скаляр — 0")
	}
}

func TestCoerceOmarchy(t *testing.T) {
	if ok, v, _, _ := Coerce([]any{map[string]any{"id": "a"}}, []string{}); !ok ||
		len(v.([]map[string]any)) != 1 {
		t.Errorf("список объектов: %v", v)
	}
	if ok, _, reason, _ := Coerce([]any{"Office"}, []string{}); ok || reason == "" {
		t.Error("список без объектов — мусор, не «очистить всё»")
	}
	if ok, _, _, _ := Coerce([]any{}, []string{}); !ok {
		t.Error("пустой список очищает")
	}
	if ok, v, _, _ := Coerce("  x  ", ""); !ok || v != "x" {
		t.Errorf("строка обрезается: %q", v)
	}
	if ok, v, _, _ := Coerce(nil, nil); !ok || v != nil {
		t.Error("None-умолчание принимает всё")
	}
}

func TestRoutingConflicts(t *testing.T) {
	old := []any{
		map[string]any{"id": "p1", "enabled": true, "domains": []any{"a.com"}, "path": "/x"},
		map[string]any{"id": "p2", "enabled": true, "domains": []any{"b.com"}, "path": "/y"},
		map[string]any{"id": "p3", "enabled": false, "domains": []any{"c.com"}},
	}
	newProfiles := []any{
		map[string]any{"id": "p1", "enabled": true, "domains": []any{"z.com"}, "path": "/x"},
		map[string]any{"id": "p2", "enabled": true, "domains": []any{"b.com"}, "path": "/y"},
		map[string]any{"id": "p3", "enabled": true, "domains": []any{"c.com"}},
	}
	conflicts := EnabledRoutingConflicts(old, newProfiles)
	if len(conflicts) != 1 || conflicts[0] != "p1" {
		t.Errorf("конфликт у p1 (домены изменились): %v", conflicts)
	}
}

func TestFailReport(t *testing.T) {
	rep := FailReport("bad_format", map[string]any{"format": "v2"})
	if rep["ok"] != false || rep["error"] != "bad_format" || rep["format"] != "v2" {
		t.Errorf("отчёт: %v", rep)
	}
	if rep["secrets_included"] != false || len(rep["applied"].([]string)) != 0 {
		t.Errorf("отчёт по умолчанию: %v", rep)
	}
}
