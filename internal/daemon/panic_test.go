package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

func hasItem(items any, want string) bool {
	arr, _ := items.([]string)
	for _, item := range arr {
		if item == want {
			return true
		}
	}
	if generic, ok := items.([]any); ok {
		for _, item := range generic {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

// TestPanicListsAndPreservesForeignState — DS4-04: аварийная остановка во
// время обслуживания (подготовленное обновление) останавливает надзор и
// сеанс, возвращает списки действий, не трогает чужой объект в состоянии и
// повторяема: тот же operation_id — тот же ответ, новый — только остаток.
func TestPanicListsAndPreservesForeignState(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	seedRev := seedValidProfile(t, s)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "p-start", "expected_config_rev": json.Number(fmtRev(seedRev)),
	}); e != nil {
		t.Fatal(e)
	}
	// Чужой объект в состоянии (условно другой приложения/компонента).
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["foreign_object"] = map[string]any{"owner": "other-app", "value": 1}
	}); err != nil {
		t.Fatal(err)
	}
	// Обслуживание: подготовленная транзакция обновления активна.
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "maint-1"}); e != nil {
		t.Fatalf("prepare_update: %v", e)
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-maint"})
	if e != nil {
		t.Fatalf("panic в обслуживании: %v", e)
	}
	if out["supervisor"] != "halted" || out["session"] != "stopped" || out["panic_disabled"] != true {
		t.Fatalf("итог = %v", out)
	}
	if !hasItem(out["completed"], "worker_supervisor") || !hasItem(out["completed"], "session") {
		t.Errorf("completed = %v", out["completed"])
	}
	if hasItem(out["failed"], "worker_supervisor") || hasItem(out["uncertain"], "session") {
		t.Errorf("неожиданные failed/uncertain: %v", out)
	}
	// Независимое наблюдение: state.get.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "stopped" || conn["observation"] != "panic" || data["panic_disabled"] != true {
		t.Errorf("state.get после panic = connection:%v panic_disabled:%v", conn, data["panic_disabled"])
	}
	// Обслуживание и чужой объект не тронуты.
	tx, _ := data["update_transaction"].(map[string]any)
	if tx["transaction_id"] != "maint-1" || tx["status"] != "pending" {
		t.Errorf("update_transaction изменён: %v", data["update_transaction"])
	}
	// Чужой объект проверяем в самом хранилище: публичный снимок его не показывает.
	loaded, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := loaded.Data["foreign_object"].(map[string]any)
	if foreign["owner"] != "other-app" || intFromValue(foreign["value"]) != 1 {
		t.Errorf("чужой объект изменён: %v", loaded.Data["foreign_object"])
	}
	// Повтор того же operation_id — исторический ответ (после журнала числа
	// приходят из JSON, сравниваем через intFromValue).
	again, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-maint"})
	if e != nil || intFromValue(again["config_rev"]) != intFromValue(out["config_rev"]) {
		t.Errorf("повтор того же ID: %v %v", again, e)
	}
	// Новый ID — остаток: надзор уже остановлен, сеанс уже stopped.
	rest, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-rest"})
	if e != nil {
		t.Fatalf("повтор новым ID: %v", e)
	}
	if !hasItem(rest["completed"], "worker_supervisor") || !hasItem(rest["skipped"], "session") {
		t.Errorf("остаток: completed=%v skipped=%v", rest["completed"], rest["skipped"])
	}
}

