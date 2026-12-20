package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestModulesSignedUpgrade(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	call := func(op string, ok bool) map[string]any {
		t.Helper()
		r, e := s.dispatch("updater.modules.apply", map[string]any{"module_id": "diag", "kit_dir": pkg, "operation_id": op})
		if (e == nil) != ok {
			t.Fatalf("%s result=%v err=%v", op, r, e)
		}
		return r
	}
	call("unsigned", false)
	sign := testkit.ModulePublisher(t, s.profileDir)
	sign(pkg, "one")
	call("initial", true)
	if err := s.moduleStore.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(pkg, "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(strings.Replace(string(raw), "1.0.0", "2.0.0", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	call("tampered", false)
	sign(pkg, "two")
	tx := call("upgrade", true)["transaction_id"]
	if tx == nil {
		t.Fatal("missing transaction")
	}
	if e, err := s.moduleStore.Get("diag"); err != nil || e.Manifest.Version != "2.0.0" || e.State != modulestore.StateDisabled {
		t.Fatal(e, err)
	}
	for _, nonce := range []string{"one", "repair"} {
		sign(pkg, nonce)
		_, pe := s.dispatch("updater.modules.rollback", map[string]any{"module_id": "diag", "kit_dir": pkg, "operation_id": "repair-" + nonce})
		if (pe != nil) != (nonce == "one") {
			t.Fatalf("repair nonce %s: %v", nonce, pe)
		}
	}
	for _, id := range []string{"foreign", "rollback", "rollback"} {
		key := tx
		if id == "foreign" {
			key = "wrong"
		}
		_, e := s.dispatch("updater.modules.rollback", map[string]any{"module_id": "diag", "transaction_id": key, "operation_id": id})
		if (e != nil) != (id == "foreign") {
			t.Fatalf("id=%v error=%v", id, e)
		}
	}
	if e, err := s.moduleStore.Get("diag"); err != nil || e.Manifest.Version != "1.0.0" || e.State != modulestore.StateDisabled {
		t.Fatal(e, err)
	}
}
