package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// fakeReaper — фиктивный порт возврата owned-ресурса (QR08): записывает
// вызовы и имитирует конфликт владения.
type fakeReaper struct {
	calls    [][2]int64 // [pid, generation]
	conflict bool
}

func (f *fakeReaper) reaper(pid int, generation int64) error {
	f.calls = append(f.calls, [2]int64{int64(pid), generation})
	if f.conflict {
		return errReaperConflict
	}
	return nil
}

var errReaperConflict = &reaperErr{}

type reaperErr struct{}

func (e *reaperErr) Error() string { return "конфликт владения" }

// writeOwnedMarker — имитация маркера владельца, записанного движком.
func writeOwnedMarker(t *testing.T, dir string, pid int, gen int64) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"generation": gen, "pid": pid, "listen": "127.0.0.1:9"})
	if err := os.WriteFile(filepath.Join(dir, "executor-owned.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestOwnedExecutorReconcileAfterCrashQR08 — авария между эффектом и
// подтверждением: при перезапуске демон возвращает owned-ресурс по маркеру
// (вызывает reaper с pid/generation движка), удаляет маркер, сбрасывает
// состояние сеанса и сохраняет чужие данные.
func TestOwnedExecutorReconcileAfterCrashQR08(t *testing.T) {
	dir := t.TempDir()
	// Состояние после аварии: сеанс starting (эффект был, подтверждения нет),
	// маркер владельца записан движком, чужие данные на месте.
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s1.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionStarting, "generation": 7}
		st.Data["foreign_key"] = "foreign_value"
	}); e != nil {
		t.Fatal(e)
	}
	writeOwnedMarker(t, dir, 4242, 7)
	s1.Stop()

	// Перезапуск: согласование возвращает owned-ресурс.
	fr := &fakeReaper{}
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.SetExecutorReaper(fr.reaper)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()

	if len(fr.calls) != 1 || fr.calls[0] != [2]int64{4242, 7} {
		t.Fatalf("вызовы reaper = %v, хотим [[4242 7]]", fr.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "executor-owned.json")); !os.IsNotExist(err) {
		t.Fatal("маркер владельца не удалён после возврата")
	}
	st, _ := s2.store.Load()
	if status := connStatus(st); status != SessionRecovery {
		t.Fatalf("состояние сеанса = %v, хотим recovery (незавершённый переход)", status)
	}
	if st.Data["foreign_key"] != "foreign_value" {
		t.Fatalf("чужие данные потеряны: %v", st.Data["foreign_key"])
	}
}

// TestOwnedExecutorConflictPreservedQR08 — чужой процесс (конфликт владения):
// демон не затрагивает ресурс, маркер сохраняется, конфликт виден.
func TestOwnedExecutorConflictPreservedQR08(t *testing.T) {
	dir := t.TempDir()
	s1, _ := NewServer(dir)
	if _, e := s1.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionRunning, "generation": 3}
	}); e != nil {
		t.Fatal(e)
	}
	writeOwnedMarker(t, dir, 999, 3)
	s1.Stop()

	fr := &fakeReaper{conflict: true}
	s2, _ := NewServer(dir)
	s2.SetExecutorReaper(fr.reaper)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()

	if len(fr.calls) != 1 {
		t.Fatalf("вызовы reaper = %v, хотим один вызов", fr.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "executor-owned.json")); err != nil {
		t.Fatal("маркер должен сохраниться при конфликте владения")
	}
}

// TestOwnedExecutorReconcileIdempotentQR08 — повторная команда/перезапуск без
// маркера ничего не возвращают (идемпотентность).
func TestOwnedExecutorReconcileIdempotentQR08(t *testing.T) {
	dir := t.TempDir()
	s1, _ := NewServer(dir)
	if _, e := s1.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionRunning, "generation": 5}
	}); e != nil {
		t.Fatal(e)
	}
	writeOwnedMarker(t, dir, 111, 5)
	s1.Stop()

	fr := &fakeReaper{}
	s2, _ := NewServer(dir)
	s2.SetExecutorReaper(fr.reaper)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	// Первый перезапуск вернул ресурс; второй (без маркера) — ничего.
	s2.Stop()
	s3, _ := NewServer(dir)
	s3.SetExecutorReaper(fr.reaper)
	if err := s3.Start(); err != nil {
		t.Fatal(err)
	}
	defer s3.Stop()
	if len(fr.calls) != 1 {
		t.Fatalf("вызовы reaper = %v, хотим один (повтор идемпотентен)", fr.calls)
	}
}

// TestOwnedExecutorNoReaperNoTouchQR08 — без порта возврата ресурс не
// трогаем (непроверенная очистка запрещена), маркер сохраняется.
func TestOwnedExecutorNoReaperNoTouchQR08(t *testing.T) {
	dir := t.TempDir()
	s1, _ := NewServer(dir)
	writeOwnedMarker(t, dir, 222, 1)
	s1.Stop()

	s2, _ := NewServer(dir) // reaper не подключён
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	if _, err := os.Stat(filepath.Join(dir, "executor-owned.json")); err != nil {
		t.Fatal("без порта возврата маркер должен сохраниться")
	}
}

// TestOwnedExecutorCrashBeforeCreationQR08 — авария до создания owned-ресурса:
// маркера нет, согласование ничего не возвращает, состояние сбрасывается.
func TestOwnedExecutorCrashBeforeCreationQR08(t *testing.T) {
	dir := t.TempDir()
	s1, _ := NewServer(dir)
	if _, e := s1.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionStarting, "generation": 2}
	}); e != nil {
		t.Fatal(e)
	}
	s1.Stop()

	fr := &fakeReaper{}
	s2, _ := NewServer(dir)
	s2.SetExecutorReaper(fr.reaper)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	if len(fr.calls) != 0 {
		t.Fatalf("reaper вызван без маркера: %v", fr.calls)
	}
	st, _ := s2.store.Load()
	if status := connStatus(st); status != SessionRecovery {
		t.Fatalf("состояние = %v, хотим recovery", status)
	}
}
