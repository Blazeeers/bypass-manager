package modulestore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSwitchAndRollback(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	makePackage(t, a, "diag")
	makePackage(t, b, "diag")
	path := filepath.Join(b, "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(strings.Replace(string(raw), "1.0.0", "2.0.0", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(t.TempDir())
	if _, err = s.Install(a); err != nil {
		t.Fatal(err)
	}
	if err = s.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(b, "other", true, "bad"); err == nil {
		t.Fatal("mismatched id")
	}
	e, err := s.Put(b, "diag", true, "tx")
	if err != nil || e.Manifest.Version != "2.0.0" || e.Revision != 3 || e.State != StateDisabled {
		t.Fatal(e, err)
	}
	s = New(s.Dir())
	if _, err = s.RestorePrevious("diag", "other"); err == nil {
		t.Fatal("wrong transaction accepted")
	}
	e, err = s.RestorePrevious("diag", "tx")
	if err != nil || e.Manifest.Version != "1.0.0" || e.Revision != 4 || e.State != StateDisabled {
		t.Fatal(e, err)
	}
	if _, err = s.RestorePrevious("diag", "tx"); err == nil {
		t.Fatal("transaction reused")
	}
	if err = s.Enable("diag"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Runnable("diag"); err != nil {
		t.Fatal(err)
	}
}
func TestRejectMissingEntryAndWrongSize(t *testing.T) {
	for _, key := range []string{"entry", "size"} {
		dir := t.TempDir()
		makePackage(t, dir, "diag")
		path := filepath.Join(dir, "manifest.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err = json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if key == "entry" {
			m["entry"] = "bin/other"
		} else {
			m["files"].([]any)[0].(map[string]any)["size"] = 1
		}
		raw, _ = json.Marshal(m)
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(t.TempDir()).Install(dir); err == nil {
			t.Fatal("accepted invalid", key)
		}
	}
}

func TestModuleRevisionAndDigest(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	s := New(t.TempDir())
	e, err := s.Install(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	if err = s.SetEnabledAt("diag", true, e.Revision); err != ErrRevision {
		t.Fatal(err)
	}
	if cur, err := s.Get("diag"); err != nil || cur.State != StateDisabled {
		t.Fatal(cur, err)
	}
	path := filepath.Join(s.dir, "diag", "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(strings.Replace(string(raw), "1.0.0", "2.0.0", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Get("diag"); err == nil {
		t.Fatal("modified manifest accepted")
	}
}

func TestLiveLease(t *testing.T) {
	dir, pkg := t.TempDir(), t.TempDir()
	makePackage(t, pkg, "diag")
	s := New(dir)
	if _, err := s.Install(pkg); err != nil {
		t.Fatal(err)
	}
	release, err := s.Lease("diag")
	if err != nil {
		t.Fatal(err)
	}
	other := New(dir)
	if other.Disable("diag") == nil || other.Remove("diag") == nil {
		t.Fatal("mutated running module")
	}
	if _, err := other.Put(pkg, "diag", true, "update"); err == nil {
		t.Fatal("replaced running module")
	}
	if _, err := other.Runnable("diag"); err != nil {
		t.Fatal(err)
	}
	release()
	if err := other.Disable("diag"); err != nil {
		t.Fatal(err)
	}
}
