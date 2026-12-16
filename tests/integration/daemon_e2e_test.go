package integration

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// fakeHandle — помощник надзора: готов сразу, завершается по Kill.
type fakeHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *fakeHandle) Ready() <-chan struct{} { return h.ready }
func (h *fakeHandle) Wait() error            { return <-h.done }
func (h *fakeHandle) Kill() error {
	h.killOnce.Do(func() { h.done <- nil })
	return nil
}

func fakeSpawn(context.Context) (supervisor.Handle, error) {
	h := &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(h.ready)
	return h, nil
}

func startServer(t *testing.T) (*daemon.Server, string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetWorkerSpawn(fakeSpawn)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv, dir
}

func dial(t *testing.T, dir string) *client.Client {
	t.Helper()
	c, err := client.Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// TestDaemonEndToEnd — полная композиция: демон+транспорт+протокол+клиент.
// Жизненный цикл: запуск → hello (токен) → health → state → jobs →
// operations → events → остановка.
func TestDaemonEndToEnd(t *testing.T) {
	srv, dir := startServer(t)
	c := dial(t, dir)
	token := c.Token(dir)

	hello, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, token)
	if perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	if hello["api_version"] == nil || hello["instance_id"] != srv.InstanceID() {
		t.Errorf("hello: %v", hello)
	}
	caps, _ := hello["capabilities"].([]any)
	if len(caps) == 0 {
		t.Errorf("capabilities пусты: %v", hello["capabilities"])
	}

	health, perr := c.Call("core.health", nil)
	if perr != nil {
		t.Fatalf("health: %v", perr)
	}
	if health["status"] != "ok" {
		t.Errorf("health status = %v", health["status"])
	}
	readiness, _ := health["readiness"].(map[string]any)
	if readiness["storage"] != true {
		t.Errorf("readiness.storage = %v", readiness["storage"])
	}
	// worker под надзором: готовность фактическая (инъекция — fakeSpawn).
	if readiness["worker"] != true {
		t.Errorf("readiness.worker = %v", readiness["worker"])
	}
	// DS4-01: виды готовности разделены. Пустой профиль на старте: API и
	// диагностика готовы, конфигурации нет, сеанс не работает.
	if readiness["api"] != true || readiness["diagnostics_worker"] != true || readiness["config"] != false || readiness["session"] != false {
		t.Errorf("readiness (пустой профиль) = %v", readiness)
	}
	if sess, _ := health["session"].(map[string]any); sess["state"] != "stopped" {
		t.Errorf("session (пустой профиль) = %v", health["session"])
	}

	if _, perr := c.Call("state.get", nil); perr != nil {
		t.Errorf("state.get: %v", perr)
	}
	jobsList, perr := c.Call("jobs.list", nil)
	if perr != nil {
		t.Errorf("jobs.list: %v", perr)
	} else if fmt.Sprint(jobsList["count"]) != "0" {
		t.Errorf("jobs.list count = %v", jobsList["count"])
	}
	if _, e := c.Call("operations.get", nil); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("missing operation_id: %v", e)
	}
	if op, e := c.Call("operations.get", map[string]any{"operation_id": "missing"}); e != nil || op["status"] != "unknown" {
		t.Fatalf("unknown operation: %v %v", op, e)
	}
	if _, e := c.Call("events.subscribe", map[string]any{"instance_id": srv.InstanceID(), "after_seq": 0}); e == nil || e.Kind != protocol.KindInvalidRequest {
		t.Fatalf("subscription on commands: %v", e)
	}
	// Неизвестный метод — METHOD_NOT_FOUND.
	_, perr = c.Call("nope.nope", nil)
	if perr == nil || perr.Kind != protocol.KindMethodNotFound {
		t.Errorf("неизвестный метод: %v", perr)
	}
	// Фаза H: updater.install подключён к kit-адаптеру — без параметров
	// INVALID_PARAMS (метод доступен, не FEATURE_UNAVAILABLE).
	_, perr = c.Call("updater.install", nil)
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("updater.install: %v", perr)
	}
	// Управление сеансом подключено (Q4-H04): без параметров — INVALID_PARAMS.
	_, perr = c.Call("connection.start", nil)
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("connection.start: %v", perr)
	}
	// Битые параметры — INVALID_PARAMS (обязательное поле hello).
	_, perr = c.Call("core.hello", map[string]any{"client": "x"})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("битый hello: %v", perr)
	}
}

