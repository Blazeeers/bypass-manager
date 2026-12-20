package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// writeTrayDir — временный каталог Tray с config.json (+ опционально state.json).
func writeTrayDir(t *testing.T, config, state map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if state != nil {
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestMigrationTrayNoSeam — шов не подключён (не-Windows) → FEATURE_UNAVAILABLE.
func TestMigrationTrayNoSeam(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("migration.tray.plan", map[string]any{}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Errorf("plan: %v, хотим FEATURE_UNAVAILABLE", e)
	}
	if _, e := s.dispatch("migration.tray.apply", map[string]any{"operation_id": "op-x", "expected_config_rev": json.Number("0")}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Errorf("apply: %v, хотим FEATURE_UNAVAILABLE", e)
	}
}

// TestMigrationTrayPlan — план: patch/notes/conflicts; state.json.zapret_user_off
// попадает в patch; устаревшие и неизвестные ключи — в notes, не в patch.
func TestMigrationTrayPlan(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := writeTrayDir(t, map[string]any{
		"routing_mode":             "all",
		"xray_port":                12334,
		"discord_switch_on_zapret": true,
		"unknown_key":              "x",
	}, map[string]any{"zapret_user_off": true})
	s.SetTrayDirFn(func() (string, error) { return dir, nil })
	out, e := s.dispatch("migration.tray.plan", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	patch, _ := out["patch"].(map[string]any)
	if patch["routing_mode"] != "all" {
		t.Errorf("patch.routing_mode = %v, хотим all", patch["routing_mode"])
	}
	if patch["zapret_user_off"] != true {
		t.Errorf("patch.zapret_user_off = %v, хотим true (из state.json)", patch["zapret_user_off"])
	}
	for _, key := range []string{"discord_switch_on_zapret", "unknown_key"} {
		if _, exists := patch[key]; exists {
			t.Errorf("ключ %s не должен быть в patch", key)
		}
	}
	// Свежий сервер: ключей в настройках нет → conflicts пуст.
	if conflicts, ok := out["conflicts"].([]string); ok && len(conflicts) != 0 {
		t.Errorf("conflicts = %v, хотим пусто", conflicts)
	}
}

// TestMigrationTrayPlanConflicts — ключ, отличающийся от текущих настроек,
// попадает в conflicts.
func TestMigrationTrayPlanConflicts(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-seed",
		"patch":               map[string]any{"routing_mode": "blocked"},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	dir := writeTrayDir(t, map[string]any{"routing_mode": "all"}, nil)
	s.SetTrayDirFn(func() (string, error) { return dir, nil })
	out, e := s.dispatch("migration.tray.plan", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	conflicts, _ := out["conflicts"].([]string)
	if len(conflicts) != 1 || conflicts[0] != "routing_mode" {
		t.Errorf("conflicts = %v, хотим [routing_mode]", conflicts)
	}
}

// TestMigrationTrayApply — импорт пишет настройки через путь settings.patch
// (rev растёт), повтор с тем же operation_id идемпотентен (rev не растёт).
func TestMigrationTrayApply(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := writeTrayDir(t, map[string]any{"routing_mode": "all", "xray_port": 12334}, nil)
	s.SetTrayDirFn(func() (string, error) { return dir, nil })
	if _, e := s.dispatch("migration.tray.apply", map[string]any{"operation_id": "op-tray-1", "expected_config_rev": json.Number("0")}); e != nil {
		t.Fatal(e)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Data["routing_mode"] != "all" {
		t.Errorf("routing_mode = %v, хотим all", st.Data["routing_mode"])
	}
	revAfterFirst := st.Revision
	// Повтор с тем же operation_id — переиспользование результата, rev не растёт.
	if _, e := s.dispatch("migration.tray.apply", map[string]any{"operation_id": "op-tray-1", "expected_config_rev": json.Number("0")}); e != nil {
		t.Fatal(e)
	}
	st2, _ := s.store.Load()
	if st2.Revision != revAfterFirst {
		t.Errorf("rev после повтор = %d, хотим %d (идемпотентность)", st2.Revision, revAfterFirst)
	}
}
