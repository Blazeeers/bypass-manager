package migration

import (
	"reflect"
	"testing"
)

func TestApplyIdempotent_Refilter(t *testing.T) {
	old := map[string]any{"refilter": "true", "other": 1}
	got := ApplyIdempotent(old, false)
	if got["blocked_list_enabled"] != true {
		t.Errorf("refilter=true → blocked_list_enabled = %v", got["blocked_list_enabled"])
	}
	if got["other"] != 1 {
		t.Error("посторонний ключ потерян")
	}
	// refilter_enabled тоже legacy.
	got2 := ApplyIdempotent(map[string]any{"refilter_enabled": 0}, false)
	if got2["blocked_list_enabled"] != false {
		t.Errorf("refilter_enabled=0 → blocked_list_enabled = %v", got2["blocked_list_enabled"])
	}
}

func TestApplyIdempotent_Theme(t *testing.T) {
	got := ApplyIdempotent(map[string]any{"theme": "dark"}, false)
	if got["theme_mode"] != "dark" {
		t.Errorf("theme → theme_mode = %v", got["theme_mode"])
	}
}

// Новый ключ приоритетнее: если уже задан — старый игнорируется.
func TestApplyIdempotent_NewKeyPriority(t *testing.T) {
	got := ApplyIdempotent(map[string]any{"blocked_list_enabled": true, "refilter": false}, false)
	if got["blocked_list_enabled"] != true {
		t.Errorf("новый ключ перезаписан старым: %v", got["blocked_list_enabled"])
	}
	got2 := ApplyIdempotent(map[string]any{"theme_mode": "auto", "theme": "dark"}, false)
	if got2["theme_mode"] != "auto" {
		t.Errorf("theme_mode перезаписан theme: %v", got2["theme_mode"])
	}
}

// Идемпотентность: повторное применение даёт тот же результат.
func TestApplyIdempotent_Idempotent(t *testing.T) {
	old := map[string]any{"refilter": "yes", "theme": "light", "auto_update_components": true}
	once := ApplyIdempotent(old, false)
	twice := ApplyIdempotent(once, true)
	if !reflect.DeepEqual(once, twice) {
		t.Errorf("не идемпотентно:\nonce  = %v\ntwice = %v", once, twice)
	}
}

func TestApplyIdempotent_AutoUpdate(t *testing.T) {
	// Сохранено true (неразличимо со старым дефолтом), не мигрировано → False + заметка.
	got := ApplyIdempotent(map[string]any{"auto_update_components": true}, false)
	if got["auto_update_components"] != false {
		t.Errorf("auto_update = %v, хотим false (правило §12.1)", got["auto_update_components"])
	}
	// Уже мигрировано — выбор пользователя сохраняется.
	got2 := ApplyIdempotent(map[string]any{"auto_update_components": true}, true)
	if got2["auto_update_components"] != true {
		t.Errorf("already_migrated: auto_update = %v, хотим true", got2["auto_update_components"])
	}
}

func TestIsMigratedAndNotes(t *testing.T) {
	old := map[string]any{"refilter": true, "theme": "dark"}
	if IsMigrated(old) {
		t.Error("старый конфиг помечен как мигрированный")
	}
	notes := MigrateNotes(old)
	if len(notes) != 2 {
		t.Errorf("заметок = %d, хотим 2: %v", len(notes), notes)
	}
	migrated := ApplyIdempotent(old, false)
	if !IsMigrated(migrated) {
		t.Error("мигрированный конфиг не распознан")
	}
}

func TestApplyIdempotent_Nil(t *testing.T) {
	if got := ApplyIdempotent(nil, false); len(got) != 0 {
		t.Errorf("nil = %v, хотим пустой", got)
	}
}
