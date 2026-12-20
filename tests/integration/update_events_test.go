//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// D07: события транзакций обновления через реальный локальный протокол —
// два подписчика, содержимое, порядок, отсутствие дублей, переподключение.

func helloClient(t *testing.T, dir string) *client.Client {
	t.Helper()
	c := dial(t, dir)
	if _, perr := c.Hello("update-events-test", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	return c
}

// readUpdateEvent читает из потока событие с указанным топиком (прочие
// события пропускаются); тайм-аут — ошибка.
func readUpdateEvent(t *testing.T, es *client.EventStream, topic string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case params, ok := <-es.Events():
			if !ok {
				t.Fatalf("поток событий закрыт до топика %s", topic)
			}
			if got, _ := params["topic"].(string); got == topic {
				data, _ := params["data"].(map[string]any)
				return data
			}
		case <-deadline:
			t.Fatalf("ожидание топика %s истекло", topic)
		}
	}
}

func expectNoTopic(t *testing.T, es *client.EventStream, topic string, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case params, ok := <-es.Events():
			if !ok {
				return
			}
			if got, _ := params["topic"].(string); got == topic {
				t.Fatalf("неожиданный топик %s: %v", topic, params)
			}
		case <-deadline:
			return
		}
	}
}

func seedRunningSession(t *testing.T, s *daemon.Server) {
	t.Helper()
	if _, err := s.Store().Save(func(st *storage.State) {
		st.Data["mode"] = "all"
		st.Data["profiles"] = []any{map[string]any{"id": "main", "name": "main"}}
		st.Data["active_profile"] = "main"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "n1", "name": "n1", "endpoint": "127.0.0.1:443"}}}
		st.Data["active_node"] = "n1"
		st.Data["applied_node"] = "n1"
		st.Data["connection"] = map[string]any{"status": "running", "observation": "supervisor_worker", "generation": 3}
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateEventsTwoSubscribersIPC — два подписчика через реальный
// протокол получают update.committed и update.aborted: содержимое, порядок,
// отсутствие дублей; старые ответы команд не изменились.
func TestUpdateEventsTwoSubscribersIPC(t *testing.T) {
	_, dir := startServer(t)
	c := helloClient(t, dir)
	es1, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es1.Close()
	es2, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	// prepare: событий нет.
	if _, perr := c.Call("core.prepare_update", map[string]any{"transaction_id": "tx-ipc-1"}); perr != nil {
		t.Fatal(perr)
	}
	expectNoTopic(t, es1, "update.committed", 150*time.Millisecond)
	// commit: оба подписчика получают событие с одинаковым seq.
	res, perr := c.Call("core.commit_update", map[string]any{"transaction_id": "tx-ipc-1"})
	if perr != nil {
		t.Fatal(perr)
	}
	if res["status"] != "committed" {
		t.Errorf("ответ commit = %v (старый формат должен сохраниться)", res)
	}
	d1 := readUpdateEvent(t, es1, "update.committed", 3*time.Second)
	d2 := readUpdateEvent(t, es2, "update.committed", 3*time.Second)
	if d1["transaction_id"] != "tx-ipc-1" || d1["status"] != "committed" || d1["config_rev"] == nil {
		t.Errorf("payload подписчика 1 = %v", d1)
	}
	if fmt.Sprint(d1["config_rev"]) != fmt.Sprint(d2["config_rev"]) {
		t.Errorf("ревизии подписчиков разошлись: %v vs %v", d1["config_rev"], d2["config_rev"])
	}
	// Дублей нет: после committed новых update-событий не приходит.
	expectNoTopic(t, es1, "update.committed", 200*time.Millisecond)
	expectNoTopic(t, es2, "update.aborted", 200*time.Millisecond)
	// prepare → abort: событие отмены у обоих подписчиков.
	if _, perr := c.Call("core.prepare_update", map[string]any{"transaction_id": "tx-ipc-2"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := c.Call("core.abort_update", map[string]any{"transaction_id": "tx-ipc-2"}); perr != nil {
		t.Fatal(perr)
	}
	a1 := readUpdateEvent(t, es1, "update.aborted", 3*time.Second)
	a2 := readUpdateEvent(t, es2, "update.aborted", 3*time.Second)
	if a1["transaction_id"] != "tx-ipc-2" || a1["status"] != "aborted" {
		t.Errorf("payload abort = %v", a1)
	}
	if a2["transaction_id"] != "tx-ipc-2" {
		t.Errorf("payload abort подписчика 2 = %v", a2)
	}
	// Повтор commit: already — без нового события.
	if out, perr := c.Call("core.commit_update", map[string]any{"transaction_id": "tx-ipc-1"}); perr != nil {
		t.Fatal(perr)
	} else if out["already"] != true {
		t.Errorf("повтор commit = %v", out)
	}
	expectNoTopic(t, es1, "update.committed", 200*time.Millisecond)
}

// spawnFirstReadyThenFail — первый помощник готов (демон стартует),
// последующие отказывают: реальная неудача возобновления worker'а.
func spawnFirstReadyThenFail(spawns *atomic.Int64) func(context.Context) (supervisor.Handle, error) {
	return func(context.Context) (supervisor.Handle, error) {
		n := int(spawns.Add(1))
		if n == 1 {
			h := &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
			close(h.ready)
			return h, nil
		}
		return nil, errors.New("spawn: отказ")
	}
}

// TestUpdateResumeFailedAfterCommitIPC — реальная неудача возобновления
// после commit (перезапуск демона, отказ spawn): событие
// update.resume_failed с безопасным reason_code; версия остаётся committed.
func TestUpdateResumeFailedAfterCommitIPC(t *testing.T) {
	dir := t.TempDir()
	srv1, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv1.SetWorkerSpawn(fakeSpawn)
	if err := srv1.Start(); err != nil {
		t.Fatal(err)
	}
	seedRunningSession(t, srv1)
	c1 := helloClient(t, dir)
	if _, perr := c1.Call("core.prepare_update", map[string]any{"transaction_id": "tx-resume-fail"}); perr != nil {
		t.Fatal(perr)
	}
	c1.Close()
	srv1.Stop()
	// Новый демон: сверка сбрасывает running → stopped; возобновление
	// после commit отказывает реально (spawn отказывает).
	var spawns atomic.Int64
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv2.SetWorkerSpawn(spawnFirstReadyThenFail(&spawns))
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv2.Stop()
	es, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	c2 := helloClient(t, dir)
	if _, perr := c2.Call("core.commit_update", map[string]any{"transaction_id": "tx-resume-fail"}); perr != nil {
		t.Fatal(perr)
	}
	committed := readUpdateEvent(t, es, "update.committed", 3*time.Second)
	if committed["transaction_id"] != "tx-resume-fail" {
		t.Errorf("payload committed = %v", committed)
	}
	failed := readUpdateEvent(t, es, "update.resume_failed", 10*time.Second)
	if failed["transaction_id"] != "tx-resume-fail" || failed["status"] != "resume_failed" {
		t.Errorf("payload resume_failed = %v", failed)
	}
	if failed["reason_code"] != "WORKER_RESTART_FAILED" {
		t.Errorf("reason_code = %v, хотим WORKER_RESTART_FAILED", failed["reason_code"])
	}
	if _, ok := failed["operation_id"].(string); !ok {
		t.Errorf("payload без operation_id: %v", failed)
	}
	// Зафиксированная версия остаётся committed при сбое возобновления.
	snap, perr := c2.Call("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	data, _ := snap["data"].(map[string]any)
	history, _ := data["update_history"].([]any)
	found := false
	for _, raw := range history {
		tx, _ := raw.(map[string]any)
		if tx["transaction_id"] == "tx-resume-fail" && tx["status"] == "committed" {
			found = true
		}
	}
	if !found {
		t.Errorf("транзакция не committed в истории: %v", history)
	}
	// Сеанс после отказа — degraded (реальный итог попытки), не ложный running.
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "degraded" {
		t.Errorf("состояние сеанса = %v, хотим degraded", conn["status"])
	}
}

// TestUpdateResumeSuccessAfterCommitIPC — успешное возобновление после
// commit без события отказа: сеанс подтверждён через реальный путь старта.
func TestUpdateResumeSuccessAfterCommitIPC(t *testing.T) {
	dir := t.TempDir()
	srv1, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv1.SetWorkerSpawn(fakeSpawn)
	if err := srv1.Start(); err != nil {
		t.Fatal(err)
	}
	seedRunningSession(t, srv1)
	c1 := helloClient(t, dir)
	if _, perr := c1.Call("core.prepare_update", map[string]any{"transaction_id": "tx-resume-ok"}); perr != nil {
		t.Fatal(perr)
	}
	c1.Close()
	srv1.Stop()
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv2.SetWorkerSpawn(fakeSpawn)
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv2.Stop()
	es, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	c2 := helloClient(t, dir)
	if _, perr := c2.Call("core.commit_update", map[string]any{"transaction_id": "tx-resume-ok"}); perr != nil {
		t.Fatal(perr)
	}
	committed := readUpdateEvent(t, es, "update.committed", 3*time.Second)
	if committed["transaction_id"] != "tx-resume-ok" {
		t.Errorf("payload committed = %v", committed)
	}
	// Возобновление успешно: событий отказа нет, сеанс running.
	expectNoTopic(t, es, "update.resume_failed", 1500*time.Millisecond)
	snap, perr := c2.Call("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "running" {
		t.Errorf("состояние сеанса = %v, хотим running", conn["status"])
	}
}

// TestUpdateNoResumeWithoutIntentIPC — ранее выключенный сеанс не
// запускается автоматически после commit.
func TestUpdateNoResumeWithoutIntentIPC(t *testing.T) {
	srv, dir := startServer(t)
	c := helloClient(t, dir)
	es, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	if _, err := srv.Store().Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": "stopped", "observation": "client_stop", "generation": 2}
	}); err != nil {
		t.Fatal(err)
	}
	if _, perr := c.Call("core.prepare_update", map[string]any{"transaction_id": "tx-no-intent"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := c.Call("core.commit_update", map[string]any{"transaction_id": "tx-no-intent"}); perr != nil {
		t.Fatal(perr)
	}
	committed := readUpdateEvent(t, es, "update.committed", 3*time.Second)
	if committed["transaction_id"] != "tx-no-intent" {
		t.Errorf("payload committed = %v", committed)
	}
	expectNoTopic(t, es, "update.resume_failed", 500*time.Millisecond)
}

// TestUpdateEventsReconnectIPC — переподключение подписчика: догон по
// after_seq без дублей; чужой instance_id после перезапуска — RESYNC_REQUIRED.
func TestUpdateEventsReconnectIPC(t *testing.T) {
	srv, dir := startServer(t)
	c := helloClient(t, dir)
	es1, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, perr := c.Call("core.prepare_update", map[string]any{"transaction_id": "tx-recon"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := c.Call("core.commit_update", map[string]any{"transaction_id": "tx-recon"}); perr != nil {
		t.Fatal(perr)
	}
	if first := readUpdateEvent(t, es1, "update.committed", 3*time.Second); first["transaction_id"] != "tx-recon" {
		t.Errorf("payload committed = %v", first)
	}
	es1.Close()
	// Демон перезапускается: instance_id новый.
	instanceID := srv.InstanceID()
	srv.Stop()
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv2.SetWorkerSpawn(fakeSpawn)
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv2.Stop()
	// Подписка со старым instance_id — RESYNC_REQUIRED.
	_, rerr := client.ResumeEvents(dir, instanceID, 0)
	if rerr == nil {
		t.Fatal("ожидался отказ RESYNC_REQUIRED для чужого instance_id")
	}
	var perr *protocol.Error
	if !errors.As(rerr, &perr) || perr.Kind != protocol.KindResyncRequired {
		t.Errorf("отказ переподписки = %v", rerr)
	}
	// Демон на новом экземпляре: prepare → commit, подписчик с after_seq=0
	// получает событие нового запуска.
	c2 := helloClient(t, dir)
	if _, perr := c2.Call("core.prepare_update", map[string]any{"transaction_id": "tx-recon-2"}); perr != nil {
		t.Fatal(perr)
	}
	es2, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	if _, perr := c2.Call("core.commit_update", map[string]any{"transaction_id": "tx-recon-2"}); perr != nil {
		t.Fatal(perr)
	}
	again := readUpdateEvent(t, es2, "update.committed", 3*time.Second)
	if again["transaction_id"] != "tx-recon-2" {
		t.Errorf("событие после переподписки = %v", again)
	}
}
