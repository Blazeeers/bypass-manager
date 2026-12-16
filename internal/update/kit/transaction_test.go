package kit

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeCoordKit(t *testing.T, dir string, contents map[string]string) {
	t.Helper()
	suffix := Suffix(runtime.GOOS)
	for name, data := range contents {
		if err := os.WriteFile(filepath.Join(dir, name+suffix), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func readCoordKit(t *testing.T, dir string) map[string]string {
	t.Helper()
	suffix := Suffix(runtime.GOOS)
	out := map[string]string{}
	for _, name := range Programs {
		data, err := os.ReadFile(filepath.Join(dir, name+suffix))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = string(data)
	}
	return out
}

// TestCoordinatorRepeatReturnsSavedResult — повтор того же operation_id с тем
// же намерением: сохранённый результат, резерв не перетирается, возврат даёт A.
func TestCoordinatorRepeatReturnsSavedResult(t *testing.T) {
	updates, kitDir, candDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "A", "bypass-ctl": "A", "bypass-updater": "A"})
	writeCoordKit(t, candDir, map[string]string{"bypass-manager": "B", "bypass-ctl": "B", "bypass-updater": "B"})
	c := NewCoordinator(updates, runtime.GOOS)
	first, err := c.Install("op-1", "rel", "2.0.0", kitDir, candDir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Install("op-1", "rel", "2.0.0", kitDir, candDir)
	if err != nil {
		t.Fatalf("повтор: %v", err)
	}
	for _, name := range Programs {
		if first[name] != second[name] {
			t.Errorf("%s: хэши первого и повторного результата различаются", name)
		}
	}
	backup := readCoordKit(t, filepath.Join(updates, "backup"))
	for _, name := range Programs {
		if backup[name] != "A" {
			t.Errorf("резерв %s = %s, хотим A (повтор не должен его менять)", name, backup[name])
		}
	}
	if err := c.Rollback("op-2", kitDir); err != nil {
		t.Fatal(err)
	}
	got := readCoordKit(t, kitDir)
	for _, name := range Programs {
		if got[name] != "A" {
			t.Errorf("%s = %s после возврата, хотим A", name, got[name])
		}
	}
}

// TestCoordinatorIntentConflict — тот же operation_id с другим кандидатом:
// OPERATION_CONFLICT (ErrOperationConflict), без изменения комплекта.
func TestCoordinatorIntentConflict(t *testing.T) {
	updates, kitDir, cand1, cand2 := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "A", "bypass-ctl": "A", "bypass-updater": "A"})
	writeCoordKit(t, cand1, map[string]string{"bypass-manager": "B1", "bypass-ctl": "B1", "bypass-updater": "B1"})
	writeCoordKit(t, cand2, map[string]string{"bypass-manager": "B2", "bypass-ctl": "B2", "bypass-updater": "B2"})
	c := NewCoordinator(updates, runtime.GOOS)
	if _, err := c.Install("op-1", "rel", "2.0.0", kitDir, cand1); err != nil {
		t.Fatal(err)
	}
	_, err := c.Install("op-1", "rel", "2.0.0", kitDir, cand2)
	if !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("ожидался конфликт намерения, получено: %v", err)
	}
	got := readCoordKit(t, kitDir)
	for _, name := range Programs {
		if got[name] != "B1" {
			t.Errorf("%s = %s после конфликтующего повтора, хотим B1", name, got[name])
		}
	}
}

// Match the installer's journal even when the temp directory uses a
// symlink or a Windows short name. Retry via the original caller path.
func pendingInstallRecord(t *testing.T, dir, opID, releaseID, version string, before, want map[string]string) txRecord {
	t.Helper()
	dst, err := rootPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return txRecord{
		OpID: opID, ReleaseID: releaseID, Version: version, Phase: txIntent,
		KitDir: dst, Intent: intentOf(dst, want, version, releaseID),
		BackupHashes: before, Hashes: want,
	}
}

