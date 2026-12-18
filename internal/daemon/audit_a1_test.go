package daemon

// Аудит A1 (S03–S06, INV-001/006/009): причины отказа start различаются
// настоящим надзором (без швов restartWorkerFn/waitWorkerFn): отказ spawn,
// выход до Ready, истечение Ready, отмена, поздний Ready и тайм-аут после
// отправки запроса. Для каждого сценария сверяются первый ответ,
// operations.get, повтор и новый Server на том же диске; повтор не меняет
// счётчик запусков worker'а; двойной сбой оставляет pending и UNKNOWN.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// auditHangHandle — worker, который никогда не готов и не выходит сам;
// ready-канал хранится для сценария позднего Ready.
type auditHangHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *auditHangHandle) Ready() <-chan struct{} { return h.ready }
func (h *auditHangHandle) Wait() error            { return <-h.done }
func (h *auditHangHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

// auditCrashHandle — процесс, умирающий до рукопожатия Ready.
type auditCrashHandle struct{ done chan error }

func (h *auditCrashHandle) Ready() <-chan struct{} { return nil }
func (h *auditCrashHandle) Wait() error            { return <-h.done }
func (h *auditCrashHandle) Kill() error            { return nil }

// startAuditDaemon — демон с настоящим надзором и малым бюджетом: первый
// spawn готовый (надзор running), последующие — по afterFirst. Возвращает
// счётчик запусков worker'а (эффект).
func startAuditDaemon(t *testing.T, cfg supervisor.Config, afterFirst func(n int) (supervisor.Handle, error)) (*Server, *atomic.Int64, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	var spawns atomic.Int64
	s.supervisorConfig = &cfg
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		n := int(spawns.Add(1))
		if n == 1 {
			h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
			close(h.ready)
			return h, nil
		}
		return afterFirst(n)
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	awaitSupervisorState(t, s, supervisor.StateRunning)
	return s, &spawns, dir
}

func auditCfg() supervisor.Config {
	return supervisor.Config{
		ReadyTimeout: 100 * time.Millisecond,
		MaxRestarts:  2,
		Window:       time.Minute,
		BaseDelay:    5 * time.Millisecond,
		MaxDelay:     10 * time.Millisecond,
	}
}

func awaitSupervisorState(t *testing.T, s *Server, want supervisor.State) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.supervisor.State() != want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.supervisor.State() != want {
		t.Fatalf("надзор = %s, хотим %s", s.supervisor.State(), want)
	}
}

func auditParams(id string, rev int) map[string]any {
	return map[string]any{"operation_id": id, "expected_config_rev": json.Number(fmtRev(rev))}
}

// auditCheckRepeat — повтор и новый Server на том же диске: тот же код
// отказа, счётчик запусков не растёт (INV-006: повтор без эффекта).
func auditCheckRepeat(t *testing.T, s *Server, dir string, params map[string]any, wantCode string, spawns *atomic.Int64, method string) {
	t.Helper()
	before := spawns.Load()
	_, e2 := s.dispatch(method, params)
	if e2 == nil || e2.Kind != protocol.KindBusy {
		t.Fatalf("повтор: err=%v, хотим BUSY", e2)
	}
	if got := failureData(e2)["reason_code"]; got != wantCode {
		t.Errorf("повтор reason_code = %v, хотим %s", got, wantCode)
	}
	if spawns.Load() != before {
		t.Errorf("повтор изменил счётчик запусков: %d -> %d", before, spawns.Load())
	}
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, e3 := s2.dispatch(method, params)
	if e3 == nil || e3.Kind != protocol.KindBusy {
		t.Fatalf("повтор на новом Server: err=%v, хотим BUSY", e3)
	}
	if got := failureData(e3)["reason_code"]; got != wantCode {
		t.Errorf("новый Server reason_code = %v, хотим %s", got, wantCode)
	}
	if spawns.Load() != before {
		t.Errorf("новый Server изменил счётчик запусков: %d -> %d", before, spawns.Load())
	}
}

func auditCheckJournal(t *testing.T, s *Server, id, wantCode string) {
	t.Helper()
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": id})
	if perr != nil {
		t.Fatal(perr)
	}
	if rec["status"] != "failed" {
		t.Fatalf("operations.get status = %v, хотим failed", rec["status"])
	}
	result, _ := rec["result"].(map[string]any)
	if result["reason_code"] != wantCode {
		t.Errorf("журнал reason_code = %v, хотим %s", result["reason_code"], wantCode)
	}
}

