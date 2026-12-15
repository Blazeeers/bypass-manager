package fs

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestReview(t *testing.T) {
	for _, kind := range []string{"failed-retry", "newer-data", "restore-reimport", "safe-export", "first-backup"} {
		t.Run(kind, func(t *testing.T) {
			p := t.TempDir()
			dir := filepath.Join(p, "transfer")
			store := storage.NewStore(p)
			file := filepath.Join(p, "in.json")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.WriteFile(file, []byte(`{"format":1,"settings":{"mode":"new"}}`), 0600))
			rev := 3
			if kind == "failed-retry" {
				rev = math.MaxInt
			}
			if kind == "first-backup" {
				rev = 0
			} else {
				writeState(t, p, rev, map[string]any{"mode": "old", "api_key": "CANARY", "nested": []any{map[string]any{"password": "NESTED_MARKER"}}})
			}
			keys := []string{"mode", "api_key", "nested"}
			if kind == "safe-export" {
				must(Export(store, file, keys, false))
				b, e := os.ReadFile(file)
				must(e)
				if bytes.Contains(b, []byte("CANARY")) || bytes.Contains(b, []byte("NESTED_MARKER")) {
					t.Fatal("secret marker in safe export")
				}
				return
			}
			imp := func() (*Report, error) { return Import(store, dir, file, rev, keys) }
			r, e := imp()
			if kind == "failed-retry" {
				if e == nil {
					t.Fatal("expected failure")
				}
				r, e = imp()
				if e == nil {
					t.Fatalf("false success already=%v", r.Already)
				}
				return
			}
			must(e)
			if kind == "first-backup" {
				if _, e = os.Stat(r.Backup); e != nil {
					t.Fatalf("reported backup absent")
				}
				return
			}
			if kind == "newer-data" {
				_, e = store.Save(func(s *storage.State) { s.Data["mode"] = "edited" })
				must(e)
				e = Restore(store, dir)
				st, err := store.Load()
				must(err)
				if e == nil || st.Data["mode"] != "edited" {
					t.Fatalf("edit lost mode=%v revision=%d err=%v", st.Data["mode"], st.Revision, e)
				}
				return
			}
			must(Restore(store, dir))
			restored, err := store.Load()
			must(err)
			if restored.Revision != rev+2 || restored.Data["mode"] != "old" {
				t.Fatal("restore did not preserve monotonic revisions")
			}
			rev = restored.Revision
			r, e = imp()
			must(e)
			st, e := store.Load()
			must(e)
			if st.Data["mode"] != "new" {
				t.Fatalf("already=%v actual=%v", r.Already, st.Data["mode"])
			}
		})
	}
}

func TestImportIntegrity(t *testing.T) {
	p := t.TempDir()
	dir := filepath.Join(p, "transfer")
	store := storage.NewStore(p)
	file := filepath.Join(p, "in.json")
	raw := []byte(`{"format":1,"settings":{"mode":"all","api_key":"TOP","nested":[{"password":"INNER"}]}}`)
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	keys := []string{"mode", "api_key", "nested"}
	r, err := Import(store, dir, file, 0, keys)
	if err != nil {
		t.Fatal(err)
	}
	rev, data := readState(t, p)
	if rev != 1 || len(data) != 1 || data["mode"] != "all" || len(r.Skipped) != 2 {
		t.Fatal("sensitive settings imported")
	}
	if Restore(storage.NewStore(t.TempDir()), dir) == nil {
		t.Fatal("wrong profile accepted")
	}
	writeState(t, p, 1, map[string]any{"mode": "changed"})
	if Restore(store, dir) == nil {
		t.Fatal("external edit overwritten")
	}
	writeState(t, p, 1, data)
	if err := os.WriteFile(r.Backup, []byte(`{"revision":0,"data":{"mode":"foreign"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if Restore(store, dir) == nil {
		t.Fatal("invalid backup accepted")
	}
	if rev, data := readState(t, p); rev != 1 || data["mode"] != "all" {
		t.Fatal("conflict changed profile")
	}
}

func TestImportTwoWriters(t *testing.T) {
	p := t.TempDir()
	dir := filepath.Join(p, "transfer")
	store := storage.NewStore(p)
	file := filepath.Join(p, "in.json")
	if err := os.WriteFile(file, []byte(`{"format":1,"settings":{"mode":"all"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := Import(store, dir, file, 0, []string{"mode"}); results <- err }()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one winner: %v %v", a, b)
	}
	if err := Restore(store, dir); err != nil {
		t.Fatal(err)
	}
	if rev, data := readState(t, p); rev != 2 || len(data) != 0 {
		t.Fatal("expected empty profile at revision 2")
	}
}
