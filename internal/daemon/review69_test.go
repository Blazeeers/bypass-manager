package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"runtime"
	"testing"
)

func TestReviewRollbackIdentity(t *testing.T) {
	for _, existing := range []bool{false, true} {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a, b := t.TempDir(), t.TempDir()
		makeDaemonModule(t, a, "alpha", runtime.GOOS, runtime.GOARCH)
		makeDaemonModule(t, b, "beta", runtime.GOOS, runtime.GOARCH)
		if _, err := s.moduleStore.Install(a); err != nil {
			t.Fatal(err)
		}
		if existing {
			if _, err := s.moduleStore.Install(b); err != nil {
				t.Fatal(err)
			}
		}
		testkit.ModulePublisher(t, s.profileDir)(b, "correctly-signed-wrong-id")
		out, e := s.dispatch("updater.modules.rollback", map[string]any{"operation_id": "review", "module_id": "alpha", "kit_dir": b})
		_, ea := s.moduleStore.Get("alpha")
		_, eb := s.moduleStore.Get("beta")
		if e == nil || ea != nil || (eb == nil) != existing {
			t.Errorf("beta initially=%v result=%v err=%v alpha present=%v beta present=%v", existing, out, e, ea == nil, eb == nil)
		}
	}
}