// TestPanicFromTransitionalState — DS4-04: сохранённое переходное состояние
// (starting) не мешает аварийной остановке; итог — stopped.
func TestPanicFromTransitionalState(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	if _, err := s.store.Save(func(st *storage.State) {
		conn := connMap(st)
		conn["status"] = SessionStarting
		conn["generation"] = 1
		conn["observation"] = ObsPending
	}); err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-starting"})
	if e != nil {
		t.Fatalf("panic из starting: %v", e)
	}
	if !hasItem(out["completed"], "session") || out["session"] != "stopped" {
		t.Fatalf("итог: %v", out)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if connStatus(st) != SessionStopped || connGeneration(st) != 1 {
		t.Errorf("состояние после panic: status=%q generation=%d", connStatus(st), connGeneration(st))
	}
}

// stubbornHandle — worker, который не завершается по Kill (завис): аварийная
// остановка не может подтвердить итог и не выдаёт его за успех.
type stubbornHandle struct {
	ready    chan struct{}
	release  chan struct{}
	killOnce sync.Once
}

func (h *stubbornHandle) Ready() <-chan struct{} { return h.ready }
func (h *stubbornHandle) Wait() error            { <-h.release; return nil }
func (h *stubbornHandle) Kill() error            { return nil }

func newCountingWorkerServer(t *testing.T, dir string, spawns *atomic.Int32) *Server {
	t.Helper()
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
	return s
}

func waitSupervisorRunning(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for (s.supervisor == nil || s.supervisor.State() != supervisor.StateRunning) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.supervisor == nil || s.supervisor.State() != supervisor.StateRunning {
		t.Fatalf("надзор не running: %v", s.supervisor)
	}
}

// TestPanicPersistsAcrossRestartAndResume — panic_disabled сохраняется после
// рестарта демона (worker не спавнится, health/readiness false, start
// отклоняется PANIC_DISABLED), panic.resume идемпотентно возобновляет надзор.
func TestPanicPersistsAcrossRestartAndResume(t *testing.T) {
	dir := t.TempDir()
	var spawns1 atomic.Int32
	s1 := newCountingWorkerServer(t, dir, &spawns1)
	waitSupervisorRunning(t, s1)
	rev := seedValidProfile(t, s1)
	start, e := s1.dispatch("connection.start", map[string]any{
		"operation_id":        "persist-start",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if start["status"] != SessionRunning {
		t.Fatalf("старт = %v", start)
	}
	if _, e := s1.dispatch("panic.disable_all", map[string]any{"operation_id": "persist-panic"}); e != nil {
		t.Fatalf("panic: %v", e)
	}
	s1.Stop()

	var spawns2 atomic.Int32
	s2 := newCountingWorkerServer(t, dir, &spawns2)
	if n := spawns2.Load(); n != 0 {
		t.Fatalf("worker заспавнен при panic_disabled после рестарта: %d", n)
	}
	health, e := s2.dispatch("core.health", nil)
	if e != nil {
		t.Fatal(e)
	}
	rd, _ := health["readiness"].(map[string]any)
	if rd["worker"] != false || rd["diagnostics_worker"] != false || health["status"] == "ok" {
		t.Fatalf("health при panic_disabled = %v", health)
	}
	snap, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["panic_disabled"] != true {
		t.Fatalf("state.get panic_disabled = %v", data["panic_disabled"])
	}
	if _, e := s2.dispatch("connection.start", map[string]any{
		"operation_id":        "persist-blocked",
		"expected_config_rev": json.Number(fmtRev(intFromValue(snap["revision"]))),
	}); e == nil || e.Kind != protocol.KindBusy || failureData(e)["reason_code"] != ReasonPanicDisabled {
		t.Fatalf("start при panic_disabled = %v, хотим BUSY/PANIC_DISABLED", e)
	}
	if spawns2.Load() != 0 {
		t.Fatalf("отклонённый start заспавнил worker: %d", spawns2.Load())
	}
	if rec, perr := s2.dispatch("operations.get", map[string]any{"operation_id": "persist-blocked"}); perr != nil || rec["status"] != "unknown" {
		t.Fatalf("отклонённый start оставил запись в журнале: %v %v", rec, perr)
	}
	res, e := s2.dispatch("panic.resume", map[string]any{"operation_id": "persist-resume"})
	if e != nil {
		t.Fatalf("panic.resume: %v", e)
	}
	if res["panic_disabled"] != false || res["resumed"] != true || res["supervisor"] != "running" {
		t.Fatalf("panic.resume = %v", res)
	}
	afterResume := spawns2.Load()
	if afterResume == 0 {
		t.Fatal("panic.resume не запустил надзор worker")
	}
	snap2, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data2, _ := snap2["data"].(map[string]any)
	if data2["panic_disabled"] == true {
		t.Fatalf("panic_disabled не снят: %v", data2["panic_disabled"])
	}
	repeat, e := s2.dispatch("panic.resume", map[string]any{"operation_id": "persist-resume"})
	if e != nil {
		t.Fatalf("повтор panic.resume: %v", e)
	}
	if repeat["panic_disabled"] != false || repeat["resumed"] != true || repeat["supervisor"] != "running" ||
		intFromValue(repeat["config_rev"]) != intFromValue(res["config_rev"]) {
		t.Fatalf("повтор panic.resume = %v, исходный = %v", repeat, res)
	}
	if spawns2.Load() != afterResume {
		t.Fatalf("повтор panic.resume перезапустил worker: %d -> %d", afterResume, spawns2.Load())
	}
	already, e := s2.dispatch("panic.resume", map[string]any{"operation_id": "persist-resume-2"})
	if e != nil {
		t.Fatalf("новый panic.resume при активном надзоре: %v", e)
	}
	if already["already"] != true || already["resumed"] != false || already["panic_disabled"] != false {
		t.Fatalf("already panic.resume = %v", already)
	}
	if spawns2.Load() != afterResume {
		t.Fatalf("already panic.resume перезапустил worker: %d -> %d", afterResume, spawns2.Load())
	}
	start2, e := s2.dispatch("connection.start", map[string]any{
		"operation_id":        "persist-start-after",
		"expected_config_rev": json.Number(fmtRev(intFromValue(res["config_rev"]))),
	})
	if e != nil || start2["status"] != SessionRunning {
		t.Fatalf("старт после resume = %v %v", start2, e)
	}
}

// TestPanicResumeWhenNotDisabled — свежий сервер: panic.resume идемпотентен,
// надзор не перезапускается, panic_disabled не выставляется.
func TestPanicResumeWhenNotDisabled(t *testing.T) {
	var spawns atomic.Int32
	s := newCountingWorkerServer(t, t.TempDir(), &spawns)
	waitSupervisorRunning(t, s)
	out, e := s.dispatch("panic.resume", map[string]any{"operation_id": "resume-idle"})
	if e != nil {
		t.Fatalf("panic.resume: %v", e)
	}
	if out["panic_disabled"] != false || out["resumed"] != false || out["already"] != true || out["supervisor"] != "running" {
		t.Fatalf("panic.resume = %v", out)
	}
	if n := spawns.Load(); n != 1 {
		t.Fatalf("надзор перезапущен: spawn=%d, хотим 1", n)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["panic_disabled"] == true {
		t.Fatalf("panic_disabled выставлен: %v", data["panic_disabled"])
	}
}

// TestPanicResumeAfterPanicSameProcess — resume в том же процессе после
// panic.disable_all снимает halted и запускает новый цикл надзора.
func TestPanicResumeAfterPanicSameProcess(t *testing.T) {
	var spawns atomic.Int32
	s := newCountingWorkerServer(t, t.TempDir(), &spawns)
	waitSupervisorRunning(t, s)
	rev := seedValidProfile(t, s)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "same-start",
		"expected_config_rev": json.Number(fmtRev(rev)),
	}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "same-panic"}); e != nil {
		t.Fatalf("panic: %v", e)
	}
	beforeResume := spawns.Load()
	out, e := s.dispatch("panic.resume", map[string]any{"operation_id": "same-resume"})
	if e != nil {
		t.Fatalf("panic.resume: %v", e)
	}
	if out["panic_disabled"] != false || out["resumed"] != true || out["supervisor"] != "running" {
		t.Fatalf("panic.resume = %v", out)
	}
	if n := spawns.Load(); n != beforeResume+1 {
		t.Fatalf("spawn=%d, хотим %d (запуск нового цикла надзора после resume)", n, beforeResume+1)
	}
	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "same-start-after",
		"expected_config_rev": json.Number(fmtRev(intFromValue(out["config_rev"]))),
	})
	if e != nil || start["status"] != SessionRunning {
		t.Fatalf("старт после resume = %v %v", start, e)
	}
}

