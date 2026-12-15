package migration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// F2-01: повреждённый и нового формата наборы. Разбор повреждённого файла —
// явная ошибка; профиль нового формата — неизвестные поля сохраняются,
// legacy-ключи не перетирают новые записи, тихой подмены нет.

func TestMigrationCorruptFixture(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "migrations", "omarchy-4.1.2-corrupt.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("фикстура: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err == nil {
		t.Fatal("повреждённый файл разобран без ошибки — тихая подмена допустима")
	}
	// Частичный разбор не даёт профиля: пустая карта не создаётся.
	if cfg != nil {
		t.Errorf("разбор вернул непустой профиль: %v", cfg)
	}
}

func TestMigrationNewerFormatFixture(t *testing.T) {
	cfg := loadFixture(t, "omarchy-9.9.9-newer.json")
	after := ApplyIdempotent(cfg, false)
	// Новые записи имеют приоритет: legacy-ключ refilter их не перетирает.
	if after["blocked_list_enabled"] != false {
		t.Errorf("blocked_list_enabled = %v, хотим false (новая запись сохранена)", after["blocked_list_enabled"])
	}
	if after["theme_mode"] != "auto" {
		t.Errorf("theme_mode = %v, хотим auto", after["theme_mode"])
	}
	// Legacy-ключи удалены.
	if _, ok := after["refilter"]; ok {
		t.Error("legacy-ключ refilter не удалён")
	}
	// Незнакомые поля нового формата сохранены.
	if after["telemetry_endpoint"] != "https://example.invalid/telemetry" {
		t.Errorf("telemetry_endpoint = %v", after["telemetry_endpoint"])
	}
	if after["schema"] == nil {
		t.Error("schema потерян")
	}
	// Возврат остановлен: новые записи присутствуют.
	allowed, reason := RollbackPolicy(after)
	if allowed {
		t.Error("возврат разрешён при новых записях")
	}
	if reason == "" {
		t.Error("остановка возврата без объяснения")
	}
	// Повторный запуск стабилен и не теряет данные.
	second := ApplyIdempotent(after, true)
	third := ApplyIdempotent(second, true)
	if JSONNorm(third) != JSONNorm(second) {
		t.Errorf("повторная миграция не стабильна:\n%s\n%s", JSONNorm(third), JSONNorm(second))
	}
	if second["blocked_list_enabled"] != false || second["theme_mode"] != "auto" {
		t.Errorf("повторная миграция изменила новые записи: %v", second)
	}
}