// TestAuditReadyDeadline — worker не подтверждает Ready: первый ответ BUSY
// с WORKER_READY_TIMEOUT (типизированная причина надзора, не текст ошибки).
func TestAuditReadyDeadline(t *testing.T) {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		return &auditHangHandle{done: make(chan error, 1)}, nil
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-deadline", rev)
	_, e := s.dispatch("connection.start", params)
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", e)
	}
	if got := failureData(e)["reason_code"]; got != ReasonWorkerReadyTimeout {
		t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerReadyTimeout)
	}
	awaitSupervisorState(t, s, supervisor.StateDegraded)
	auditCheckJournal(t, s, "audit-deadline", ReasonWorkerReadyTimeout)
	auditCheckRepeat(t, s, dir, params, ReasonWorkerReadyTimeout, spawns, "connection.start")
}

// TestAuditSpawnErrorBranch — противоположная ветка: отказ spawn.
func TestAuditSpawnErrorBranch(t *testing.T) {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		return nil, errors.New("нет бинарника")
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-spawn-error", rev)
	_, e := s.dispatch("connection.start", params)
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", e)
	}
	if got := failureData(e)["reason_code"]; got != ReasonWorkerRestartFailed {
		t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerRestartFailed)
	}
	awaitSupervisorState(t, s, supervisor.StateDegraded)
	auditCheckJournal(t, s, "audit-spawn-error", ReasonWorkerRestartFailed)
	auditCheckRepeat(t, s, dir, params, ReasonWorkerRestartFailed, spawns, "connection.start")
}

// TestAuditExitedBeforeReadyBranch — выход до Ready отличается и от отказа
// spawn, и от тайм-аута (S05).
func TestAuditExitedBeforeReadyBranch(t *testing.T) {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		h := &auditCrashHandle{done: make(chan error, 1)}
		h.done <- errors.New("авария до Ready")
		return h, nil
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-exit-early", rev)
	_, e := s.dispatch("connection.start", params)
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", e)
	}
	if got := failureData(e)["reason_code"]; got != ReasonWorkerExitBeforeReady {
		t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerExitBeforeReady)
	}
	awaitSupervisorState(t, s, supervisor.StateDegraded)
	auditCheckJournal(t, s, "audit-exit-early", ReasonWorkerExitBeforeReady)
	auditCheckRepeat(t, s, dir, params, ReasonWorkerExitBeforeReady, spawns, "connection.start")
}

// TestAuditCancelBranch — отмена остановкой демона приоритетна над причиной
// цикла: WORKER_START_CANCELLED в ответе и журнале.
func TestAuditCancelBranch(t *testing.T) {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		return &auditHangHandle{done: make(chan error, 1)}, nil
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-cancel", rev)
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", params)
		startCh <- dispatchResult{out, e}
	}()
	// Дождаться цикла перезапуска (надзор уже принял запрос).
	deadline := time.Now().Add(5 * time.Second)
	for spawns.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if spawns.Load() < 2 {
		t.Fatal("цикл перезапуска не начался")
	}
	// Клиент видит состояние starting: stop передаёт актуальную ревизию.
	snap0, perr0 := s.dispatch("state.get", nil)
	if perr0 != nil {
		t.Fatal(perr0)
	}
	stopOut, stopErr := s.dispatch("connection.stop", map[string]any{
		"operation_id":        "audit-cancel-stop",
		"expected_config_rev": json.Number(fmtRev(intFromValue(snap0["revision"]))),
	})
	if stopErr != nil {
		t.Fatalf("stop: %v", stopErr)
	}
	if stopOut["status"] != SessionStopped {
		t.Fatalf("stop: %v", stopOut)
	}
	sres := awaitDispatch(t, startCh, "connection.start")
	if sres.err == nil || sres.err.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", sres.err)
	}
	if got := failureData(sres.err)["reason_code"]; got != ReasonWorkerStartCancelled {
		t.Errorf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
	}
	auditCheckJournal(t, s, "audit-cancel", ReasonWorkerStartCancelled)
	awaitSupervisorState(t, s, supervisor.StateDegraded)
	auditCheckRepeat(t, s, dir, params, ReasonWorkerStartCancelled, spawns, "connection.start")
}

