package client

import (
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
	"github.com/Blazeeers/bypass-manager/go/internal/transport"
	"net"
	"testing"
	"time"
)

func TestSubscribeAndEventInOneRead(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := &Client{conn: a, reader: protocol.NewMessageReader()}
	defer c.Close()
	a.SetDeadline(time.Now().Add(time.Second))
	go func() {
		b.Read(make([]byte, 4096))
		b.Write([]byte(`{"jsonrpc":"2.0","id":"1","result":{}}
{"jsonrpc":"2.0","method":"event","params":{"topic":"ready"}}
`))
		b.Close()
	}()
	if _, e := c.Call("events.subscribe", nil); e != nil {
		t.Fatal(e)
	}
	es := &EventStream{client: c, events: make(chan map[string]any, 1), done: make(chan struct{})}
	es.readLoop()
	if ev := <-es.Events(); ev["topic"] != "ready" {
		t.Fatal("lost first event")
	}
	select {
	case <-es.Done():
	default:
		t.Fatal("missing EOF signal")
	}
}
func TestMalformedUnixEndpoint(t *testing.T) {
	dir := t.TempDir()
	if _, err := transport.WriteEndpointFile(dir, map[string]any{"transport": "unix"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Dial(dir); err == nil {
		t.Fatal("missing path")
	}
}
