package integration

import (
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/client"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// TestDaemonEventChannel — композиция каналов: догонка на канале команд
// (одноразовая) и стрим на канале событий (рукопожатие channel=events +
// нотификации method=event).
func TestDaemonEventChannel(t *testing.T) {
	srv, dir := startServer(t)
	c := dial(t, dir)
	if _, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatal(perr)
	}
	srv.Bus().Publish("test.one", map[string]any{"n": 1})
	srv.Bus().Publish("test.two", nil)

	// Догонка на канале команд: оба события сразу, подписка закрыта.
	res, perr := c.Call("events.subscribe", map[string]any{"after_seq": 0})
	if perr != nil {
		t.Fatalf("догонка: %v", perr)
	}
	events, _ := res["events"].([]any)
	if len(events) != 2 {
		t.Errorf("догонка = %d событий, хотим 2: %v", len(events), res["events"])
	}

	// Канал событий: догонка + живой стрим.
	es, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	srv.Bus().Publish("live.event", "x")

	topics := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(topics) < 3 {
		select {
		case params, ok := <-es.Events():
			if !ok {
				t.Fatalf("событийный канал закрыт: %v", topics)
			}
			topic, _ := params["topic"].(string)
			topics[topic] = true
		case <-deadline:
			t.Fatalf("не все события получены: %v", topics)
		}
	}
	for _, want := range []string{"test.one", "test.two", "live.event"} {
		if !topics[want] {
			t.Errorf("нет события %q: %v", want, topics)
		}
	}
}

// TestDaemonEventResync — after_seq вне буфера: RESYNC_REQUIRED.
func TestDaemonEventResync(t *testing.T) {
	srv, dir := startServer(t)
	srv.Bus().Publish("old", nil)
	// Буфер непуст: after_seq далеко в прошлом — вне буфера.
	es, err := client.DialEvents(dir, -1000000)
	if err == nil {
		es.Close()
		t.Fatal("ожидался отказ RESYNC_REQUIRED")
	}
}
