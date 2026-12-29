package daemon

import (
	"encoding/json"
	"testing"
)

// TestProfilesIsolation — F3-03: профили разных пользователей/каталогов
// независимы: изменение одного не затрагивает другой.
func TestProfilesIsolation(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	sA, err := NewServer(dirA)
	if err != nil {
		t.Fatal(err)
	}
	sB, err := NewServer(dirB)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := sA.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-a",
		"patch":               map[string]any{"mode": "all"},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	outA, e := sA.dispatch("settings.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if settings, _ := outA["settings"].(map[string]any); settings["mode"] != "all" {
		t.Errorf("профиль A: %v", outA)
	}
	outB, e := sB.dispatch("settings.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if settings, _ := outB["settings"].(map[string]any); len(settings) != 2 || settings["capture_mode"] != "existing_proxy" || settings["routing_mode"] != "blocked" {
		t.Errorf("профиль B затронут изменениями A: %v", outB)
	}
}