// TestPanicDisableAllAfterRestartPanicDisabled — после рестарта с сохранённым
// panic_disabled повторный panic.disable_all видит уже halted/stopped надзор
// без активного цикла и завершается сразу, без ожидания nil-канала.
func TestPanicDisableAllAfterRestartPanicDisabled(t *testing.T) {
	dir := t.TempDir()
	var spawns1 atomic.Int32
	s1 := newCountingWorkerServer(t, dir, &spawns1)
	waitSupervisorRunning(t, s1)
	if _, e := s1.dispatch("panic.disable_all", map[string]any{"operation_id": "restart-panic-1"}); e != nil {
		t.Fatalf("первый panic: %v", e)
	}
	s1.Stop()

	var spawns2 atomic.Int32
	s2 := newCountingWorkerServer(t, dir, &spawns2)
	if n := spawns2.Load(); n != 0 {
		t.Fatalf("worker заспавнен при panic_disabled после рестарта: %d", n)
	}
	started := time.Now()
	out, e := s2.dispatch("panic.disable_all", map[string]any{"operation_id": "restart-panic-2"})
	elapsed := time.Since(started)
	if e != nil {
		t.Fatalf("повторный panic после рестарта: %v", e)
	}
	if elapsed > 2*time.Second {
		t.Errorf("panic после рестарта ждал %v (nil-канал?)", elapsed)
	}
	if out["supervisor"] != "halted" || out["session"] != SessionStopped || out["panic_disabled"] != true {
		t.Fatalf("итог = %v", out)
	}
	if !hasItem(out["completed"], "worker_supervisor") {
		t.Errorf("completed = %v, хотим worker_supervisor", out["completed"])
	}
	if !hasItem(out["skipped"], "session") {
		t.Errorf("skipped = %v, хотим session", out["skipped"])
	}
	if n := spawns2.Load(); n != 0 {
		t.Fatalf("повторный panic заспавнил worker: %d", n)
	}
	snap, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["panic_disabled"] != true {
		t.Errorf("panic_disabled = %v, хотим true", data["panic_disabled"])
	}
}