// TestCoordinatorReconcileIncomplete — незавершённая операция (журнал есть,
// комплект уже равен кандидату): повтор доводит фиксацию без повторной замены.
func TestCoordinatorReconcileIncomplete(t *testing.T) {
	updates, kitDir, candDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "A", "bypass-ctl": "A", "bypass-updater": "A"})
	writeCoordKit(t, candDir, map[string]string{"bypass-manager": "B", "bypass-ctl": "B", "bypass-updater": "B"})
	c := NewCoordinator(updates, runtime.GOOS)
	// Имитация сбоя после switch: резерв и замена выполнены, фиксации нет.
	kitHashes, err := Hashes(kitDir, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	candHashes, err := Hashes(candDir, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.backupKit(kitDir); err != nil {
		t.Fatal(err)
	}
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "B", "bypass-ctl": "B", "bypass-updater": "B"})
	rec := pendingInstallRecord(t, kitDir, "op-1", "rel", "2.0.0", kitHashes, candHashes)
	if err := c.append(rec); err != nil {
		t.Fatal(err)
	}
	got, err := c.Install("op-1", "rel", "2.0.0", kitDir, candDir)
	if err != nil {
		t.Fatalf("доведение незавершённой операции: %v", err)
	}
	for _, name := range Programs {
		if got[name] != candHashes[name] {
			t.Errorf("%s: результат не равен хэшу кандидата", name)
		}
	}
	// Возврат после доведения работает (резерв цел).
	if err := c.Rollback("op-2", kitDir); err != nil {
		t.Fatal(err)
	}
	back := readCoordKit(t, kitDir)
	for _, name := range Programs {
		if back[name] != "A" {
			t.Errorf("%s = %s после возврата, хотим A", name, back[name])
		}
	}
}

// TestCoordinatorRollbackRefusesIncompleteBackup — неполный резерв: отказ до
// переключения, комплект остаётся нетронутым.
func TestCoordinatorRollbackRefusesIncompleteBackup(t *testing.T) {
	updates, kitDir, candDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "A", "bypass-ctl": "A", "bypass-updater": "A"})
	writeCoordKit(t, candDir, map[string]string{"bypass-manager": "B", "bypass-ctl": "B", "bypass-updater": "B"})
	c := NewCoordinator(updates, runtime.GOOS)
	if _, err := c.Install("op-1", "rel", "2.0.0", kitDir, candDir); err != nil {
		t.Fatal(err)
	}
	suffix := Suffix(runtime.GOOS)
	if err := os.Remove(filepath.Join(updates, "backup", Programs[1]+suffix)); err != nil {
		t.Fatal(err)
	}
	if err := c.Rollback("op-2", kitDir); err == nil {
		t.Fatal("ожидался отказ при неполном резерве")
	}
	got := readCoordKit(t, kitDir)
	for _, name := range Programs {
		if got[name] != "B" {
			t.Errorf("%s = %s после отказа, хотим B (переключения не было)", name, got[name])
		}
	}
}

// TestCoordinatorPreservesExecMode — возврат сохраняет возможность исполнения
// (на Windows права не эмулируются).
func TestCoordinatorPreservesExecMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("права исполнения не эмулируются на Windows")
	}
	updates, kitDir, candDir := t.TempDir(), t.TempDir(), t.TempDir()
	writeCoordKit(t, kitDir, map[string]string{"bypass-manager": "A", "bypass-ctl": "A", "bypass-updater": "A"})
	writeCoordKit(t, candDir, map[string]string{"bypass-manager": "B", "bypass-ctl": "B", "bypass-updater": "B"})
	c := NewCoordinator(updates, runtime.GOOS)
	if _, err := c.Install("op-1", "rel", "2.0.0", kitDir, candDir); err != nil {
		t.Fatal(err)
	}
	if err := c.Rollback("op-2", kitDir); err != nil {
		t.Fatal(err)
	}
	suffix := Suffix(runtime.GOOS)
	for _, name := range Programs {
		fi, err := os.Stat(filepath.Join(kitDir, name+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&0111 == 0 {
			t.Errorf("%s потерял возможность исполнения: %v", name, fi.Mode())
		}
	}
}

// Unsigned fixtures exercise the transaction layer in isolation.
func (c *Coordinator) Install(opID, releaseID, version, kitDir, candDir string) (map[string]string, error) {
	return c.install(opID, releaseID, version, kitDir, candDir, nil)
}
