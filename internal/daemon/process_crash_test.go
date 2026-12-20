package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// Child runs the real command handler with an in-process worker double.
// No IPC listener or kill hook is included in the shipped server.
func TestE04ProcessBoundary(t *testing.T) {
	if dir := os.Getenv("BM_TEST_E04_DIR"); dir != "" {
		s, err := NewServer(dir)
		if err != nil {
			t.Fatal(err)
		}
		rev := seedValidProfile(t, s)
		s.SetWorkerSpawn(func(context.Context) (supervisor.Handle, error) { return readySpawn(0) })
		if err := s.startSupervisor(); err != nil {
			t.Fatal(err)
		}
		for !s.supervisorReady() {
			time.Sleep(time.Millisecond)
		}
		phase := os.Getenv("BM_TEST_E04_PHASE")
		params := map[string]any{"operation_id": "e04", "expected_config_rev": json.Number(fmtRev(rev))}
		pause := func() {
			raw, _ := json.Marshal(params)
			if err := os.WriteFile(filepath.Join(dir, "request"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			fmt.Println("committed")
			time.Sleep(time.Minute)
		}
		s.restartWorkerFn = func(ctx context.Context) error {
			f, err := os.OpenFile(filepath.Join(dir, "effects"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			if _, err = f.WriteString("1"); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			if phase == "pending" {
				pause()
			}
			return s.supervisor.RestartContext(ctx)
		}
		s.journalAppendFn = func(entry map[string]any) error {
			if err := s.journal.Append(entry); err != nil {
				return err
			}
			if entry["status"] == "completed" && phase == "completed" {
				pause()
			}
			return nil
		}
		_, e := s.handleConnectionStart(params)
		t.Fatalf("barrier not reached: %v", e)
	}
	for _, phase := range []string{"pending", "completed"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestE04ProcessBoundary$")
			cmd.Env = append(os.Environ(), "BM_TEST_E04_DIR="+dir, "BM_TEST_E04_PHASE="+phase)
			r, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var signal string
			_, scanErr := fmt.Fscanln(r, &signal)
			killErr := cmd.Process.Kill()
			waitErr := cmd.Wait()
			if signal != "committed" || scanErr != nil || killErr != nil || waitErr == nil {
				t.Fatalf("signal %q scan=%v kill=%v wait=%v", signal, scanErr, killErr, waitErr)
			}
			s, err := NewServer(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.reconcileConnectionStatus(); err != nil {
				t.Fatal(err)
			}
			st, err := s.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			want := SessionRecovery
			if phase == "completed" {
				want = SessionStopped
			}
			if connStatus(st) != want {
				t.Fatal(connStatus(st))
			}
			raw, err := os.ReadFile(filepath.Join(dir, "request"))
			if err != nil {
				t.Fatal(err)
			}
			var params struct {
				Rev json.Number `json:"expected_config_rev"`
			}
			if err = json.Unmarshal(raw, &params); err != nil {
				t.Fatal(err)
			}
			out, e := s.handleConnectionStart(map[string]any{"operation_id": "e04", "expected_config_rev": params.Rev})
			if phase == "pending" && (e == nil || e.Kind != protocol.KindOutcomeUnknown) {
				t.Fatalf("unconfirmed result: %v", e)
			}
			if phase == "completed" && (e != nil || out["status"] != SessionRunning) {
				t.Fatalf("lost completed result: %v %v", out, e)
			}
			b, err := os.ReadFile(filepath.Join(dir, "effects"))
			if err != nil || string(b) != "1" {
				t.Fatal("effect count", string(b), err)
			}
			after, err := s.store.Load()
			if err != nil || after.Revision != st.Revision {
				t.Fatal("duplicate mutation", err)
			}
		})
	}
}
func TestReadyRequiresSameGeneration(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seedValidProfile(t, s)
	st, err := s.saveSessionStart()
	if err != nil {
		t.Fatal(err)
	}
	gen := connGeneration(st)
	for _, n := range []int{gen - 1, gen + 1} {
		if _, err = s.commitReady(n); err == nil {
			t.Fatal("accepted", n)
		}
	}
	if _, err = s.commitReady(gen); err != nil {
		t.Fatal(err)
	}
	if _, err = s.commitReady(gen); err == nil {
		t.Fatal("duplicate Ready")
	}
}
