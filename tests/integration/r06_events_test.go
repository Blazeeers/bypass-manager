package integration

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// quickChecksRun — исполнитель с известным быстрым ответом.
func quickChecksRun(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
	return map[string]any{"outcome": "ok", "target": task["target"]}, nil
}

func startServerWithChecks(t *testing.T, run func(context.Context, string, map[string]any) (map[string]any, error)) (*daemon.Server, string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetWorkerSpawn(fakeSpawn)
	srv.SetChecksRun(run)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv, dir
}

// collectJobEvents — собрать события задания до job.finished.
func collectJobEvents(t *testing.T, es *client.EventStream, jobID string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	finished := false
	deadline := time.After(5 * time.Second)
	for !finished {
		select {
		case params, ok := <-es.Events():
			if !ok {
				t.Fatalf("канал событий закрыт: %v", counts)
			}
			data, _ := params["data"].(map[string]any)
			if id, _ := data["job_id"].(string); id != jobID {
				continue
			}
			topic, _ := params["topic"].(string)
			counts[topic]++
			if topic == "job.finished" {
				finished = true
			}
		case <-deadline:
			t.Fatalf("событий задания нет: %v", counts)
		}
	}
	return counts
}

// TestJobEventsTwoClients — два независимых клиента: инициатор видит
// переход состояния, подписчик получает события жизненного цикла.
func TestJobEventsTwoClients(t *testing.T) {
	_, dir := startServerWithChecks(t, quickChecksRun)
	cA := dial(t, dir)
	if _, perr := cA.Hello("client-a", "1.0", protocol.ChannelCommands, cA.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	esB, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer esB.Close()

	out, perr := cA.Call("checks.run", map[string]any{
		"operation_id": "op-two-clients", "targets": []any{"http://127.0.0.1:1"},
	})
	if perr != nil {
		t.Fatal(perr)
	}
	jobID, _ := out["job_id"].(string)
	if jobID == "" {
		t.Fatalf("job_id пуст: %v", out)
	}
	counts := collectJobEvents(t, esB, jobID)
	if counts["job.started"] != 1 || counts["job.finished"] != 1 {
		t.Errorf("события = %v", counts)
	}
	// Инициатор наблюдает терминальное состояние через jobs.get.
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, perr := cA.Call("jobs.get", map[string]any{"job_id": jobID})
		if perr != nil {
			t.Fatal(perr)
		}
		if res["state"] == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("задание не завершилось: %v", res)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestJobSurvivesClientClose — закрытие клиента не прерывает принятую
// работу: задание завершается, итог читается другим клиентом.
func TestJobSurvivesClientClose(t *testing.T) {
	release := make(chan struct{})
	_, dir := startServerWithChecks(t, func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
		<-release
		return map[string]any{"outcome": "ok"}, nil
	})
	cA := dial(t, dir)
	if _, perr := cA.Hello("client-a", "1.0", protocol.ChannelCommands, cA.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	out, perr := cA.Call("checks.run", map[string]any{
		"operation_id": "op-survive", "targets": []any{"http://127.0.0.1:1"},
	})
	if perr != nil {
		t.Fatal(perr)
	}
	jobID, _ := out["job_id"].(string)
	cA.Close() // инициатор закрыт до завершения

	close(release)
	cB := dial(t, dir)
	if _, perr := cB.Hello("client-b", "1.0", protocol.ChannelCommands, cB.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, perr := cB.Call("jobs.get", map[string]any{"job_id": jobID})
		if perr != nil {
			t.Fatal(perr)
		}
		if res["state"] == "succeeded" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("работа не завершилась после закрытия клиента: %v", res)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSlowReaderDisconnected — медленный читатель отключается на границе
// очереди, быстрый подписчик продолжает работу.
func TestSlowReaderDisconnected(t *testing.T) {
	srv, dir := startServerWithChecks(t, quickChecksRun)
	slow, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	fast, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fast.Close()

	// Быстрый подписчик читает постоянно (дренаж до флуда) и считает
	// потреблённые события.
	var consumed atomic.Int64
	found := make(chan bool, 1)
	go func() {
		for params := range fast.Events() {
			consumed.Add(1)
			if topic, _ := params["topic"].(string); topic == "after-overflow" {
				found <- true
				return
			}
		}
		found <- false
	}()

	// Флуд больше очереди подписчика (protocol.MaxEventQueue = 256):
	// медленный без чтения переполняется и отключается. Темп задаётся
	// потреблением быстрого подписчика (отставание не более 100 событий),
	// чтобы его очередь не переполнялась на любой ОС.
	payload := strings.Repeat("x", 8192)
	for i := range 2000 {
		srv.Bus().Publish("flood", map[string]any{"i": i, "payload": payload})
		fastDeadline := time.Now().Add(2 * time.Second)
		for consumed.Load() < int64(i-100) && time.Now().Before(fastDeadline) {
			time.Sleep(time.Millisecond)
		}
	}
	// Медленный подписчик отключён: канал закрывается.
	closed := false
	deadline := time.After(5 * time.Second)
	for !closed {
		select {
		case _, ok := <-slow.Events():
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatal("медленный читатель не отключён")
		}
	}
	// Быстрый подписчик продолжает получать события после флуда.
	srv.Bus().Publish("after-overflow", nil)
	select {
	case ok := <-found:
		if !ok {
			t.Fatal("быстрый подписчик отключён на флуде")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("быстрый подписчик не получил событие")
	}
}
