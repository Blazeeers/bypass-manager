//go:build integration

// Package integration — интеграционные тесты Go-ядра: демон + клиент
// через реальный транспорт (unix-сокет на Linux, TCP-loopback на Windows).
// Запуск: go test -tags integration ./tests/integration/
package integration

import (
	"fmt"
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/client"
	"github.com/Blazeeers/bypass-manager/go/internal/daemon"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
	"github.com/Blazeeers/bypass-manager/go/internal/storage"
	"github.com/Blazeeers/bypass-manager/go/internal/transport"
)

func startServer(t *testing.T) (*daemon.Server, string) {
	t.Helper()
	dir := t.TempDir()
	server, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if err := server.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(server.Stop)
	return server, dir
}

func TestDaemonClientHello(t *testing.T) {
	server, dir := startServer(t)
	c, err := client.Dial(dir)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	res, perr := c.Hello("integration-test", "0.1", protocol.ChannelCommands, c.Token(dir))
	if perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	// ParseMessage использует UseNumber: числа приходят как json.Number.
	if fmt.Sprint(res["api_version"]) != fmt.Sprint(protocol.APIVersion) {
		t.Errorf("api_version = %v", res["api_version"])
	}
	if res["mode"] != "ready" || res["profile_id"] != "default" {
		t.Errorf("hello = %v", res)
	}
	if res["instance_id"] != server.InstanceID() {
		t.Errorf("instance_id рассогласован: %v vs %v", res["instance_id"], server.InstanceID())
	}
}

func TestDaemonClientStateGet(t *testing.T) {
	server, dir := startServer(t)
	if _, err := server.Store().Save(func(st *storage.State) {
		st.Data["profile"] = "main"
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	c, err := client.Dial(dir)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	res, perr := c.Call("state.get", nil)
	if perr != nil {
		t.Fatalf("state.get: %v", perr)
	}
	if fmt.Sprint(res["revision"]) != "1" {
		t.Errorf("revision = %v", res["revision"])
	}
	data, _ := res["data"].(map[string]any)
	if data["profile"] != "main" {
		t.Errorf("data = %v", res["data"])
	}
}

func TestDaemonClientErrors(t *testing.T) {
	_, dir := startServer(t)
	c, err := client.Dial(dir)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	// Неизвестный метод.
	_, perr := c.Call("core.nope", nil)
	if perr == nil || perr.Kind != protocol.KindMethodNotFound {
		t.Errorf("неизвестный метод = %v", perr)
	}
	// Неверные параметры hello.
	_, perr = c.Call("core.hello", map[string]any{"client": "x"})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("неверные параметры = %v", perr)
	}
	// Health доступен.
	res, perr := c.Call("core.health", nil)
	if perr != nil || res["status"] != "ok" {
		t.Errorf("health = %v, %v", res, perr)
	}
}

func TestDaemonProfileLock(t *testing.T) {
	dir := t.TempDir()
	first, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatalf("server1: %v", err)
	}
	if err := first.Start(); err != nil {
		t.Fatalf("start1: %v", err)
	}
	defer first.Stop()
	second, _ := daemon.NewServer(dir)
	if err := second.Start(); err != transport.ErrProfileBusy {
		t.Errorf("второй демон = %v, хотим ErrProfileBusy", err)
	}
}

func TestDaemonDialWithoutDaemon(t *testing.T) {
	if _, err := client.Dial(t.TempDir()); err == nil {
		t.Error("без демона dial должен давать ошибку (CORE_OFFLINE-семантика)")
	}
}
