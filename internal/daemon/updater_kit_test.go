package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/update/kit"
)

// TestUpdaterInstallRollbackIPC — фаза H: IPC-связка updater.install/rollback
// с kit-адаптером на временном каталоге (A→B→A реальной заменой файлов).
func TestUpdaterInstallRollbackIPC(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	suffix := kit.Suffix(runtime.GOOS)
	kitDir := t.TempDir()
	candDir := t.TempDir()
	write := func(dir, name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name+suffix), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name+suffix))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, name := range kit.Programs {
		write(kitDir, name, "old-"+name)
		write(candDir, name, "new-"+name)
	}
	// Установка B через IPC.
	res, perr := s.dispatch("updater.install", map[string]any{
		"operation_id": "qr-h-install", "release_id": "rel-1",
		"expected_active_version": "2.0.0",
		"kit_dir":                 kitDir, "candidate_dir": candDir,
	})
	if perr != nil {
		t.Fatalf("updater.install: %v", perr)
	}
	if res["installed"] != true {
		t.Fatalf("install result = %v", res)
	}
	for _, name := range kit.Programs {
		if got := read(kitDir, name); got != "new-"+name {
			t.Errorf("комплект %s = %q, хотим new-%s", name, got, name)
		}
	}
	// Возврат к A через IPC.
	res, perr = s.dispatch("updater.rollback", map[string]any{
		"operation_id": "qr-h-rollback", "kit_dir": kitDir,
	})
	if perr != nil {
		t.Fatalf("updater.rollback: %v", perr)
	}
	if res["rolled_back"] != true {
		t.Fatalf("rollback result = %v", res)
	}
	for _, name := range kit.Programs {
		if got := read(kitDir, name); got != "old-"+name {
			t.Errorf("после возврата %s = %q, хотим old-%s", name, got, name)
		}
	}
}

// TestUpdaterInstallIPCValidation — некорректные пути/параметры отклоняются
// до изменений (без ложного успеха).
func TestUpdaterInstallIPCValidation(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kitDir := t.TempDir()
	candDir := t.TempDir()
	// Выход через .. — отказ.
	if _, perr := s.dispatch("updater.install", map[string]any{
		"operation_id": "o", "release_id": "r", "expected_active_version": "2.0.0",
		"kit_dir": kitDir + string(filepath.Separator) + "..", "candidate_dir": candDir,
	}); perr == nil {
		t.Error("kit_dir с .. должен отклоняться")
	}
	// Пустые обязательные параметры — INVALID_PARAMS.
	if _, perr := s.dispatch("updater.install", map[string]any{"operation_id": "o"}); perr == nil {
		t.Error("пустые параметры должны отклоняться")
	}
}
