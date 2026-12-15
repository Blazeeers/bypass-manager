package client

import (
	"net"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// TestClientTimeoutDistinct — тайм-аут отличим от отказа демона (Q4-G05):
// молчащий сервер с истёкшим пределом даёт маркер тайм-аута; сервер с
// RPC-ошибкой — отказ без маркера.
func TestClientTimeoutDistinct(t *testing.T) {
	// Сервер принимает соединения, но не отвечает.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn // соединение открыто, ответы не шлются
		}
	}()
	dir := t.TempDir()
	port := ln.Addr().(*net.TCPAddr).Port
	if _, err := transport.WriteEndpointFile(dir, map[string]any{
		"transport": "tcp", "host": "127.0.0.1", "port": float64(port), "token": "t",
	}); err != nil {
		t.Fatal(err)
	}
	c, err := Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, perr := c.Call("core.health", nil)
	c.Close()
	if perr == nil || !IsTimeout(perr) {
		t.Errorf("ожидался тайм-аут, получено %v", perr)
	}

	// Сервер отвечает RPC-ошибкой: отказ, не тайм-аут.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	go func() {
		conn, err := ln2.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf) // запрос клиента (id=1)
		resp := `{"jsonrpc":"2.0","error":{"code":-32601,"message":"метод не найден","data":{"kind":"METHOD_NOT_FOUND"}},"id":"1"}` + "\n"
		_, _ = conn.Write([]byte(resp))
		time.Sleep(200 * time.Millisecond)
	}()
	dir2 := t.TempDir()
	port2 := ln2.Addr().(*net.TCPAddr).Port
	if _, err := transport.WriteEndpointFile(dir2, map[string]any{
		"transport": "tcp", "host": "127.0.0.1", "port": float64(port2), "token": "t",
	}); err != nil {
		t.Fatal(err)
	}
	c2, err := Dial(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := c2.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, perr = c2.Call("nope", nil)
	if perr == nil || IsTimeout(perr) {
		t.Errorf("ожидался отказ, не тайм-аут: %v", perr)
	}
	if perr != nil && perr.Kind != protocol.KindMethodNotFound {
		t.Errorf("kind = %v, хотим METHOD_NOT_FOUND", perr.Kind)
	}
}
