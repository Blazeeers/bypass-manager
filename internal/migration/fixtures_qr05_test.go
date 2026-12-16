package migration

import "testing"

// QR05: синтетические фикстуры старых приложений — кириллица и пробелы
// (tray) и конфликтующие настройки (omarchy): новая запись приоритетнее
// legacy, значение с пробелами и кириллицей сохраняется без изменений.

func TestMigrationCyrillicSpacesFixture(t *testing.T) {
	cfg := loadFixture(t, "tray-2.0.3.1-cyrillic.json")
	after := ApplyIdempotent(cfg, false)
	if after["theme_mode"] != "тёмная" {
		t.Errorf("theme_mode = %v, хотим «тёмная» (кириллица сохранена)", after["theme_mode"])
	}
	if after["zapret_dir"] != "C:\\Program Files\\zapret dir" {
		t.Errorf("zapret_dir = %v, путь с пробелами потерян", after["zapret_dir"])
	}
	if _, ok := after["theme"]; ok {
		t.Error("legacy-ключ theme не удалён")
	}
	if after["desired_mode"] != "normal" {
		t.Errorf("desired_mode = %v", after["desired_mode"])
	}
	// Повторная миграция уже мигрированного конфига стабильна (правило
	// §12.1 при alreadyMigrated=true материализует auto_update_components
	// один раз; далее результат неизменен).
	second := ApplyIdempotent(after, true)
	third := ApplyIdempotent(second, true)
	if JSONNorm(third) != JSONNorm(second) {
		t.Errorf("повторная миграция нестабильна:\n%s\n%s", JSONNorm(third), JSONNorm(second))
	}
}

func TestMigrationConflictFixture(t *testing.T) {
	cfg := loadFixture(t, "omarchy-4.1.2-conflict.json")
	after := ApplyIdempotent(cfg, false)
	// Новая запись приоритетнее: legacy-пара refilter/refilter_enabled не
	// перетирает уже заданный blocked_list_enabled.
	if after["blocked_list_enabled"] != true {
		t.Errorf("blocked_list_enabled = %v, хотим true (новая запись сохранена)", after["blocked_list_enabled"])
	}
	if after["theme_mode"] != "light" {
		t.Errorf("theme_mode = %v, хотим light (новая запись сохранена)", after["theme_mode"])
	}
	if _, ok := after["refilter"]; ok {
		t.Error("legacy-ключ refilter не удалён")
	}
	if _, ok := after["refilter_enabled"]; ok {
		t.Error("legacy-ключ refilter_enabled не удалён")
	}
	if _, ok := after["theme"]; ok {
		t.Error("legacy-ключ theme не удалён")
	}
	// Анализ без записи показывает конфликт как изменения; вход уже содержит
	// новые записи — автоматический возврат остановлен с объяснением.
	report := Analyze(cfg, false)
	if report.Allowed {
		t.Errorf("rollback_allowed = true при новых записях: %v", report)
	}
	if report.Risk == "" {
		t.Error("остановка возврата без объяснения")
	}
	if len(report.Changes) == 0 {
		t.Errorf("Changes пусты при конфликте: %v", report)
	}
	// Возврат остановлен: новые записи присутствуют.
	allowed, reason := RollbackPolicy(after)
	if allowed {
		t.Error("возврат разрешён при новых записях")
	}
	if reason == "" {
		t.Error("остановка возврата без объяснения")
	}
}
