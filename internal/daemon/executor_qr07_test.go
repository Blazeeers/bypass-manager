package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeExecutor — фиктивный исполнитель сеанса: записывает вызовы Start/Stop
// и поколение, имитирует отказ и подтверждение чужого поколения.
type fakeExecutor struct {
	mu     sync.Mutex
	starts []int64
	stops  int
	// confirmGeneration — поколение, которое исполнитель подтверждает
	// (0 — подтверждает поколение кандидата; иначе чужое поколение).
	confirmGeneration int64
	failStart         bool
	// failErr — вернуть ошибку запуска (сценарная причина/стадия).
	failErr error
	status  ExecutorStatus
}

func (f *fakeExecutor) Start(ctx context.Context, cand ExecutorCandidate) (ExecutorStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, cand.Generation)
	if f.failErr != nil {
		return ExecutorStatus{}, f.failErr
	}
	if f.failStart {
		// Generation совпадает с кандидатом: отказ именно по Running=false
		// (стадия observer_stopped), а не по чужому поколению.
		return ExecutorStatus{Reason: "отказ запуска", Generation: cand.Generation}, nil
	}
	gen := cand.Generation
	if f.confirmGeneration > 0 {
		gen = f.confirmGeneration
	}
	f.status = ExecutorStatus{Running: true, Generation: gen, ListenAddr: "127.0.0.1:9"}
	return f.status, nil
}

func (f *fakeExecutor) Stop(ctx context.Context) (ExecutorStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	f.status = ExecutorStatus{}
	return f.status, nil
}

func (f *fakeExecutor) Status() ExecutorStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func seedEndpointProfile(t *testing.T, s *Server) int {
	t.Helper()
	rev := seedValidProfile(t, s) // rev=3, active_node=node-a, каталог rev=1
	src := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"node-a","name":"Node A","endpoint":"127.0.0.1:9"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "qr07-endpoint", src, rev)
	waitJob(t, s, jobID)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return st.Revision
}

// TestExecutorStartRequiresConfirmationQR07 — running публикуется только
// после подтверждения исполнителя: отказ запуска — degraded, ложного сеанса нет.
func TestExecutorStartRequiresConfirmationQR07(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{failStart: true}
	s.SetSessionExecutor(ex)
	rev := seedEndpointProfile(t, s)
	out, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr07-start-fail", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if out != nil {
		t.Fatalf("старт при отказе исполнителя вернул результат: %v", out)
	}
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт при отказе исполнителя: %v", e)
	}
	st, _ := s.store.Load()
	if status := connStatus(st); status != SessionDegraded {
		t.Fatalf("состояние после отказа = %v, хотим degraded", status)
	}
	health, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	rd, _ := health["readiness"].(map[string]any)
	if rd["session"] != false || rd["executor"] != false {
		t.Fatalf("readiness после отказа = %v", rd)
	}
}

// TestExecutorStartConfirmsGenerationQR07 — подтверждённый запуск: running,
// поколение исполнителя совпадает с поколением сеанса, health показывает
// исполнитель отдельно.
func TestExecutorStartConfirmsGenerationQR07(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	rev := seedEndpointProfile(t, s)
	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr07-start-ok", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	if start["status"] != "running" {
		t.Fatalf("start = %v", start)
	}
	gen := int64(intFromValue(start["generation"]))
	ex.mu.Lock()
	starts := append([]int64(nil), ex.starts...)
	ex.mu.Unlock()
	if len(starts) != 1 || starts[0] != gen {
		t.Fatalf("вызовы Start = %v, поколение сеанса = %d", starts, gen)
	}
	health, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	executorState, _ := health["executor"].(map[string]any)
	if executorState["ready"] != true || intFromValue(executorState["generation"]) != int(gen) {
		t.Fatalf("health executor = %v", health["executor"])
	}
}

// TestExecutorLateOldGenerationRejectedQR07 — Ready чужого (прежнего)
// поколения не подтверждает новый сеанс.
func TestExecutorLateOldGenerationRejectedQR07(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{confirmGeneration: 99} // подтверждает чужое поколение
	s.SetSessionExecutor(ex)
	rev := seedEndpointProfile(t, s)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr07-start-late", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт с поздним Ready чужого поколения: %v", e)
	}
	st, _ := s.store.Load()
	if status := connStatus(st); status != SessionDegraded {
		t.Fatalf("состояние = %v, хотим degraded", status)
	}
}

// TestExecutorStopWaitsAndRestartSingleGenerationQR07 — остановка ждёт выхода
// процесса исполнителя; перезапуск не допускает двух активных поколений
// (Stop прежнего поколения до Start нового).
func TestExecutorStopWaitsAndRestartSingleGenerationQR07(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	rev := seedEndpointProfile(t, s)
	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr07-sr-start", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	rev = revOf(t, start)
	stop, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "qr07-sr-stop", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("stop: %v", e)
	}
	if stop["status"] != "stopped" {
		t.Fatalf("stop = %v", stop)
	}
	ex.mu.Lock()
	stops := ex.stops
	ex.mu.Unlock()
	if stops != 1 {
		t.Fatalf("остановок исполнителя = %d, хотим 1", stops)
	}
	// Перезапуск из stopped: Stop не требуется (процесса нет), Start — новое поколение.
	restart, e := s.dispatch("connection.restart", map[string]any{
		"operation_id": "qr07-sr-restart", "expected_config_rev": json.Number(fmtRev(revOf(t, stop))),
	})
	if e != nil {
		t.Fatalf("restart: %v", e)
	}
	if restart["status"] != "running" {
		t.Fatalf("restart = %v", restart)
	}
	ex.mu.Lock()
	starts := append([]int64(nil), ex.starts...)
	ex.mu.Unlock()
	if len(starts) != 2 {
		t.Fatalf("вызовы Start = %v, хотим 2", starts)
	}
	if starts[0] == starts[1] {
		t.Fatalf("поколение не изменилось при перезапуске: %v", starts)
	}
	// Два активных поколения не допускаются: Stop прежнего перед Start нового.
	ex.mu.Lock()
	stops = ex.stops
	ex.mu.Unlock()
	if stops != 1 {
		t.Fatalf("остановок при перезапуске из stopped = %d, хотим 1 (без процесса Stop не вызывается повторно)", stops)
	}
}

// TestExecutorHealthWithoutExecutorQR07 — без подключённого исполнителя
// health честно показывает недоступность с причиной, ложного ready нет.
func TestExecutorHealthWithoutExecutorQR07(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr07-noexec-start", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e != nil {
		t.Fatalf("start без исполнителя (worker-only путь): %v", e)
	}
	health, e := s.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	executorState, _ := health["executor"].(map[string]any)
	if executorState["ready"] != false {
		t.Fatalf("executor.ready = %v без исполнителя", executorState["ready"])
	}
	if executorState["reason"] == "" {
		t.Error("причина недоступности исполнителя пуста")
	}
	rd, _ := health["readiness"].(map[string]any)
	if rd["executor"] != false {
		t.Fatalf("readiness.executor = %v", rd["executor"])
	}
}
