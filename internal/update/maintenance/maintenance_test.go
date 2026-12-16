package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupOwnDirsOnly(t *testing.T) {
	base := t.TempDir()
	own := filepath.Join(base, "updates")
	foreign := filepath.Join(base, "other")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(own, "leftover.tmp"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(foreign, "keep.txt"), []byte("x"), 0o644)

	c := NewCleaner([]string{own}, nil, 3)
	results := c.Cleanup()
	if len(results) != 1 {
		t.Fatalf("результатов = %d, хотим 1 (чужой каталог игнорируется)", len(results))
	}
	if results[0].State != StateCleaned {
		t.Errorf("состояние = %s", results[0].State)
	}
	if _, err := os.Stat(filepath.Join(foreign, "keep.txt")); err != nil {
		t.Error("чужой файл тронут")
	}
	if _, err := os.Stat(filepath.Join(own, "leftover.tmp")); !os.IsNotExist(err) {
		t.Error("остаток не удалён")
	}
}

func TestCleanupProtected(t *testing.T) {
	base := t.TempDir()
	own := filepath.Join(base, "updates")
	os.MkdirAll(own, 0o755)
	active := filepath.Join(own, "2.0.0")
	os.MkdirAll(active, 0o755)
	os.WriteFile(filepath.Join(active, "app.exe"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(own, "old.tmp"), []byte("x"), 0o644)

	c := NewCleaner([]string{own}, []string{active}, 3)
	results := c.Cleanup()
	states := map[string]string{}
	for _, r := range results {
		states[filepath.Base(r.Path)] = r.State
	}
	if states["2.0.0"] != StateProtected {
		t.Errorf("защищённое поколение: %v", states)
	}
	if states["old.tmp"] != StateCleaned {
		t.Errorf("остаток удалён: %v", states)
	}
	if _, err := os.Stat(filepath.Join(active, "app.exe")); err != nil {
		t.Error("защищённые файлы тронуты")
	}
}

func TestCleanupRetryExhausted(t *testing.T) {
	base := t.TempDir()
	own := filepath.Join(base, "updates")
	os.MkdirAll(own, 0o755)
	locked := filepath.Join(own, "locked.tmp")
	os.WriteFile(locked, []byte("x"), 0o644)

	c := NewCleaner([]string{own}, nil, 3)
	attempts := 0
	c.SetRemove(func(path string) error {
		attempts++
		return errors.New("файл заблокирован")
	})
	results := c.Cleanup()
	if attempts != 3 {
		t.Errorf("повторов = %d, хотим 3 (предел)", attempts)
	}
	if len(results) != 1 || results[0].State != StateRetryExhausted {
		t.Errorf("результат = %+v", results)
	}
	if !HasPending(results) {
		t.Error("исчерпание предела — pending")
	}
}

func TestCleanupRetrySucceeds(t *testing.T) {
	base := t.TempDir()
	own := filepath.Join(base, "updates")
	os.MkdirAll(own, 0o755)
	os.WriteFile(filepath.Join(own, "flaky.tmp"), []byte("x"), 0o644)

	c := NewCleaner([]string{own}, nil, 3)
	attempts := 0
	realRemove := c.remove
	c.SetRemove(func(path string) error {
		attempts++
		if attempts < 2 {
			return errors.New("временная блокировка")
		}
		return realRemove(path)
	})
	results := c.Cleanup()
	if len(results) != 1 || results[0].State != StateCleaned || results[0].Attempts != 2 {
		t.Errorf("результат = %+v (повторов %d)", results, attempts)
	}
	if HasPending(results) {
		t.Error("успех — не pending")
	}
}

// TestCleanupFailureSeparateFromInstall — сбой уборки — отдельный отчёт:
// результат установки не отменяется (здесь — факт раздельных возвращаемых).
func TestCleanupFailureSeparateFromInstall(t *testing.T) {
	base := t.TempDir()
	own := filepath.Join(base, "updates")
	os.MkdirAll(own, 0o755)
	os.WriteFile(filepath.Join(own, "x.tmp"), []byte("x"), 0o644)
	c := NewCleaner([]string{own}, nil, 1)
	c.SetRemove(func(string) error { return errors.New("отказ") })
	results := c.Cleanup() // установка «успешна» — уборка отдельно
	if !HasPending(results) {
		t.Error("отказ уборки должен быть виден в отчёте")
	}
}
