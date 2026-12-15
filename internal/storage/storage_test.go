package storage

import (
	"os"
	"path/filepath"
	"testing"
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
