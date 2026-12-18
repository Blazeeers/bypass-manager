package daemon

import (
	"context"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"github.com/Blazeeers/bypass-manager/internal/update/kit"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type qrStuckExecutor struct{ fakeExecutor }

func (f *qrStuckExecutor) Stop(context.Context) (ExecutorStatus, error) {
	return f.Status(), context.DeadlineExceeded
}
func qrCall(s *Server, op string, rev int) (map[string]any, error) {
	out, e := s.dispatch("connection."+op, map[string]any{"operation_id": "audit-" + op, "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		return nil, e
	}
	return out, nil
}
func TestAuditNoEndpoint(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	out, e := qrCall(s, "start", seedValidProfile(t, s))
	if e == nil && out["status"] == SessionRunning && !ex.Status().Running {
		t.Fatalf("status=running without executor, starts=%d", len(ex.starts))
	}
}
func TestAuditStopTimeout(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &qrStuckExecutor{}
	s.SetSessionExecutor(ex)
	out, e := qrCall(s, "start", seedEndpointProfile(t, s))
	if e != nil {
		t.Fatal(e)
	}
	if err := os.WriteFile(s.ownedMarkerFile(), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(s.ownedMarkerFile())
	stop, e := qrCall(s, "stop", revOf(t, out))
	_, err := os.Stat(s.ownedMarkerFile())
	if e == nil || err != nil || stop["status"] == SessionStopped {
		t.Fatalf("stop=%v error=%v stillRunning=%t markerLost=%t", stop, e, ex.Status().Running, os.IsNotExist(err))
	}
	pe, ok := protocol.AsError(e)
	if !ok || pe.Kind != protocol.KindOutcomeUnknown || failureData(pe)["reason_code"] != ReasonExecutorStopFailed {
		t.Fatalf("stop error = %v, хотим OUTCOME_UNKNOWN/%s", e, ReasonExecutorStopFailed)
	}
	assertNoSecret(t, "context deadline exceeded", pe)
}
func TestAuditEngineExited(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	if _, e := qrCall(s, "start", seedEndpointProfile(t, s)); e != nil {
		t.Fatal(e)
	}
	if _, err := ex.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	r := h["readiness"].(map[string]any)
	if r["session"] == true {
		t.Fatalf("after executor exit: readiness=%v", r)
	}
}

func TestAuditRollback(t *testing.T) {
	for _, mode := range []string{"repeat", "partial", "permissions"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			a, b := t.TempDir(), t.TempDir()
			name := func(dir, prog string) string { return filepath.Join(dir, prog+kit.Suffix(runtime.GOOS)) }
			for _, p := range kit.Programs {
				if err := os.WriteFile(name(a, p), []byte("A"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name(b, p), []byte("B"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			testkit.SignedRelease(t, s.profileDir, a, b, "test", "2.0.0", "3.0.0")
			req := map[string]any{"operation_id": "audit-install", "release_id": "test", "expected_active_version": "2.0.0", "kit_dir": a, "candidate_dir": b}
			if _, e := s.dispatch("updater.install", req); e != nil {
				t.Fatal(e)
			}
			if mode == "repeat" {
				if _, e := s.dispatch("updater.install", req); e != nil {
					t.Fatal(e)
				}
			}
			if mode == "partial" {
				if err := os.Remove(name(filepath.Join(s.dataDir, "updates", "backup"), kit.Programs[1])); err != nil {
					t.Fatal(err)
				}
			}
			out, e := s.dispatch("updater.rollback", map[string]any{"operation_id": "audit-rollback", "kit_dir": a})
			want := "A"
			if mode == "partial" {
				want = "B"
				if e == nil {
					t.Error("expected incomplete backup error")
				}
			} else if e != nil {
				t.Fatal(e)
			}
			for _, p := range kit.Programs {
				got, err := os.ReadFile(name(a, p))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Errorf("%s=%s want %s; rollback=%v err=%v", p, got, want, out, e)
				}
				if mode == "permissions" && runtime.GOOS != "windows" {
					fi, err := os.Stat(name(a, p))
					if err != nil {
						t.Fatal(err)
					}
					if fi.Mode()&0111 == 0 {
						t.Errorf("%s lost executable mode %v", p, fi.Mode())
					}
				}
			}
		})
	}
}

func TestAuditShutdown(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	if _, e := qrCall(s, "start", seedEndpointProfile(t, s)); e != nil {
		t.Fatal(e)
	}
	s.Stop()
	if ex.Status().Running {
		t.Fatal("server stopped but executor still running")
	}
}
