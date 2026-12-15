package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreLoadMissing(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	st, err := s.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if st.Revision != 0 || len(st.Data) != 0 {
		t.Errorf("нулевое состояние = %+v", st)
	}
}

func TestStoreSaveLoad(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	st, err := s.Save(func(st *State) {
		st.Data["profile"] = "main"
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия = %d, хотим 1", st.Revision)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Data["profile"] != "main" || got.Revision != 1 {
		t.Errorf("состояние = %+v", got)
	}
	// Второй save увеличивает ревизию.
	st, err = s.Save(func(st *State) { st.Data["profile"] = "alt" })
	if err != nil {
		t.Fatalf("save2: %v", err)
	}
	if st.Revision != 2 {
		t.Errorf("ревизия = %d, хотим 2", st.Revision)
	}
}

func TestStoreAtomicNoTempLeft(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if _, err := s.Save(nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("в каталоге = %v, хотим только state.json", names)
	}
}

func TestStoreBrokenFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "state.json"), []byte("{битый"), 0o600)
	if _, err := NewStore(dir).Load(); err == nil {
		t.Error("битое состояние должно давать ошибку")
	}
}

func TestJournalAppendRead(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	for i, op := range []string{"op1", "op2", "op3"} {
		if err := j.Append(map[string]any{"i": i, "op": op}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	last, err := j.ReadLast(2)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(last) != 2 || last[0]["op"] != "op2" || last[1]["op"] != "op3" {
		t.Errorf("last = %v", last)
	}
	all, _ := j.ReadLast(10)
	if len(all) != 3 {
		t.Errorf("всего = %d, хотим 3", len(all))
	}
	// Пустой журнал.
	empty := NewJournal(t.TempDir())
	got, err := empty.ReadLast(5)
	if err != nil || got != nil {
		t.Errorf("пустой журнал = %v, %v", got, err)
	}
}

// TestJournalCompact — очистка по сроку хранения (Q4-D05): старые
// завершённые записи удаляются; намерения без итога, свежие записи и
// легаси без метки времени сохраняются.
func TestJournalCompact(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour).UnixNano()
	fresh := now.Add(-time.Hour).UnixNano()
	for _, e := range []map[string]any{
		{"operation_id": "old-done", "status": "completed", "ts": old},
		{"operation_id": "old-pending", "status": "pending", "ts": old},
		{"operation_id": "fresh-done", "status": "completed", "ts": fresh},
		{"operation_id": "legacy"},
	} {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := j.Compact(7 * 24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Errorf("удалено = %d, хотим 1 (old-done)", removed)
	}
	entries, err := j.ReadLast(10)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, e := range entries {
		id, _ := e["operation_id"].(string)
		kept[id] = true
	}
	for _, want := range []string{"old-pending", "fresh-done", "legacy"} {
		if !kept[want] {
			t.Errorf("%s должна остаться: %v", want, kept)
		}
	}
	if kept["old-done"] {
		t.Error("старая завершённая запись должна быть удалена")
	}
	if rec, err := j.FindOperation("old-done"); err != nil || rec != nil {
		t.Errorf("old-done после очистки: %v, %v", rec, err)
	}
}

// TestJournalCompactCorrupt — битая запись: ошибка без перезаписи.
func TestJournalCompactCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "operations.jsonl")
	original := "{\"operation_id\":\"a\",\"status\":\"completed\"}\nбитая\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	j := NewJournal(dir)
	if _, err := j.Compact(7 * 24 * time.Hour); err == nil {
		t.Error("битая запись должна давать ошибку")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Errorf("журнал изменён при сбое: %q, %v", data, err)
	}
}

func TestJournalBrokenLine(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	j.Append(map[string]any{"op": "ok"})
	os.WriteFile(filepath.Join(dir, "operations.jsonl"),
		[]byte("{\"op\":\"ok\"}\nбитая\n"), 0o600)
	if _, err := j.ReadLast(5); err == nil {
		t.Error("битая запись должна давать ошибку")
	}
}

// TestStoreEmptyAndTruncated — пустой и обрезанный файл состояния: явная
// ошибка чтения, запись не выполняется (Q4-D02).
func TestStoreEmptyAndTruncated(t *testing.T) {
	for name, raw := range map[string]string{
		"пустой":     "",
		"обрезанный": `{"revision":1,"data":{"k":"v"`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		s := NewStore(dir)
		if _, err := s.Load(); err == nil {
			t.Errorf("%s: load должен давать ошибку", name)
		}
		if _, err := s.Save(nil); err == nil {
			t.Errorf("%s: save не должен перезаписывать повреждённое", name)
		}
		data, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil || string(data) != raw {
			t.Errorf("%s: файл изменён: %q, %v", name, data, err)
		}
	}
}

// TestStoreSaveFailures — отказы записи: каталог данных — файл, цель
// замены — каталог. Система остаётся нетронутой (Q4-D02).
func TestStoreSaveFailures(t *testing.T) {
	// Каталог данных — файл: MkdirAll не проходит.
	fileAsDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(fileAsDir).Save(nil); err == nil {
		t.Error("save в файл-каталог должен давать ошибку")
	}
	// Цель замены — каталог: чтение и замена невозможны, падения нет.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dir).Save(nil); err == nil {
		t.Error("save с каталогом вместо state.json должен давать ошибку")
	}
}

// TestTempFilesNotActiveProfile — временные файлы (авария между записью
// и заменой) не принимаются за действующий профиль (Q4-D02).
func TestTempFilesNotActiveProfile(t *testing.T) {
	dir := t.TempDir()
	valid := `{"revision":7,"data":{"k":"v"}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	// Остатки прошлой записи: мусорный temp-файл.
	if err := os.WriteFile(filepath.Join(dir, "state.json.tmp-orphan"), []byte("{битый"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewStore(dir)
	st, err := s.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if st.Revision != 7 || st.Data["k"] != "v" {
		t.Errorf("состояние = %+v", st)
	}
	out, err := s.Save(func(st *State) { st.Data["k2"] = "v2" })
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if out.Revision != 8 {
		t.Errorf("ревизия = %d, хотим 8", out.Revision)
	}
}

func TestSavePreservesCorruptState(t *testing.T) {
	for _, raw := range []string{"null", "{}", `{"revision":-1,"data":{}}`, `{"revision":1,"data":null}`} {
		st := NewStore(t.TempDir())
		if err := os.WriteFile(st.Path(), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Save(nil); err == nil {
			t.Errorf("accepted %s", raw)
		}
		data, err := os.ReadFile(st.Path())
		if err != nil || string(data) != raw {
			t.Errorf("overwrote %s", raw)
		}
	}
}
