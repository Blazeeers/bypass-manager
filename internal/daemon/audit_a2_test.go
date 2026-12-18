package daemon

// Аудит A2 (J01): handlePanicDisableAll — немедленное прекращение работы
// отделено от долговременной фиксации. Отказ журнала не отменяет очистку
// принадлежащих ядру ресурсов; защитный флаг panic_disabled пишется
// независимо, если хранилище доступно; неопределённый итог сообщается
// OUTCOME_UNKNOWN со всеми полями; при невозможности записи гарантия после
// перезапуска отсутствует явно; фиктивный completed не добавляется.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// auditFakeExecutor — живой исполнитель сеанса: Stop подтверждён наблюдением.
type auditFakeExecutor struct {
	mu      sync.Mutex
	running bool
	stopped int
}

func (e *auditFakeExecutor) Start(context.Context, ExecutorCandidate) (ExecutorStatus, error) {
	e.mu.Lock()
	e.running = true
	e.mu.Unlock()
	return ExecutorStatus{Engine: "xray", Running: true}, nil
}

func (e *auditFakeExecutor) Stop(context.Context) (ExecutorStatus, error) {
	e.mu.Lock()
	e.stopped++
	e.running = false
	e.mu.Unlock()
	return ExecutorStatus{Engine: "xray"}, nil
}

func (e *auditFakeExecutor) Status() ExecutorStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ExecutorStatus{Engine: "xray", Running: e.running}
}

func (e *auditFakeExecutor) stopCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopped
}

// auditPanicServer — демон с настоящим надзором, живым исполнителем и чужим
// ресурсом в состоянии; сеанс запущен (running, generation 1).
func auditPanicServer(t *testing.T, dir string) (*Server, *atomic.Int32, *auditFakeExecutor) {
	t.Helper()
	var spawns atomic.Int32
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		spawns.Add(1)
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	waitSupervisorRunning(t, s)
	ex := &auditFakeExecutor{running: true}
	s.SetSessionExecutor(ex)
	seedValidProfile(t, s)
	if _, err := s.store.Save(func(st *storage.State) {
		conn := connMap(st)
		conn["status"] = SessionRunning
		conn["generation"] = 1
		conn["observation"] = ObsSupervisorWorker
		st.Data["foreign_object"] = map[string]any{"owner": "other-app", "value": 7}
	}); err != nil {
		t.Fatal(err)
	}
	return s, &spawns, ex
}

func auditAssertForeignIntact(t *testing.T, s *Server) {
	t.Helper()
	loaded, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := loaded.Data["foreign_object"].(map[string]any)
	if foreign["owner"] != "other-app" || intFromValue(foreign["value"]) != 7 {
		t.Errorf("чужой ресурс изменён: %v", loaded.Data["foreign_object"])
	}
}