// TestDaemonProfileLock — второй демон на том же профиле не стартует.
func TestDaemonProfileLock(t *testing.T) {
	_, dir := startServer(t)
	second, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Start(); err == nil {
		second.Stop()
		t.Error("второй демон на занятом профиле должен отказывать")
	}
}

// TestDaemonTokenAuth — неверный токен локального сеанса отклоняется.
func TestDaemonTokenAuth(t *testing.T) {
	_, dir := startServer(t)
	c := dial(t, dir)
	token := c.Token(dir)
	if token == "" {
		t.Skip("транспорт без токена (unix)")
	}
	_, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, "чужой-токен")
	if perr == nil || perr.Kind != protocol.KindPermissionDenied {
		t.Errorf("чужой токен: %v", perr)
	}
}

// TestDaemonStorageComposition — запись в хранилище отражается в state.get.
func TestDaemonStorageComposition(t *testing.T) {
	srv, dir := startServer(t)
	st, err := srv.Store().Save(func(st *storage.State) {
		st.Data["mode"] = "integration_value"
	})
	if err != nil {
		t.Fatal(err)
	}
	c := dial(t, dir)
	if _, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	got, perr := c.Call("state.get", nil)
	if perr != nil {
		t.Fatalf("state.get: %v", perr)
	}
	data, _ := got["data"].(map[string]any)
	if data["mode"] != "integration_value" {
		t.Errorf("state.get data = %v", got["data"])
	}
	if got["revision"] == nil {
		t.Errorf("revision пуст: %v", got)
	}
	_ = st
}

// TestDaemonRestartPersistence — перезапуск демона: состояние переживает
// остановку (JSON-стор), instance_id новый, профиль тот же.
func TestDaemonRestartPersistence(t *testing.T) {
	dir := t.TempDir()
	srv1, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv1.SetWorkerSpawn(fakeSpawn)
	if err := srv1.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := srv1.Store().Save(func(st *storage.State) {
		st.Data["active_profile"] = "after-first-run"
	}); err != nil {
		t.Fatal(err)
	}
	id1 := srv1.InstanceID()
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
	if srv2.InstanceID() == id1 {
		t.Error("instance_id должен быть новым после перезапуска")
	}
	c := dial(t, dir)
	if _, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	got, perr := c.Call("state.get", nil)
	if perr != nil {
		t.Fatalf("state.get после перезапуска: %v", perr)
	}
	data, _ := got["data"].(map[string]any)
	if data["active_profile"] != "after-first-run" {
		t.Errorf("состояние не пережило перезапуск: %v", got["data"])
	}
}

// TestSDKDaemonDown — клиент при недоступном демоне: связная ошибка,
// без висящих запросов (SDK повторяет идемпотентные и сдаётся).
func TestSDKDaemonDown(t *testing.T) {
	dir := t.TempDir() //endpoint.json не создан — демон не запущен
	sdk := client.NewSDK(dir)
	defer sdk.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, perr := sdk.Call(ctx, "core.health", nil)
	if perr == nil {
		t.Error("клиент при мёртвом демоне должен возвращать ошибку")
	}
}

func TestSDKLiveDaemon(t *testing.T) {
	_, dir := startServer(t)
	sdk := client.NewSDK(dir)
	defer sdk.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for range 2 {
		res, e := sdk.Call(ctx, "state.get", nil)
		if e != nil || res["revision"] == nil {
			t.Fatalf("state.get: %v %v", res, e)
		}
	}
}

func TestUpdaterHandshake(t *testing.T) {
	_, dir := startServer(t)
	c := dial(t, dir)
	_, e := c.Call("updater.hello", map[string]any{"client": "test", "client_version": "1", "api_versions": []int{1}, "channel": "commands", "required": []string{}, "token": c.Token(dir)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := c.Call("updater.policy.get", map[string]any{}); e != nil {
		t.Fatal(e)
	}
}
