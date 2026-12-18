package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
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
	testkit.SignedRelease(t, s.profileDir, kitDir, candDir, "rel-1", "2.0.0", "3.0.0")
	res, perr := s.dispatch("updater.install", map[string]any{
		"operation_id": "qr-h-install", "release_id": "rel-1",
		"expected_active_version": "2.0.0",
		"kit_dir":                 kitDir, "candidate_dir": candDir,
	})
	if perr != nil {
		t.Fatalf("updater.install: %v", perr)
	}
	if res["installed"] != true || res["version"] != "3.0.0" {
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

func setupKitInstallB(t *testing.T) (*Server, string, string, func(name string) string) {
	t.Helper()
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
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(kitDir, name+suffix))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, name := range kit.Programs {
		write(kitDir, name, "old-"+name)
		write(candDir, name, "new-"+name)
	}
	testkit.SignedRelease(t, s.profileDir, kitDir, candDir, "rel-1", "2.0.0", "3.0.0")
	res, perr := s.dispatch("updater.install", map[string]any{
		"operation_id": "install-B", "release_id": "rel-1",
		"expected_active_version": "2.0.0",
		"kit_dir":                 kitDir, "candidate_dir": candDir,
	})
	if perr != nil {
		t.Fatalf("updater.install: %v", perr)
	}
	if res["installed"] != true || res["version"] != "3.0.0" {
		t.Fatalf("install result = %v", res)
	}
	for _, name := range kit.Programs {
		if got := read(name); got != "new-"+name {
			t.Fatalf("комплект %s = %q, хотим new-%s", name, got, name)
		}
	}
	return s, kitDir, candDir, read
}

// TestUpdaterRollbackTransactionBinding — transaction_id привязывает откат к
// конкретной последней committed-установке; несовпадение — OPERATION_CONFLICT
// без изменения комплекта.
func TestUpdaterRollbackTransactionBinding(t *testing.T) {
	s, kitDir, _, read := setupKitInstallB(t)

	if _, perr := s.dispatch("updater.rollback", map[string]any{
		"operation_id": "rollback-wrong", "transaction_id": 123, "kit_dir": kitDir,
	}); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("нестроковый transaction_id = %v, хотим INVALID_PARAMS", perr)
	}
	if _, perr := s.dispatch("updater.rollback", map[string]any{
		"operation_id": "rollback-wrong", "transaction_id": "no-such-install", "kit_dir": kitDir,
	}); perr == nil || perr.Kind != protocol.KindOperationConflict {
		t.Fatalf("чужой transaction_id = %v, хотим OPERATION_CONFLICT", perr)
	}
	for _, name := range kit.Programs {
		if got := read(name); got != "new-"+name {
			t.Errorf("комплект %s = %q после отклонённого rollback, хотим new-%s", name, got, name)
		}
	}
	res, perr := s.dispatch("updater.rollback", map[string]any{
		"operation_id": "rollback-right", "transaction_id": "install-B", "kit_dir": kitDir,
	})
	if perr != nil {
		t.Fatalf("updater.rollback с transaction_id: %v", perr)
	}
	if res["rolled_back"] != true || res["transaction_id"] != "install-B" || res["operation_id"] != "rollback-right" {
		t.Fatalf("rollback result = %v", res)
	}
	for _, name := range kit.Programs {
		if got := read(name); got != "old-"+name {
			t.Errorf("после возврата %s = %q, хотим old-%s", name, got, name)
		}
	}
}

// TestUpdaterRollbackLatestWithoutTransaction — без transaction_id сохраняется
// прежнее поведение: откат последней committed-установки.
func TestUpdaterRollbackLatestWithoutTransaction(t *testing.T) {
	s, kitDir, _, read := setupKitInstallB(t)
	res, perr := s.dispatch("updater.rollback", map[string]any{
		"operation_id": "rollback-latest", "kit_dir": kitDir,
	})
	if perr != nil {
		t.Fatalf("updater.rollback без transaction_id: %v", perr)
	}
	if res["rolled_back"] != true || res["operation_id"] != "rollback-latest" {
		t.Fatalf("rollback result = %v", res)
	}
	if _, has := res["transaction_id"]; has {
		t.Errorf("transaction_id не должен добавляться без запроса: %v", res)
	}
	for _, name := range kit.Programs {
		if got := read(name); got != "old-"+name {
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

func TestInstallRequiresExactSignedFiles(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := t.TempDir(), t.TempDir()
	for _, p := range kit.Programs {
		for dir, v := range map[string]string{a: "A", b: "B"} {
			if err := os.WriteFile(filepath.Join(dir, p+kit.Suffix(runtime.GOOS)), []byte(v), 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
	req := map[string]any{"kit_dir": a, "candidate_dir": b, "operation_id": "install", "release_id": "rel", "expected_active_version": "A"}
	refuse := func() {
		t.Helper()
		if _, e := s.dispatch("updater.install", req); e == nil {
			t.Fatal("unverified install")
		}
		if _, e := os.Stat(filepath.Join(s.profileDir, "updates", "transaction.jsonl")); !os.IsNotExist(e) {
			t.Fatalf("journal modified: %v", e)
		}
		for _, p := range kit.Programs {
			if got, e := os.ReadFile(filepath.Join(a, p+kit.Suffix(runtime.GOOS))); e != nil || string(got) != "A" {
				t.Fatal("active changed", p, e)
			}
		}
	}
	refuse()
	testkit.SignedRelease(t, s.profileDir, a, b, "rel", "A", "B")
	req["release_id"] = "wrong"
	refuse()
	req["release_id"] = "rel"
	name := filepath.Join(b, kit.Programs[0]+kit.Suffix(runtime.GOOS))
	if err := os.WriteFile(name, []byte("X"), 0755); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.WriteFile(name, []byte("B"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("updater.install", req); e != nil {
		t.Fatal(e)
	}
	status, e := s.dispatch("updater.status", nil)
	if e != nil || status["version"] != "B" || status["phase"] != "committed" {
		t.Fatal(status, e)
	}
	if err := s.kitCoordinator().RollbackInstall("install", a); err != nil {
		t.Fatal(err)
	}
	status, e = s.dispatch("updater.status", nil)
	if e != nil || status["version"] != "A" || status["phase"] != "rolled_back" {
		t.Fatal(status, e)
	}
}
