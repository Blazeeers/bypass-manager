package migration

import (
	"reflect"
	"strings"
	"testing"
)

// TestTrayConfigFull — полный синтетический конфиг Tray: ключи ядра валидны,
// legacy-списки слиты в xray_routes, устаревшие и неизвестные ключи — в notes.
func TestTrayConfigFull(t *testing.T) {
	raw := loadFixture(t, "tray-routing-full.json")
	patch, notes, err := TrayConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"routing_mode":    "all",
		"telegram_mode":   "tgws",
		"droute_enabled":  true,
		"zapret_user_off": false,
		"youtube_via_vpn": true,
		"discord_via":     "vpn",
		"tun_enabled":     false,
	}
	for key, wantVal := range want {
		if !reflect.DeepEqual(patch[key], wantVal) {
			t.Errorf("patch[%s] = %v, хотим %v", key, patch[key], wantVal)
		}
	}
	// xray_port из JSON — float64; значение валидно и сохранено.
	if patch["xray_port"] != float64(12334) {
		t.Errorf("patch[xray_port] = %v, хотим 12334", patch["xray_port"])
	}
	// xray_routes: extra→proxy, direct→direct, существующие маршруты сохранены.
	// Канонический вид — map[string]any (совместим с settings.patch).
	routes, ok := patch["xray_routes"].(map[string]any)
	if !ok {
		t.Fatalf("xray_routes не map[string]any: %T", patch["xray_routes"])
	}
	wantRoutes := map[string]any{
		"extra.example.com":  "proxy",
		"more.example.com":   "proxy",
		"direct.example.com": "direct",
		"routes.example.com": "direct",
	}
	if !reflect.DeepEqual(routes, wantRoutes) {
		t.Errorf("xray_routes = %v, хотим %v", routes, wantRoutes)
	}
	// Notes: устаревшие ключи отброшены, неизвестные (включая Tray-специфичные) — в notes.
	joined := strings.Join(notes, "\n")
	for _, want := range []string{
		"discord_switch_on_zapret", "blocked_list_enabled",
		"unknown_key", "zapret_dir", "youtube_ws_mode",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes не содержат %q: %v", want, notes)
		}
	}
	// Устаревшие ключи не должны попасть в patch.
	for _, key := range []string{"discord_switch_on_zapret", "blocked_list_enabled", "zapret_dir", "youtube_ws_mode", "unknown_key"} {
		if _, exists := patch[key]; exists {
			t.Errorf("ключ %s не должен быть в patch", key)
		}
	}
}

// TestTrayConfigIdempotent — повторный прогон по patch не изменяет его
// (все ключи уже валидны, xray_routes нормализован, legacy/unknown нет).
func TestTrayConfigIdempotent(t *testing.T) {
	raw := loadFixture(t, "tray-routing-full.json")
	first, _, err := TrayConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	second, notes, err := TrayConfig(first)
	if err != nil {
		t.Fatal(err)
	}
	if JSONNorm(second) != JSONNorm(first) {
		t.Errorf("идемпотентность нарушена:\n%s\n%s", JSONNorm(second), JSONNorm(first))
	}
	if len(notes) != 0 {
		t.Errorf("повторный прогон дал заметки: %v", notes)
	}
}

// TestTrayConfigInvalidValue — невалидное значение ключа ядра → заметка, не patch.
func TestTrayConfigInvalidValue(t *testing.T) {
	patch, notes, err := TrayConfig(map[string]any{"xray_port": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := patch["xray_port"]; exists {
		t.Errorf("невалидный xray_port попал в patch: %v", patch)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "xray_port") {
		t.Errorf("notes = %v, хотим про xray_port", notes)
	}
}

// TestTrayConfigLegacyListNotArray — legacy-список не массив → заметка, пропуск.
func TestTrayConfigLegacyListNotArray(t *testing.T) {
	patch, notes, err := TrayConfig(map[string]any{"xray_extra_domains": "not-a-list"})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := patch["xray_routes"]; exists {
		t.Errorf("xray_routes не должен создаваться: %v", patch)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "xray_extra_domains") {
		t.Errorf("notes = %v, хотим про xray_extra_domains", notes)
	}
}