// TestPanicResumeFromJournalReplay — повтор panic.resume после открытия
// сохранённого журнала новым Server возвращает сохранённый результат без
// побочных эффектов.
func TestPanicResumeFromJournalReplay(t *testing.T) {
	dir := t.TempDir()
	var spawns1 atomic.Int32
	s1 := newCountingWorkerServer(t, dir, &spawns1)
	waitSupervisorRunning(t, s1)
	first, e := s1.dispatch("panic.resume", map[string]any{"operation_id": "replay-resume"})
	if e != nil {
		t.Fatal(e)
	}
	s1.Stop()

	var spawns2 atomic.Int32
	s2 := newCountingWorkerServer(t, dir, &spawns2)
	waitSupervisorRunning(t, s2)
	if n := spawns2.Load(); n != 1 {
		t.Fatalf("штатный Start нового Server: spawn=%d, хотим 1", n)
	}
	replay, e := s2.dispatch("panic.resume", map[string]any{"operation_id": "replay-resume"})
	if e != nil {
		t.Fatalf("replay panic.resume: %v", e)
	}
	if replay["already"] != first["already"] || replay["resumed"] != first["resumed"] ||
		intFromValue(replay["config_rev"]) != intFromValue(first["config_rev"]) {
		t.Fatalf("replay = %v, исходный = %v", replay, first)
	}
	if n := spawns2.Load(); n != 1 {
		t.Fatalf("replay panic.resume перезапустил надзор: spawn=%d", n)
	}
}

// TestPanicUncertainThenRepeatNewID — DS4-04: частичный отказ (worker не
// исчез за бюджет): OUTCOME_UNKNOWN со списком uncertain, состояние не
// подменяется; после исчезновения процесса повтор с новым ID завершает работу.
func TestPanicUncertainThenRepeatNewID(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &stubbornHandle{ready: make(chan struct{}), release: make(chan struct{})}
	close(h.ready)
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) { return h, nil })
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	deadline := time.Now().Add(2 * time.Second)
	for s.supervisor.State() != supervisor.StateRunning && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	s.panicTimeout = 50 * time.Millisecond
	_, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-stuck"})
	if e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("ожидался OUTCOME_UNKNOWN: %v", e)
	}
	data, _ := e.Data.(map[string]any)
	if !hasItem(data["uncertain"], "worker_supervisor") {
		t.Errorf("uncertain = %v", e.Data)
	}
	if data["operation_id"] != "panic-stuck" {
		t.Errorf("data.operation_id = %v, хотим panic-stuck", data["operation_id"])
	}
	if data["panic_disabled_persisted"] != true {
		t.Errorf("panic_disabled_persisted = %v, хотим true (защитный флаг при доступном хранилище)", data["panic_disabled_persisted"])
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	// A2: защитный флаг пишется независимо от итога очистки; состояние
	// сеанса при неподтверждённом итоге не подменяется (без фиктивного stopped).
	if st.Data["panic_disabled"] != true {
		t.Errorf("защитный флаг не сохранён: %v", st.Data)
	}
	if connStatus(st) == SessionStopped {
		t.Errorf("неподтверждённый итог записан как успех: %v", st.Data)
	}
	// Процесс исчез — повтор с новым operation_id обрабатывает остаток.
	close(h.release)
	deadline = time.Now().Add(5 * time.Second)
	for s.supervisor.State() != supervisor.StateStopped && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s.supervisor.State() != supervisor.StateStopped {
		t.Fatalf("надзор не остановился: %s", s.supervisor.State())
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-after-stuck"})
	if e != nil {
		t.Fatalf("повтор новым ID: %v", e)
	}
	if !hasItem(out["completed"], "worker_supervisor") || out["panic_disabled"] != true {
		t.Errorf("итог повтора: %v", out)
	}
	st, err = s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Data["panic_disabled"] != true || connStatus(st) != SessionStopped {
		t.Errorf("состояние после повтора: %v", st.Data)
	}
}
