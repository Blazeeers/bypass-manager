// Применение миграции (карточка F04): идемпотентный перенос старых ключей
// конфигурации в новые поверх атомов F03. Backup — до записи (вызывающей
// стороной через Fs); здесь — чистое преобразование old → new.
//
// Идемпотентность: повторное применение к уже мигрированному конфигу даёт
// тот же результат (новые ключи не переписываются, старые — игнорируются).
package migration

import (
	"reflect"
	"sort"
)

// ApplyIdempotent — применить миграцию к конфигу (old → new), идемпотентно.
// Переносит задокументированные старые ключи в новые:
//   - auto_update_components → правило §12.1 (MigrateAutoUpdate);
//   - refilter / refilter_enabled → blocked_list_enabled (LEGACY_KEYS omarchy);
//   - theme → theme_mode (миграция tray при чтении).
//
// Новые ключи имеют приоритет: если новый ключ уже задан — старый игнорируется.
func ApplyIdempotent(cfg map[string]any, alreadyMigrated bool) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}

	// auto_update_components: правило §12.1 (зависит от already_migrated).
	if raw, present := out["auto_update_components"]; present || alreadyMigrated {
		val, note := MigrateAutoUpdate(raw, present, alreadyMigrated)
		out["auto_update_components"] = val
		_ = note // заметка — дело вызывающего (журнал/предупреждение)
	}

	// refilter / refilter_enabled → blocked_list_enabled (LEGACY_KEYS).
	// Новый ключ приоритетнее: если blocked_list_enabled уже задан — не трогаем.
	// Legacy-ключи удаляются: «в новый файл они не попадают» (эталон omarchy).
	if _, hasNew := out["blocked_list_enabled"]; !hasNew {
		for _, legacy := range []string{"refilter", "refilter_enabled"} {
			if v, ok := out[legacy]; ok {
				out["blocked_list_enabled"] = Truthy(v)
				break
			}
		}
	}
	delete(out, "refilter")
	delete(out, "refilter_enabled")

	// theme → theme_mode (tray: прежний ключ мигрирует при чтении); theme удаляется.
	if _, hasNew := out["theme_mode"]; !hasNew {
		if v, ok := out["theme"]; ok {
			out["theme_mode"] = v
		}
	}
	delete(out, "theme")

	return out
}

// MigrateNotes — заметки миграции (что перенесено) для журнала вызывающего.
func MigrateNotes(cfg map[string]any) []string {
	var notes []string
	if _, ok := cfg["refilter"]; ok {
		notes = append(notes, "refilter → blocked_list_enabled")
	}
	if _, ok := cfg["refilter_enabled"]; ok {
		notes = append(notes, "refilter_enabled → blocked_list_enabled")
	}
	if _, ok := cfg["theme"]; ok {
		notes = append(notes, "theme → theme_mode")
	}
	return notes
}

// IsMigrated — конфигурация уже в новом виде (нет устаревших ключей).
func IsMigrated(cfg map[string]any) bool {
	for _, legacy := range []string{"refilter", "refilter_enabled", "theme"} {
		if _, ok := cfg[legacy]; ok {
			return false
		}
	}
	// theme_mode присутствует (если theme был) — признак миграции.
	return true
}

// newKeys — ключи, существующие ТОЛЬКО в новой схеме: их наличие означает
// новые записи (созданные миграцией или пользователем после неё).
// auto_update_components сюда не входит: он есть и в старой схеме, его
// наличие не признак новых данных.
var newKeys = []string{"blocked_list_enabled", "theme_mode"}

// MigrationReport — отчёт анализа (Q4-P06): изменения, заметки и риск
// возврата. Запись профиля не выполняется.
type MigrationReport struct {
	Changes []string `json:"changes"` // добавленные/удалённые/изменённые ключи
	Notes   []string `json:"notes"`   // что переносится
	Risk    string   `json:"risk"`    // политика возврата
	Allowed bool     `json:"rollback_allowed"`
}

// Analyze — режим анализа: что миграция изменила бы и какие риски несёт.
// Профиль не изменяется (вход не копируется наружу и не мутируется).
func Analyze(cfg map[string]any, alreadyMigrated bool) MigrationReport {
	report := MigrationReport{}
	report.Notes = MigrateNotes(cfg)
	migrated := ApplyIdempotent(cfg, alreadyMigrated)
	for key, value := range migrated {
		old, ok := cfg[key]
		if !ok {
			report.Changes = append(report.Changes, "добавлен: "+key)
			continue
		}
		if !reflect.DeepEqual(old, value) {
			report.Changes = append(report.Changes, "изменён: "+key)
		}
	}
	for key := range cfg {
		if _, ok := migrated[key]; !ok {
			report.Changes = append(report.Changes, "удалён: "+key)
		}
	}
	sort.Strings(report.Changes)
	report.Allowed, report.Risk = RollbackPolicy(cfg)
	return report
}

// RollbackPolicy — политика возврата §3.3 (GO-PLAN): после открытия записи
// возврат разрешён только при совместимой схеме или проверенном обратном
// преобразовании без потери новых данных. Если миграция применена (есть новые
// записи) — автоматический возврат остановлен: обе копии сохраняются, путь
// восстановления — резервная копия (документированный, до потери данных).
func RollbackPolicy(cfg map[string]any) (bool, string) {
	for _, key := range newKeys {
		if _, ok := cfg[key]; ok {
			return false, "миграция применена (новые записи): автоматический возврат остановлен — " +
				"путь восстановления: резервная копия до миграции (обе копии сохраняются)"
		}
	}
	return true, "схема совместима: новых записей нет — возврат разрешён"
}
