package daemon

import (
	"context"
	"encoding/json"
	"sync"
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
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Data["panic_disabled"] == true || connStatus(st) == SessionStopped {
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
