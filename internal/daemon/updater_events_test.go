package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// fakeSpawnForUpdate — помощник надзора, готовый сразу (тест возобновления).
func fakeSpawnForUpdate(context.Context) (supervisor.Handle, error) {
	h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(h.ready)
	return h, nil
}

// D07: события транзакций обновления (update.committed/update.aborted/
// update.resume_failed). Проверки на уровне шины: содержимое payload,
// отсутствие событий на pending/already/конфликте/сбое записи.

// subscribeUpdateEvents — подписка на топик update.* с тайм-аутом чтения.
func subscribeUpdateEvents(t *testing.T, s *Server) (<-chan kernelEvent, func()) {
	t.Helper()
	sub, err := s.bus.Subscribe(0, 32)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan kernelEvent, 32)
	go func() {
		for ev := range sub.Events() {
			ch <- kernelEvent{topic: ev.Type, data: ev.Data, seq: ev.Seq}
		}
		close(ch)
	}()
	return ch, func() { s.bus.Unsubscribe(sub) }
}

type kernelEvent struct {
	topic string
	data  any
	seq   int64
}

func updateEventPayload(t *testing.T, ch <-chan kernelEvent, timeout time.Duration) kernelEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("шина закрыта")
		}
		return ev
	case <-time.After(timeout):
		t.Fatal("ожидание события update.* истекло")
	}
	return kernelEvent{}
}

func expectNoUpdateEvent(t *testing.T, ch <-chan kernelEvent, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case ev := <-ch:
			if ev.topic == "update.committed" || ev.topic == "update.aborted" || ev.topic == "update.resume_failed" {
				t.Fatalf("неожиданное событие %s: %v", ev.topic, ev.data)
			}
		case <-deadline:
			return
		}
	}
}

// fullSessionConfig — полная конфигурация сеанса (mode, профиль, каталог,
// узел): старт/возобновление не отказывают по конфигурации.
func fullSessionConfig(st *storage.State) {
	st.Data["mode"] = "all"
	st.Data["profiles"] = []any{map[string]any{"id": "main", "name": "main"}}
	st.Data["active_profile"] = "main"
	st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "n1", "name": "n1", "endpoint": "127.0.0.1:443"}}}
	st.Data["active_node"] = "n1"
	st.Data["applied_node"] = "n1"
}

func setSessionState(st *storage.State, status, observation string, generation int) {
	st.Data["connection"] = map[string]any{"status": status, "observation": observation, "generation": generation}
}

// TestUpdateEventsCommitAbort — commit и abort публикуют события после
// успешного сохранения; pending событий не даёт; повтор already — без дублей.
func TestUpdateEventsCommitAbort(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	// prepare: событий нет.
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-c"}); e != nil {
		t.Fatal(e)
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
	// commit: событие с transaction_id, публичной ревизией и статусом.
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-c"}); e != nil {
		t.Fatal(e)
	}
	ev := updateEventPayload(t, ch, 2*time.Second)
	if ev.topic != "update.committed" {
		t.Fatalf("событие = %s, хотим update.committed", ev.topic)
	}
	data, _ := ev.data.(map[string]any)
	if data["transaction_id"] != "tx-c" || data["status"] != "committed" {
		t.Errorf("payload = %v", data)
	}
	if data["config_rev"] == nil {
		t.Errorf("payload без публичной ревизии: %v", data)
	}
	// Повтор commit: уже завершена — нового события нет.
	if out, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-c"}); e != nil {
		t.Fatal(e)
	} else if out["already"] != true {
		t.Errorf("повтор commit = %v", out)
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
	// prepare → abort: событие отмены.
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-a"}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("core.abort_update", map[string]any{"transaction_id": "tx-a"}); e != nil {
		t.Fatal(e)
	}
	ev = updateEventPayload(t, ch, 2*time.Second)
	if ev.topic != "update.aborted" {
		t.Fatalf("событие = %s, хотим update.aborted", ev.topic)
	}
	data, _ = ev.data.(map[string]any)
	if data["transaction_id"] != "tx-a" || data["status"] != "aborted" {
		t.Errorf("payload = %v", data)
	}
	// Отказ отката за неизвестной транзакцией: прежняя ошибка, без события.
	if _, e := s.dispatch("core.abort_update", map[string]any{"transaction_id": "tx-unknown"}); e == nil {
		t.Fatal("abort неизвестной транзакции должен отклоняться")
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
}

// TestUpdateEventsConflictNoEvent — конфликт транзакций не создаёт событий.
func TestUpdateEventsConflictNoEvent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-1"}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-2"}); e == nil {
		t.Fatal("чужая prepare должна отклоняться")
	}
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-2"}); e == nil {
		t.Fatal("чужой commit должен отклоняться")
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
}

