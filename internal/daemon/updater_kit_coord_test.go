package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/update/kit"
)

// TestUpdaterInstallIntentConflictIPC — R02: тот же operation_id с другим
// кандидатом через IPC возвращает OPERATION_CONFLICT (маппинг причин
// координатора в коды контракта), комплект не меняется.
func TestUpdaterInstallIntentConflictIPC(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b1, b2 := t.TempDir(), t.TempDir(), t.TempDir()
	name := func(dir, prog string) string { return filepath.Join(dir, prog+kit.Suffix(runtime.GOOS)) }
	for _, p := range kit.Programs {
		if err := os.WriteFile(name(a, p), []byte("A"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name(b1, p), []byte("B1"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name(b2, p), []byte("B2"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	testkit.SignedRelease(t, s.profileDir, a, b1, "test", "2.0.0", "3.0.0")
	req := func(cand string) map[string]any {
		return map[string]any{
			"operation_id": "op-1", "release_id": "test", "expected_active_version": "2.0.0",
			"kit_dir": a, "candidate_dir": cand,
		}
	}
	if _, e := s.dispatch("updater.install", req(b1)); e != nil {
		t.Fatal(e)
	}
	testkit.SignedRelease(t, s.profileDir, t.TempDir(), b2, "test", "2.0.0", "3.0.0")
	_, e := s.dispatch("updater.install", req(b2))
	if e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("конфликтующий повтор: %v", e)
	}
	for _, p := range kit.Programs {
		got, err := os.ReadFile(name(a, p))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "B1" {
			t.Errorf("%s = %s после конфликтующего повтора, хотим B1", p, got)
		}
	}
}