// TestAuditPanicIntentFailure — отказ журнала (одна отказавшая storage):
// очистка выполнена, флаг сохранён, все поля ответа проверены; повтор,
// рестарт и явный panic.resume без лишнего цикла надзора.
func TestAuditPanicIntentFailure(t *testing.T) {
	dir := t.TempDir()
	s, spawns, ex := auditPanicServer(t, dir)
	s.journalAppendFn = func(map[string]any) error {
		return errors.New("журнал: диск полон")
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "audit-panic-journal"})
	if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("panic: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
	}
	data := failureData(e)
	// Все поля ответа.
	if data["operation_id"] != "audit-panic-journal" {
		t.Errorf("operation_id = %v", data["operation_id"])
	}
	if data["journal_error"] != "не удалось записать намерение операции" {
		t.Errorf("journal_error = %v", data["journal_error"])
	}
	if data["panic_disabled_persisted"] != true {
		t.Errorf("panic_disabled_persisted = %v, хотим true (хранилище доступно)", data["panic_disabled_persisted"])
	}
	if len(data["uncertain"].([]string)) != 0 || len(data["failed"].([]string)) != 0 {
		t.Errorf("uncertain/failed не пусты: %v %v", data["uncertain"], data["failed"])
	}
	completed, _ := data["completed"].([]string)
	for _, want := range []string{"worker_supervisor", "session", "session_executor"} {
		if !hasItem(completed, want) {
			t.Errorf("completed = %v, не содержит %s", completed, want)
		}
	}
	// Очистка выполнена: живой исполнитель остановлен.
	if ex.stopCount() == 0 {
		t.Error("исполнитель не останавливался при отказе журнала")
	}
	// Фиксация: флаг и сеанс сохранены (журнал не блокирует хранилище).
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Data["panic_disabled"] != true || connStatus(st) != SessionStopped {
		t.Errorf("состояние после panic: %v", st.Data)
	}
	auditAssertForeignIntact(t, s)
	// Фиктивный completed не добавлен: записи в журнале нет.
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": "audit-panic-journal"})
	if perr != nil {
		t.Fatal(perr)
	}
	if rec["status"] != "unknown" {
		t.Errorf("operations.get = %v, хотим unknown (журнал отказал)", rec)
	}
	// Повтор того же ID при отказанном журнале: очистка идемпотентна,
	// итог по-прежнему не фиксируется.
	_, e2 := s.dispatch("panic.disable_all", map[string]any{"operation_id": "audit-panic-journal"})
	if e2 == nil || e2.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("повтор: err=%v, хотим OUTCOME_UNKNOWN", e2)
	}
	if got := failureData(e2)["journal_error"]; got != "не удалось записать намерение операции" {
		t.Errorf("повтор journal_error = %v", got)
	}
	// Журнал восстановлен: новый ID завершает остаток штатно.
	s.journalAppendFn = nil
	rest, e3 := s.dispatch("panic.disable_all", map[string]any{"operation_id": "audit-panic-rest"})
	if e3 != nil {
		t.Fatalf("повтор новым ID: %v", e3)
	}
	if rest["panic_disabled"] != true || rest["session"] != SessionStopped {
		t.Errorf("остаток: %v", rest)
	}
	if !hasItem(rest["completed"], "worker_supervisor") {
		t.Errorf("остаток completed = %v", rest["completed"])
	}
	// Рестарт: флаг переживает перезапуск, worker не спавнится.
	beforeRestart := spawns.Load()
	s.Stop()
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		spawns.Add(1)
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s2.Stop)
	// Цикл надзора не запущен: worker не спавним, объект надзора halted.
	if spawns.Load() != beforeRestart {
		t.Errorf("worker заспавнен при panic_disabled: %d -> %d", beforeRestart, spawns.Load())
	}
	if s2.supervisor == nil || !s2.supervisor.Halted() || s2.supervisor.State() == supervisor.StateRunning {
		t.Errorf("надзор после рестарта: %v", s2.supervisor)
	}
	snap, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data2, _ := snap["data"].(map[string]any)
	if data2["panic_disabled"] != true {
		t.Fatalf("panic_disabled после рестарта = %v", data2["panic_disabled"])
	}
	// Явный panic.resume: ровно один новый цикл надзора.
	resumes := spawns.Load()
	res, e := s2.dispatch("panic.resume", map[string]any{"operation_id": "audit-panic-resume"})
	if e != nil {
		t.Fatalf("panic.resume: %v", e)
	}
	if res["panic_disabled"] != false || res["resumed"] != true || res["supervisor"] != "running" {
		t.Fatalf("panic.resume = %v", res)
	}
	if spawns.Load() != resumes+1 {
		t.Errorf("циклов надзора после resume: spawn %d -> %d, хотим ровно +1", resumes, spawns.Load())
	}
}

// TestAuditPanicBothStoragesFail — отказ обоих хранилищ (журнал и состояние):
// очистка выполнена, гарантия после перезапуска отсутствует явно,
// фиктивный completed не добавлен.
func TestAuditPanicBothStoragesFail(t *testing.T) {
	dir := t.TempDir()
	s, spawns, ex := auditPanicServer(t, dir)
	// Состояние повреждено: Save заведомо отказывает.
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{битое состояние"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.journalAppendFn = func(map[string]any) error {
		return errors.New("журнал: диск полон")
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "audit-panic-both"})
	if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("panic: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
	}
	data := failureData(e)
	if data["operation_id"] != "audit-panic-both" {
		t.Errorf("operation_id = %v", data["operation_id"])
	}
	if data["journal_error"] != "не удалось записать намерение операции" {
		t.Errorf("journal_error = %v", data["journal_error"])
	}
	if data["state_error"] != "не удалось сохранить итог состояния" {
		t.Errorf("state_error = %v", data["state_error"])
	}
	if data["panic_disabled_persisted"] != false {
		t.Errorf("panic_disabled_persisted = %v, хотим false (хранилище отказало)", data["panic_disabled_persisted"])
	}
	if e.Message != "аварийная остановка не сохранена; после перезапуска гарантия отсутствует" {
		t.Errorf("message = %q, хотим явное отсутствие гарантии", e.Message)
	}
	// Очистка выполнена несмотря на отказ обоих хранилищ.
	if ex.stopCount() == 0 {
		t.Error("исполнитель не останавливался при отказе обоих хранилищ")
	}
	if s.supervisor == nil || !s.supervisor.Halted() {
		t.Error("надзор не остановлен при отказе обоих хранилищ")
	}
	if spawns.Load() == 0 {
		t.Error("надзор не запускался")
	}
}
