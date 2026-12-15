package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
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

// TestChecksRunRestartReplay — после перезапуска повтор читает результат
// из журнала и не создаёт новую работу (Q4-D04).
func TestChecksRunRestartReplay(t *testing.T) {
	dir := t.TempDir()
	params := map[string]any{"operation_id": "op-restart", "targets": []any{"http://127.0.0.1:1"}}

	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s1.SetChecksRun(fakeChecksRun(t))
	out, e := s1.dispatch("checks.run", params)
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	if jobID == "" {
		t.Fatalf("job_id пуст: %v", out)
	}
	st, _, _ := waitTerminal(t, s1, jobID)
	if st != jobs.StateSucceeded {
		t.Fatalf("состояние = %s", st)
	}

	// Новый экземпляр на том же профиле: повтор — тот же результат, без работы.
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.SetChecksRun(fakeChecksRun(t))
	out2, e := s2.dispatch("checks.run", params)
	if e != nil {
		t.Fatal(e)
	}
	if out2["job_id"] != jobID {
		t.Errorf("повтор после перезапуска: %v, хотим job_id %s", out2, jobID)
	}
	if n := s2.jobsQueue.Len(); n != 0 {
		t.Errorf("после перезапуска очередь = %d, хотим 0 (работа не повторяется)", n)
	}
}

// TestChecksRunRestartPending — намерение без итога: перезапуск не
// повторяет эффект вслепую (Q4-D04).
func TestChecksRunRestartPending(t *testing.T) {
	dir := t.TempDir()
	params := map[string]any{"operation_id": "op-pending-restart", "targets": []any{"http://127.0.0.1:1"}}
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.journal.Append(map[string]any{
		"operation_id": "op-pending-restart", "method": "checks.run", "status": "pending",
		"digest": operations.Fingerprint(params),
	}); err != nil {
		t.Fatal(err)
	}
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.SetChecksRun(fakeChecksRun(t))
	if _, e := s2.dispatch("checks.run", params); e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("ожидался OUTCOME_UNKNOWN: %v", e)
	}
	if n := s2.jobsQueue.Len(); n != 0 {
		t.Errorf("очередь = %d, хотим 0", n)
	}
}

// TestJobIDsInstanceScoped — job_id разных экземпляров не совпадают даже
// при одинаковой нумерации (Q4-D04).
func TestJobIDsInstanceScoped(t *testing.T) {
	s1, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id1, err := s1.jobsQueue.Submit("t", func(ctx context.Context, j *jobs.Job) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s2.jobsQueue.Submit("t", func(ctx context.Context, j *jobs.Job) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Errorf("job_id экземпляров совпадают: %s", id1)
	}
	if !strings.Contains(id1, s1.InstanceID()) || !strings.Contains(id2, s2.InstanceID()) {
		t.Errorf("job_id без префикса экземпляра: %s, %s", id1, id2)
	}
}

// TestChecksRunConcurrentSameKey — одновременные клиенты с одним ключом
// (Q4-D03): один job_id, одна работа в очереди.
func TestChecksRunConcurrentSameKey(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	params := map[string]any{"operation_id": "op-concurrent", "targets": []any{"http://127.0.0.1:1"}}
	results := make([]map[string]any, 4)
	errs := make([]*protocol.Error, 4)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out, e := s.dispatch("checks.run", params)
			results[i] = out
			errs[i] = e
		}(i)
	}
	wg.Wait()
	for i := range 4 {
		if errs[i] != nil {
			t.Fatalf("клиент %d: %v", i, errs[i])
		}
		if results[i]["job_id"] != results[0]["job_id"] {
			t.Errorf("клиент %d: job_id %v, хотим %v", i, results[i]["job_id"], results[0]["job_id"])
		}
	}
	if n := s.jobsQueue.Len(); n != 1 {
		t.Errorf("очередь = %d заданий, хотим 1", n)
	}
}

// TestChecksRunEvents — события жизненного цикла задания (Q4-R06):
// запуск, прогресс по целям, завершение — с идентификаторами.
func TestChecksRunEvents(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(fakeChecksRun(t))
	sub, err := s.Bus().Subscribe(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Bus().Unsubscribe(sub)
	out, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-events",
		"targets":      []any{"http://127.0.0.1:1", "http://127.0.0.1:2"},
	})
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	counts := map[string]int{}
	finished := false
	deadline := time.After(5 * time.Second)
	for !finished {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("канал событий закрыт")
			}
			data, _ := ev.Data.(map[string]any)
			if id, _ := data["job_id"].(string); id != jobID {
				continue
			}
			counts[ev.Type]++
			if ev.Type == "job.finished" {
				finished = true
			}
		case <-deadline:
			t.Fatalf("событий нет: %v", counts)
		}
	}
	if counts["job.started"] != 1 {
		t.Errorf("job.started = %d, хотим 1: %v", counts["job.started"], counts)
	}
	if counts["job.progress"] != 2 {
		t.Errorf("job.progress = %d, хотим 2 (по одной на цель): %v", counts["job.progress"], counts)
	}
	if counts["job.finished"] != 1 {
		t.Errorf("job.finished = %d, хотим 1: %v", counts["job.finished"], counts)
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
