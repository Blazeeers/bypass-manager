package migration

import (
	"reflect"
	"strings"
	"testing"
)

// TestAnalyze_NoWrite — режим анализа не изменяет профиль; отчёт содержит
// найденные изменения и риск (Q4-P06).
func TestAnalyze_NoWrite(t *testing.T) {
	cfg := map[string]any{"refilter": true, "theme": "dark", "other": 1}
	before := JSONNorm(cfg)
	report := Analyze(cfg, false)
	if after := JSONNorm(cfg); after != before {
		t.Errorf("анализ изменил профиль:\n%s\n%s", before, after)
	}
	if len(report.Changes) == 0 {
		t.Errorf("отчёт без изменений: %v", report.Changes)
	}
	if len(report.Notes) == 0 {
		t.Error("отчёт без заметок")
	}
	if report.Risk == "" {
		t.Error("отчёт без риска возврата")
	}
	// Изменения: добавлены новые ключи, удалены старые.
	joined := ""
	for _, c := range report.Changes {
		joined += c + "\n"
	}
	for _, want := range []string{"добавлен: blocked_list_enabled", "добавлен: theme_mode", "удалён: refilter", "удалён: theme"} {
		if !contains(joined, want) {
			t.Errorf("в изменениях нет %q:\n%s", want, joined)
		}
	}
}

// TestAnalyze_MigratedNoChanges — мигрированный профиль: анализ без
// изменений (Q4-P06).
func TestAnalyze_MigratedNoChanges(t *testing.T) {
	migrated := ApplyIdempotent(map[string]any{"refilter": true, "auto_update_components": true}, false)
	report := Analyze(migrated, true)
	if len(report.Changes) != 0 {
		t.Errorf("мигрированный профиль: изменения %v", report.Changes)
	}
}

// TestRollbackPolicy_ExplicitPath — возврат: новые записи — явный путь
// восстановления через резервную копию; без новых — возврат разрешён
// (Q4-P07).
func TestRollbackPolicy_ExplicitPath(t *testing.T) {
	allowed, reason := RollbackPolicy(map[string]any{"theme_mode": "dark"})
	if allowed {
		t.Error("новые записи: возврат должен быть остановлен")
	}
	if !contains(reason, "резервная копия") {
		t.Errorf("путь восстановления не назван: %s", reason)
	}
	allowed, reason = RollbackPolicy(map[string]any{"theme": "dark"})
	if !allowed {
		t.Errorf("без новых записей возврат разрешён: %s", reason)
	}
}

// TestApply_RepeatedSafe — повторное применение безопасно: результат
// стабилен, новые данные не теряются (Q4-P07).
func TestApply_RepeatedSafe(t *testing.T) {
	cfg := map[string]any{"refilter": true, "theme_mode": "auto", "theme": "dark"}
	once := ApplyIdempotent(cfg, false)
	twice := ApplyIdempotent(once, false)
	if !reflect.DeepEqual(once, twice) {
		t.Errorf("повторное применение изменило результат:\n%v\n%v", once, twice)
	}
	if once["theme_mode"] != "auto" {
		t.Errorf("новая запись theme_mode потеряна: %v", once["theme_mode"])
	}
	if once["blocked_list_enabled"] != true {
		t.Errorf("перенос refilter не выполнен: %v", once["blocked_list_enabled"])
	}
}

func contains(s, sub string) bool {
	return strings.Contains(s, sub)
}
