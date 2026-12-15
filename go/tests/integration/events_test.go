package integration

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/client"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

func TestDaemonEventChannel(t *testing.T) {
	srv, dir := startServer(t)
	srv.Bus().Publish("test.one", map[string]any{"n": 1})
	srv.Bus().Publish("test.two", nil)

	old, err := client.ResumeEvents(dir, "previous", 1)
	if err == nil {
		old.Close()
		t.Fatal("accepted stale instance")
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.KindResyncRequired {
		t.Fatal(err)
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

func TestResumeFromSnapshot(t *testing.T) {
	srv, dir := startServer(t)
	srv.Bus().Publish("before", nil)
	c := dial(t, dir)
	if _, e := c.Hello("test", "1", protocol.ChannelCommands, c.Token(dir)); e != nil {
		t.Fatal(e)
	}
	snap, e := c.Call("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	id, ok := snap["instance_id"].(string)
	if !ok || id != srv.InstanceID() {
		t.Fatal(snap)
	}
	cursor, ok := snap["event_seq"].(json.Number)
	if !ok {
		t.Fatal(snap)
	}
	seq, err := cursor.Int64()
	if err != nil || seq != 1 {
		t.Fatal(cursor)
	}
	srv.Bus().Publish("after", nil)
	stream, err := client.ResumeEvents(dir, id, seq)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	select {
	case ev := <-stream.Events():
		if ev["topic"] != "after" {
			t.Fatal(ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event missing")
	}
}