// TestUpdateEventsSaveFailure — сбой записи состояния: ошибка INTERNAL_ERROR,
// событие не публикуется (публикация только после успешного сохранения).
func TestUpdateEventsSaveFailure(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-s"}); e != nil {
		t.Fatal(e)
	}
	fail := errors.New("сбой замены файла состояния")
	s.store.SetFailureSeams(nil, func(string, string) error { return fail })
	out, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-s"})
	if e == nil || e.Kind != protocol.KindInternalError {
		t.Fatalf("commit при сбое записи = %v, %v", out, e)
	}
	// Состояние не изменилось: транзакция остаётся активной.
	s.store.SetFailureSeams(nil, nil)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := st.Data["update_transaction"].(map[string]any)
	if tx["transaction_id"] != "tx-s" || tx["status"] != "pending" {
		t.Errorf("состояние после сбоя записи = %v", st.Data["update_transaction"])
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
	// Повтор после восстановления: событие появляется один раз.
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-s"}); e != nil {
		t.Fatal(e)
	}
	ev := updateEventPayload(t, ch, 2*time.Second)
	if ev.topic != "update.committed" {
		t.Fatalf("событие после восстановления = %s", ev.topic)
	}
	expectNoUpdateEvent(t, ch, 150*time.Millisecond)
}

// TestUpdateEventsResumeFailed — отказ реального возобновления после
// commit (нет надзора worker'а): событие update.resume_failed с безопасным
// reason_code; зафиксированная версия остаётся committed.
func TestUpdateEventsResumeFailed(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Сеанс работал до обновления: намерение фиксируется при prepare.
	if _, err := s.store.Save(func(st *storage.State) {
		fullSessionConfig(st)
		setSessionState(st, SessionRunning, ObsSupervisorWorker, 3)
	}); err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-r"}); e != nil {
		t.Fatal(e)
	}
	// Перезапуск обновления сбросил сеанс startup-сверкой (running → stopped).
	if _, err := s.store.Save(func(st *storage.State) {
		setSessionState(st, SessionStopped, ObsStartupReconcile, 3)
	}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-r"}); e != nil {
		t.Fatal(e)
	}
	// update.committed и затем update.resume_failed (попытка без надзора
	// отказывает реально: WORKER_RESTART_FAILED).
	var committed, failed kernelEvent
	deadline := time.After(3 * time.Second)
	for committed.topic == "" || failed.topic == "" {
		select {
		case ev := <-ch:
			switch ev.topic {
			case "update.committed":
				committed = ev
			case "update.resume_failed":
				failed = ev
			}
		case <-deadline:
			t.Fatalf("события: committed=%q resume_failed=%q", committed.topic, failed.topic)
		}
	}
	data, _ := failed.data.(map[string]any)
	if data["transaction_id"] != "tx-r" || data["status"] != "resume_failed" {
		t.Errorf("payload resume_failed = %v", data)
	}
	if data["reason_code"] != ReasonWorkerRestartFailed {
		t.Errorf("reason_code = %v, хотим %s", data["reason_code"], ReasonWorkerRestartFailed)
	}
	if _, ok := data["operation_id"].(string); !ok {
		t.Errorf("payload без привязки operation_id: %v", data)
	}
	// Зафиксированная версия остаётся committed при сбое возобновления.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	sdata, _ := snap["data"].(map[string]any)
	history, _ := sdata["update_history"].([]any)
	found := false
	for _, raw := range history {
		tx, _ := raw.(map[string]any)
		if tx["transaction_id"] == "tx-r" && tx["status"] == "committed" {
			found = true
		}
	}
	if !found {
		t.Errorf("транзакция не committed в истории: %v", history)
	}
}

// TestUpdateEventsNoResumeWithoutIntent — ранее выключенный сеанс не
// запускается автоматически: без намерения возобновления событий нет.
func TestUpdateEventsNoResumeWithoutIntent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Сеанс был выключен до обновления.
	if _, err := s.store.Save(func(st *storage.State) {
		fullSessionConfig(st)
		setSessionState(st, SessionStopped, ObsClientStop, 2)
	}); err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-n"}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-n"}); e != nil {
		t.Fatal(e)
	}
	ev := updateEventPayload(t, ch, 2*time.Second)
	if ev.topic != "update.committed" {
		t.Fatalf("событие = %s, хотим update.committed", ev.topic)
	}
	expectNoUpdateEvent(t, ch, 300*time.Millisecond)
}

// TestUpdateEventsResumeSuccess — успешное возобновление без события:
// сеанс подтверждён через реальный путь старта (надзор + поколение).
func TestUpdateEventsResumeSuccess(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(fakeSpawnForUpdate)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if _, err := s.store.Save(func(st *storage.State) {
		fullSessionConfig(st)
		setSessionState(st, SessionRunning, ObsSupervisorWorker, 3)
	}); err != nil {
		t.Fatal(err)
	}
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-ok"}); e != nil {
		t.Fatal(e)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		setSessionState(st, SessionStopped, ObsStartupReconcile, 3)
	}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-ok"}); e != nil {
		t.Fatal(e)
	}
	// update.committed; update.resume_failed не появляется (возобновление успешно).
	// Первый такт оркестратора при старте публикует служебные события
	// (automation.action, routing.changed) — ждём первое событие update.*.
	var ev kernelEvent
	for {
		ev = updateEventPayload(t, ch, 2*time.Second)
		if strings.HasPrefix(ev.topic, "update.") {
			break
		}
	}
	if ev.topic != "update.committed" {
		t.Fatalf("событие = %s, хотим update.committed", ev.topic)
	}
	expectNoUpdateEvent(t, ch, 500*time.Millisecond)
	// Сеанс возобновлён: состояние running с новым поколением.
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := normalizeSessionState(connStatus(st)); got != SessionRunning {
		t.Errorf("состояние сеанса после возобновления = %s", got)
	}
	if connGeneration(st) <= 3 {
		t.Errorf("поколение не возросло: %d", connGeneration(st))
	}
}