// TestAuditLateReadyBranch — поздний Ready устаревшей попытки не подтверждает
// новое поколение и не меняет состояние (S06).
func TestAuditLateReadyBranch(t *testing.T) {
	var late *auditHangHandle
	s, spawns, _ := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		h := &auditHangHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		late = h
		return h, nil
	})
	rev := seedValidProfile(t, s)
	_, e := s.dispatch("connection.start", auditParams("audit-late-ready", rev))
	if e == nil || failureData(e)["reason_code"] != ReasonWorkerReadyTimeout {
		t.Fatalf("старт: err=%v, хотим BUSY/WORKER_READY_TIMEOUT", e)
	}
	awaitSupervisorState(t, s, supervisor.StateDegraded)
	genBefore := s.workerGen.Load()
	// Поздний Ready: надзор уже завершил цикл — поколение не растёт.
	close(late.ready)
	time.Sleep(50 * time.Millisecond)
	if s.workerGen.Load() != genBefore {
		t.Errorf("поздний Ready увеличил workerGen: %d -> %d", genBefore, s.workerGen.Load())
	}
	if s.supervisor.State() == supervisor.StateRunning {
		t.Error("поздний Ready вернул надзор в running")
	}
	if spawns.Load() == 0 {
		t.Error("worker не запускался")
	}
}

// TestAuditTimeoutAfterRequestSent — запрос принят, но цикл длиннее бюджета
// ожидания: тайм-аут результата (не отказ принятия) — WORKER_READY_TIMEOUT.
func TestAuditTimeoutAfterRequestSent(t *testing.T) {
	cfg := auditCfg()
	cfg.MaxRestarts = 1000 // цикл заведомо длиннее ReadyTimeout+3s
	s, spawns, dir := startAuditDaemon(t, cfg, func(int) (supervisor.Handle, error) {
		return &auditHangHandle{done: make(chan error, 1)}, nil
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-timer", rev)
	_, e := s.dispatch("connection.start", params)
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", e)
	}
	if got := failureData(e)["reason_code"]; got != ReasonWorkerReadyTimeout {
		t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerReadyTimeout)
	}
	s.Stop() // цикл надзора остановлен; счётчик эффектов стабилен
	auditCheckJournal(t, s, "audit-timer", ReasonWorkerReadyTimeout)
	auditCheckRepeat(t, s, dir, params, ReasonWorkerReadyTimeout, spawns, "connection.start")
}

// TestAuditDoubleFailurePending — двойной сбой (отказ worker + ошибка записи
// итога): на диске pending, повтор и новый Server дают UNKNOWN без эффекта.
func TestAuditDoubleFailurePending(t *testing.T) {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		return nil, errors.New("нет бинарника")
	})
	rev := seedValidProfile(t, s)
	params := auditParams("audit-double-fail", rev)
	s.journalAppendFn = func(entry map[string]any) error {
		if entry["status"] == "failed" {
			return errors.New("журнал: диск полон")
		}
		return s.journal.Append(entry)
	}
	out, e := s.dispatch("connection.start", params)
	if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("старт: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
	}
	data := failureData(e)
	if data["reason_code"] != ReasonWorkerRestartFailed || data["journal_error"] != "не удалось записать итог операции" {
		t.Errorf("data = %v", data)
	}
	if data["status"] != "pending" {
		t.Errorf("status = %v, хотим pending", data["status"])
	}
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": "audit-double-fail"})
	if perr != nil {
		t.Fatal(perr)
	}
	if rec["status"] != "pending" || rec["result"] != nil {
		t.Fatalf("operations.get = %v, хотим pending/nil", rec)
	}
	_, e2 := s.dispatch("connection.start", params)
	if e2 == nil || e2.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("повтор = %v, хотим OUTCOME_UNKNOWN", e2)
	}
	if got := failureData(e2); got["status"] != "pending" || got["reason_code"] != ReasonUnknown {
		t.Errorf("повтор data = %v, хотим pending/UNKNOWN", got)
	}
	before := spawns.Load()
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, e3 := s2.dispatch("connection.start", params)
	if e3 == nil || e3.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("повтор на новом Server = %v, хотим OUTCOME_UNKNOWN", e3)
	}
	if got := failureData(e3); got["status"] != "pending" || got["reason_code"] != ReasonUnknown {
		t.Errorf("новый Server data = %v, хотим pending/UNKNOWN", got)
	}
	if spawns.Load() != before {
		t.Errorf("повтор изменил счётчик запусков: %d -> %d", before, spawns.Load())
	}
}
