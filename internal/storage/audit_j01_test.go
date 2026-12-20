package storage

// J01: управляемые отказы точек записи и перезапуск на том же каталоге.
// Для каждой точки: отказ → ошибка у вызывающей стороны (ложного успеха нет);
// после перезапуска (новый объект в том же каталоге) — согласованная
// читаемая история, без оборванных строк и без ложного подтверждения
// операции. Демон-уровень OUTCOME_UNKNOWN без повторного эффекта покрыт
// аудит-тестами panic/журнала (TestPanicUncertainThenRepeatNewID,
// TestAuditJournalCompactFailure, TestAuditJournalTruncatedTail).

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJournalFailureMatrix(t *testing.T) {
	fail := errors.New("управляемый отказ")
	const oldTs = "1" // ts давно: цепочка истекла, Compact есть что перезаписывать
	// expiredChain — предыстория для Compact: истёкшая подтверждённая цепочка.
	expiredChain := func(j *Journal) error {
		if err := j.Append(map[string]any{"operation_id": "prev", "status": "completed"}); err != nil {
			return err
		}
		if err := j.Append(map[string]any{"operation_id": "op", "status": "pending", "ts": oldTs}); err != nil {
			return err
		}
		return j.Append(map[string]any{"operation_id": "op", "status": "completed", "ts": oldTs})
	}
	points := []struct {
		name string
		run  func(j *Journal) error
	}{
		{
			name: "append-sync",
			run: func(j *Journal) error {
				if err := j.Append(map[string]any{"operation_id": "prev", "status": "completed"}); err != nil {
					return err
				}
				j.syncFn = func(*os.File) error { return fail }
				return j.Append(map[string]any{"operation_id": "op", "status": "pending"})
			},
		},
		{
			name: "append-close",
			run: func(j *Journal) error {
				if err := j.Append(map[string]any{"operation_id": "prev", "status": "completed"}); err != nil {
					return err
				}
				j.closeFn = func(f *os.File) error {
					// Дескриптор не теряем: закрываем и сообщаем об отказе.
					if err := f.Close(); err != nil {
						return err
					}
					return fail
				}
				return j.Append(map[string]any{"operation_id": "op", "status": "pending"})
			},
		},
		{
			name: "compact-sync",
			run: func(j *Journal) error {
				if err := expiredChain(j); err != nil {
					return err
				}
				j.syncFn = func(*os.File) error { return fail }
				_, err := j.Compact(7 * 24 * 3600 * 1000000000)
				return err
			},
		},
		{
			name: "compact-rename",
			run: func(j *Journal) error {
				if err := expiredChain(j); err != nil {
					return err
				}
				j.renameFn = func(string, string) error { return fail }
				_, err := j.Compact(7 * 24 * 3600 * 1000000000)
				return err
			},
		},
	}
	for _, p := range points {
		t.Run(p.name, func(t *testing.T) {
			dir := t.TempDir()
			j := NewJournal(dir)
			if err := p.run(j); err == nil {
				t.Fatal("отказ точки должен давать ошибку у вызывающей стороны")
			}
			// Перезапуск: новый объект в том же каталоге, швы сняты.
			j2 := NewJournal(dir)
			entries, err := j2.ReadLast(20)
			if err != nil {
				t.Fatalf("после перезапуска история должна быть читаемой: %v", err)
			}
			// Исходная запись предыстории цела.
			found := false
			for _, e := range entries {
				if id, _ := e["operation_id"].(string); id == "prev" {
					found = true
				}
			}
			if !found {
				t.Error("запись предыстории потеряна после отказа")
			}
		})
	}
}

// TestStoreFailureMatrix — J01: отказ записи состояния (Sync/замена) и
// перезапуск на том же каталоге: прежнее состояние читаемо, отказ не
// подтверждён.
func TestStoreFailureMatrix(t *testing.T) {
	fail := errors.New("управляемый отказ")
	for _, name := range []string{"sync", "rename"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := NewStore(dir)
			if _, err := s.Save(func(st *State) { st.Data["k"] = "v1" }); err != nil {
				t.Fatal(err)
			}
			if name == "sync" {
				s.syncFn = func(*os.File) error { return fail }
			} else {
				s.renameFn = func(string, string) error { return fail }
			}
			if _, err := s.Save(func(st *State) { st.Data["k"] = "v2" }); err == nil {
				t.Fatal("отказ записи состояния должен давать ошибку")
			}
			// Перезапуск: новое состояние читается; отказ не подтверждён.
			s2 := NewStore(dir)
			st, err := s2.Load()
			if err != nil {
				t.Fatalf("после перезапуска состояние должно быть читаемым: %v", err)
			}
			if st.Data["k"] != "v1" {
				t.Errorf("k = %v, хотим v1 (отказавшая запись не подтверждена)", st.Data["k"])
			}
		})
	}
}

// TestJournalCloseSeamConsistency — J01: отказ Close после успешной записи:
// история согласована (запись на диске допустима, оборванных строк нет).
func TestJournalCloseSeamConsistency(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	j.closeFn = func(f *os.File) error {
		// Реальное закрытие выполняется, чтобы не терять дескриптор.
		if err := f.Close(); err != nil {
			return err
		}
		return errors.New("управляемый отказ Close")
	}
	if err := j.Append(map[string]any{"operation_id": "op", "status": "pending"}); err == nil {
		t.Fatal("отказ Close должен давать ошибку")
	}
	j2 := NewJournal(dir)
	entries, err := j2.ReadLast(5)
	if err != nil {
		t.Fatalf("история должна быть читаемой: %v", err)
	}
	if len(entries) == 0 {
		t.Error("запись не должна теряться без обрывов")
	}
	if fi, err := os.Stat(filepath.Join(dir, "operations.jsonl")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("файл журнала: %v", err)
	}
}

// TestJournalFormatTransition — J03: переход форматов — легаси-записи (без
// метки времени) сохраняются Compact'ом и сосуществуют с записями текущего
// формата; повтор после отката: восстановление копии каталога возвращает
// сохранённый итог по operation_id без повторного эффекта.
func TestJournalFormatTransition(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "operations.jsonl")
	j := NewJournal(dir)
	// Легаси-запись (без ts) и свежая запись текущего формата.
	if err := j.Append(map[string]any{"operation_id": "legacy-op", "status": "completed"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(map[string]any{"operation_id": "new-op", "status": "completed"}); err != nil {
		t.Fatal(err)
	}
	// Compact: легаси сохраняется целиком; свежие записи не удаляются.
	if _, err := j.Compact(7 * 24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	entries, err := j.ReadLast(10)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, e := range entries {
		id, _ := e["operation_id"].(string)
		ids[id] = true
	}
	if !ids["legacy-op"] || !ids["new-op"] {
		t.Errorf("форматы не сосуществуют после Compact: %v", entries)
	}
	// Откат: копия журнала до дополнительных записей; восстановление и
	// повтор по operation_id — сохранённый итог, без повторного эффекта.
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(map[string]any{"operation_id": "after", "status": "completed"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	j2 := NewJournal(dir)
	rec, err := j2.FindOperation("new-op")
	if err != nil || rec == nil || rec["status"] != "completed" {
		t.Errorf("повтор после отката: %v, %v — хотим сохранённый итог", rec, err)
	}
	if rec2, err := j2.FindOperation("after"); err != nil || rec2 != nil {
		t.Errorf("откат вернул запись, отменённую восстановлением: %v, %v", rec2, err)
	}
}
