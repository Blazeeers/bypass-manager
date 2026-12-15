package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func fakeChecksRun(t *testing.T) checksRunFunc {
	t.Helper()
	return func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
		return map[string]any{"outcome": "ok", "target": task["target"], "launch_id": launchID}, nil
	}
}

func waitTerminal(t *testing.T, s *Server, jobID string) (jobs.State, map[string]any, error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, result, jerr, ok := s.jobsQueue.Get(jobID)
		if ok && st.Terminal() {
			return st, result, jerr
		}
		if time.Now().After(deadline) {
			t.Fatalf("задание %s не терминально за 10s", jobID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestChecksRunEndToEnd — сквозной запуск: operation_id → задание в очереди
// → реальный исполнитель → результат читаем через jobs.get-путь (Get).
func TestChecksRunEndToEnd(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	out, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-checks-1",
		"targets":      []any{"http://127.0.0.1:1", "http://127.0.0.1:2"},
	})
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	if jobID == "" || out["state"] != "queued" {
		t.Fatalf("ответ = %v", out)
	}
	st, result, jerr := waitTerminal(t, s, jobID)
	if st != jobs.StateSucceeded {
		t.Fatalf("состояние = %s, ошибка = %v", st, jerr)
	}
	results, _ := result["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("результатов = %d, хотим 2: %v", len(results), result)
	}
}

// TestChecksRunReplay — повтор с тем же ключом не создаёт вторую работу.
func TestChecksRunReplay(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	params := map[string]any{"operation_id": "op-replay", "targets": []any{"http://127.0.0.1:1"}}
	first, e := s.dispatch("checks.run", params)
	if e != nil {
		t.Fatal(e)
	}
	second, e := s.dispatch("checks.run", params)
	if e != nil {
		t.Fatal(e)
	}
	if first["job_id"] != second["job_id"] {
		t.Errorf("повтор дал другой job_id: %v vs %v", first, second)
	}
	if n := s.jobsQueue.Len(); n != 1 {
		t.Errorf("очередь = %d заданий, хотим 1", n)
	}
	// Иной отпечаток при том же ключе — конфликт.
	if _, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-replay", "targets": []any{"http://127.0.0.1:2"},
	}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Errorf("ожидался OPERATION_CONFLICT: %v", e)
	}
}

// TestChecksRunInvalidTargets — допустимые цели: только http/https с хостом.
func TestChecksRunInvalidTargets(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	tests := []map[string]any{
		{"operation_id": "op-bad-1", "targets": "http://example.com"},
		{"operation_id": "op-bad-2", "targets": []any{"ftp://example.com"}},
		{"operation_id": "op-bad-3", "targets": []any{123}},
		{"operation_id": "op-bad-4", "targets": []any{}},
		{"operation_id": "op-bad-5"},
	}
	for _, params := range tests {
		if _, e := s.dispatch("checks.run", params); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%v: ожидался INVALID_PARAMS: %v", params, e)
		}
	}
	if n := s.jobsQueue.Len(); n != 0 {
		t.Errorf("невалидные цели не должны создавать задания: %d", n)
	}
}

// TestChecksRunBusy — переполнение очереди: BUSY без задания.
func TestChecksRunBusy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	s.jobsQueue = jobs.New(context.Background(), 1, nil)
	block := make(chan struct{})
	defer close(block)
	if _, err := s.jobsQueue.Submit("block", func(ctx context.Context, j *jobs.Job) error {
		<-block
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-busy", "targets": []any{"http://127.0.0.1:1"},
	}); e == nil || e.Kind != protocol.KindBusy {
		t.Errorf("ожидался BUSY: %v", e)
	}
}

// TestChecksRunOutcomeUnknown — намерение записано, итог не записан:
// повтор не вслепую.
func TestChecksRunOutcomeUnknown(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	// Имитация аварии: только намерение в журнале (с тем же отпечатком).
	params := map[string]any{"operation_id": "op-interrupted", "targets": []any{"http://127.0.0.1:1"}}
	if err := s.journal.Append(map[string]any{
		"operation_id": "op-interrupted", "method": "checks.run", "status": "pending",
		"digest": operations.Fingerprint(params),
	}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("checks.run", params); e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("ожидался OUTCOME_UNKNOWN: %v", e)
	}
}

// TestChecksRunWorkerFailure — исполнитель падает: задание failed,
// ошибка задания читаема.
func TestChecksRunWorkerFailure(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
		return nil, errors.New("worker упал")
	})
	out, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-fail", "targets": []any{"http://127.0.0.1:1"},
	})
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	st, _, jerr := waitTerminal(t, s, jobID)
	if st != jobs.StateFailed || jerr == nil {
		t.Errorf("состояние = %s, ошибка = %v", st, jerr)
	}
}
