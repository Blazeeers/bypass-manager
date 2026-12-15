package transfer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// exportInput — профиль с настройками, маршрутами и секретами.
func exportInput() map[string]any {
	return map[string]any{
		"xray_links":        "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a",
		"xray_subscription": "https://example.invalid/sub.txt",
		"routing_mode":      "all",
		"xray_routes":       map[string]any{"a.example": "direct", "b.example": map[string]any{"route": "proxy", "server": "srv1"}},
		"subscription_url":  "https://example.invalid/omarchy.txt",
		"youtube_via_vpn":   true,
		"unknown_setting":   "x",
	}
}

// TestExport_Deterministic — повторные прогоны экспорта семантически
// совпадают (JSON-ключи сортируются, списки детерминированы; Q4-P05).
func TestExport_Deterministic(t *testing.T) {
	known := []string{"xray_links", "xray_subscription", "routing_mode", "xray_routes", "youtube_via_vpn", "unknown_setting"}
	cfg := exportInput()
	first, err := json.Marshal(map[string]any{
		"settings": SettingsFrom(cfg, false, known),
		"routes":   RoutesForExport(cfg, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		got, err := json.Marshal(map[string]any{
			"settings": SettingsFrom(exportInput(), false, known),
			"routes":   RoutesForExport(exportInput(), false),
		})
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(first) {
			t.Fatalf("повторный экспорт расходится:\n%s\n%s", first, got)
		}
	}
}

// TestExport_InputUntouched — экспорт не изменяет исходные данные
// (экспорт в временный каталог не трогает оригинал; Q4-P05).
func TestExport_InputUntouched(t *testing.T) {
	known := []string{"xray_links", "routing_mode", "xray_routes", "youtube_via_vpn"}
	cfg := exportInput()
	before, _ := json.Marshal(cfg)
	_ = SettingsFrom(cfg, false, known)
	_ = RoutesForExport(cfg, false)
	after, _ := json.Marshal(cfg)
	if !reflect.DeepEqual(before, after) || string(before) != string(after) {
		t.Errorf("вход изменён экспортом:\n%s\n%s", before, after)
	}
	// Запись экспорта в временный каталог не трогает оригинальный.
	dir := t.TempDir()
	original := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(original, []byte(`{"keep":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(RoutesForExport(cfg, false))
	if err := os.WriteFile(filepath.Join(dir, "export.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(original)
	if err != nil || string(data) != `{"keep":true}` {
		t.Errorf("оригинал изменён: %q, %v", data, err)
	}
}

// TestExport_SecretsSeparation — секреты не покидают разрешённый список:
// safe-режим SettingsFrom исключает SecretKeys (xray_links,
// xray_subscription); includeSecrets — включает. OmarchySecretKeys —
// отдельный список для omarchy-экспорта (Q4-P05).
func TestExport_SecretsSeparation(t *testing.T) {
	known := []string{"xray_links", "xray_subscription", "routing_mode", "xray_routes", "youtube_via_vpn"}
	cfg := exportInput()
	safe := SettingsFrom(cfg, false, known)
	for _, key := range SecretKeys {
		if _, ok := safe[key]; ok {
			t.Errorf("safe-режим оставил секрет %q", key)
		}
	}
	if _, ok := safe["routing_mode"]; !ok {
		t.Error("safe-режим потерял нечувствительную настройку")
	}
	full := SettingsFrom(cfg, true, known)
	for _, key := range SecretKeys {
		if _, ok := full[key]; !ok {
			t.Errorf("includeSecrets не включил %q", key)
		}
	}
	// Значения секретов и имён серверов не встречаются в safe-выводе (JSON).
	raw, _ := json.Marshal(map[string]any{"settings": safe, "routes": RoutesForExport(cfg, false)})
	for _, secret := range []string{"vless://", "example.invalid/sub.txt", "srv1"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("секрет %q в safe-выводе: %s", secret, raw)
		}
	}
	// Список omarchy-секретов объявлен и не пуст (для omarchy-экспорта).
	if len(OmarchySecretKeys) == 0 {
		t.Error("OmarchySecretKeys пуст")
	}
}
