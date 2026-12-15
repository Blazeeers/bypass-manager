package daemon

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestSettingsGetPatch — чтение и патч настроек (Q4-G02): ревизия,
// STALE_REVISION, идемпотентность по operation_id, маскирование секретов.
func TestSettingsGetPatch(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Пустые настройки.
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["config_rev"] != 0 {
		t.Errorf("config_rev = %v, хотим 0", out["config_rev"])
	}
	if settings, _ := out["settings"].(map[string]any); len(settings) != 0 {
		t.Errorf("settings = %v, хотим пусто", out["settings"])
	}

	// Патч с верной ревизией.
	patch := map[string]any{
		"operation_id":        "op-settings-1",
		"patch":               map[string]any{"mode": "all", "api_key": "secret-value-123456"},
		"expected_config_rev": json.Number("0"),
	}
	out, e = s.dispatch("settings.patch", patch)
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("config_rev = %v, хотим 1", out["config_rev"])
	}

	// Чтение: значение видно, секрет маскируется.
	out, e = s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if settings["mode"] != "all" {
		t.Errorf("mode = %v", settings["mode"])
	}
	if settings["api_key"] != maskedSettings {
		t.Errorf("api_key = %v, хотим маскирование", settings["api_key"])
	}

	// Устаревшая ревизия: STALE_REVISION.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-settings-2",
		"patch":               map[string]any{"mode": "blocked"},
		"expected_config_rev": json.Number("0"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("ожидался STALE_REVISION: %v", e)
	}

	// Повтор с тем же ключом: тот же результат, эффект не удваивается.
	out, e = s.dispatch("settings.patch", patch)
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("повтор: config_rev = %v, хотим 1", out["config_rev"])
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия хранилища = %d, хотим 1 (повтор без эффекта)", st.Revision)
	}

	// Тот же ключ с иным патчем: OPERATION_CONFLICT.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-settings-1",
		"patch":               map[string]any{"mode": "tun"},
		"expected_config_rev": json.Number("1"),
	}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Errorf("ожидался OPERATION_CONFLICT: %v", e)
	}
}

// revOf — config_rev из результата (прямой ответ — int, повтор из журнала —
// число JSON).
func revOf(t *testing.T, out map[string]any) int {
	t.Helper()
	switch v := out["config_rev"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	t.Fatalf("config_rev: %T %v", out["config_rev"], out["config_rev"])
	return 0
}

// TestSettingsGetKeys — фильтр ключей (Q4-G02).
func TestSettingsGetKeys(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-keys",
		"patch":               map[string]any{"a": 1, "b": 2},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("settings.get", map[string]any{"keys": []any{"a"}})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if len(settings) != 1 || settings["a"] != float64(1) && settings["a"] != int(1) {
		t.Errorf("keys-фильтр: %v", settings)
	}
}
