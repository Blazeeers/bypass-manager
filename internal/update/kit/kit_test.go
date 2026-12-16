package kit

import (
	"os"
	"path/filepath"
	"testing"
)

func writeKit(t *testing.T, dir string, contents map[string]string) {
	t.Helper()
	for name, data := range contents {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func readKit(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range Programs {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = string(data)
	}
	return out
}

// TestKitReplaceHappy — замена комплекта кандидатом: хэши совпадают,
// резерв сохранён.
func TestKitReplaceHappy(t *testing.T) {
	kitDir, candDir, updates := t.TempDir(), t.TempDir(), t.TempDir()
	c := NewCoordinator(updates, "linux")
	writeKit(t, kitDir, map[string]string{"bypass-manager": "old-mgr", "bypass-ctl": "old-ctl", "bypass-updater": "old-upd"})
	writeKit(t, candDir, map[string]string{"bypass-manager": "new-mgr", "bypass-ctl": "new-ctl", "bypass-updater": "new-upd"})

	hashes, err := c.Install("install", "release", "", kitDir, candDir)
	if err != nil {
		t.Fatal(err)
	}
	got := readKit(t, kitDir)
	if got["bypass-manager"] != "new-mgr" || got["bypass-ctl"] != "new-ctl" || got["bypass-updater"] != "new-upd" {
		t.Fatalf("комплект не заменён: %v", got)
	}
	backup := readKit(t, c.backupDir)
	if backup["bypass-manager"] != "old-mgr" {
		t.Fatalf("резерв не сохранён: %v", backup)
	}
	for _, name := range Programs {
		if hashes[name] == "" {
			t.Fatalf("хэш %s пуст", name)
		}
	}
}

// TestKitReplaceRollbackOnVerifyFail — неполный кандидат (отказ на хэшах
// до любых изменений): комплект не тронут, резерв не нужен.
func TestKitReplaceRollbackOnVerifyFail(t *testing.T) {
	kitDir, candDir, updates := t.TempDir(), t.TempDir(), t.TempDir()
	c := NewCoordinator(updates, "linux")
	writeKit(t, kitDir, map[string]string{"bypass-manager": "old-mgr", "bypass-ctl": "old-ctl", "bypass-updater": "old-upd"})
	// Кандидат без bypass-updater → Hashes(кандидат) ошибка → Replace отказ до switch.
	writeKit(t, candDir, map[string]string{"bypass-manager": "new-mgr", "bypass-ctl": "new-ctl"})

	if _, err := c.Install("install", "release", "", kitDir, candDir); err == nil {
		t.Fatal("ожидался отказ (кандидат неполон)")
	}
	got := readKit(t, kitDir)
	if got["bypass-manager"] != "old-mgr" || got["bypass-ctl"] != "old-ctl" || got["bypass-updater"] != "old-upd" {
		t.Fatalf("комплект изменён при отказе: %v", got)
	}
}

// TestKitRollback — возврат комплекта из резерва.
func TestKitRollback(t *testing.T) {
	kitDir, candDir, updates := t.TempDir(), t.TempDir(), t.TempDir()
	c := NewCoordinator(updates, "linux")
	writeKit(t, kitDir, map[string]string{"bypass-manager": "old-mgr", "bypass-ctl": "old-ctl", "bypass-updater": "old-upd"})
	writeKit(t, candDir, map[string]string{"bypass-manager": "new-mgr", "bypass-ctl": "new-ctl", "bypass-updater": "new-upd"})
	if _, err := c.Install("install", "release", "", kitDir, candDir); err != nil {
		t.Fatal(err)
	}
	if err := c.Rollback("undo", kitDir); err != nil {
		t.Fatal(err)
	}
	got := readKit(t, kitDir)
	if got["bypass-manager"] != "old-mgr" || got["bypass-ctl"] != "old-ctl" || got["bypass-updater"] != "old-upd" {
		t.Fatalf("возврат не восстановил комплект: %v", got)
	}
}
