package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/go/internal/worker"
)

func helperRunner(t *testing.T, runTimeout time.Duration) *worker.Runner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return worker.NewRunner(worker.Options{
		BinPath:         exe,
		BinArgs:         []string{"-test.run=TestHelperProcess"},
		Env:             append(os.Environ(), helperEnv+"=1"),
		Generation:      1,
		ReadyTimeout:    5 * time.Second,
		RunTimeout:      runTimeout,
		ShutdownTimeout: 2 * time.Second,
	})
}

func waitForTerminal(t *testing.T, q *jobs.Queue, id string) (jobs.State, map[string]any, error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, result, jerr, ok := q.Get(id)
		if ok && st.Terminal() {
			return st, result, jerr
		}
		if time.Now().After(deadline) {
			t.Fatalf("задание %s не терминально за 10s", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestJobsWorkerResult — композиция jobs+worker (реальный дочерний процесс):
// задание исполняется воркером, результат (отчёт) читается через jobs.Get.
func TestJobsWorkerResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := jobs.New(ctx, 5, nil)
	runner := helperRunner(t, 10*time.Second)
	id, err := q.Submit("diag", func(ctx context.Context, j *jobs.Job) error {
		rep, err := runner.Run(ctx, "launch-1", map[string]any{"mode": "ok", "n": 1})
		if err != nil {
			return err
		}
		j.SetResult(rep.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, result, jerr := waitForTerminal(t, q, id)
	if st != jobs.StateSucceeded {
		t.Fatalf("состояние = %s, ошибка = %v", st, jerr)
	}
	if result == nil || result["status"] != "ok" {
		t.Errorf("результат = %v, хотим status=ok", result)
	}
	if rep, ok := result["echo"].(map[string]any); !ok || rep["mode"] != "ok" {
		t.Errorf("эхо задания = %v", result["echo"])
	}
}

// TestJobsWorkerCrash — падение воркера: задание failed (не зависает).
func TestJobsWorkerCrash(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := jobs.New(ctx, 5, nil)
	runner := helperRunner(t, 10*time.Second)
	id, err := q.Submit("diag", func(ctx context.Context, j *jobs.Job) error {
		_, err := runner.Run(ctx, "launch-2", map[string]any{"mode": "crash"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, jerr := waitForTerminal(t, q, id)
	if st != jobs.StateFailed {
		t.Errorf("состояние = %s, хотим failed (err=%v)", st, jerr)
	}
}

// TestJobsWorkerCancel — отмена задания во время работы воркера:
// намерение отмены до Cancel, итог cancelled.
func TestJobsWorkerCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := jobs.New(ctx, 5, nil)
	runner := helperRunner(t, 30*time.Second)
	started := make(chan struct{})
	id, err := q.Submit("diag", func(ctx context.Context, j *jobs.Job) error {
		close(started)
		_, err := runner.Run(ctx, "launch-3", map[string]any{"mode": "hang"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	// Даём воркеру время дойти до задания, затем отменяем.
	time.Sleep(100 * time.Millisecond)
	if cerr := q.Cancel(id); cerr != nil {
		t.Fatalf("cancel: %v", cerr)
	}
	st, _, jerr := waitForTerminal(t, q, id)
	if st != jobs.StateCancelled {
		t.Errorf("состояние = %s, хотим cancelled (err=%v)", st, jerr)
	}
}
