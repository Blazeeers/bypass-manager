package flowproxy

import (
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// TestDecideExistingFlowKeepsUpstream — смена решения (деградация direct →
// новые потоки на proxy) не мигрирует и не рвёт уже открытый поток: решение
// принимается один раз на CONNECT, relay остаётся на прежнем upstream.
func TestDecideExistingFlowKeepsUpstream(t *testing.T) {
	directTarget, closeDirect := markerServer(t, "DIRECT|")
	defer closeDirect()
	proxyTarget, closeProxy := markerServer(t, "PROXY|")
	defer closeProxy()
	direct := newFakeUpstream(t, "u", "p", directTarget)
	proxy := newFakeUpstream(t, "u", "p", proxyTarget)
	t.Cleanup(func() { direct.ln.Close(); proxy.ln.Close() })

	var primary atomic.Value
	primary.Store("direct")
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u", Password: "p"},
			"proxy":  {Tag: "proxy", Addr: proxy.addr(), Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			d := primary.Load().(string)
			return RouteDecision{Primary: d, Allowed: []string{d}, Reason: "test"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	readPrefix := func(c net.Conn, want string) {
		t.Helper()
		b := make([]byte, len(want))
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, b); err != nil || string(b) != want {
			t.Fatalf("получено %q, ожидали %q err=%v", b, want, err)
		}
	}
	c1, err := socksClientDial(t, addr, "svc", "secret", "a.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	readPrefix(c1, "DIRECT|")

	// Деградация: новые потоки — только proxy.
	primary.Store("proxy")
	c2, err := socksClientDial(t, addr, "svc", "secret", "b.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	readPrefix(c2, "PROXY|")

	// Уже открытый поток продолжает обмен через direct.
	if _, err := c1.Write([]byte("ping")); err != nil {
		t.Fatalf("запись в старый поток: %v", err)
	}
	readPrefix(c1, "ping")

	waitCond(t, time.Second, "потоки в снимке", func() bool { return len(srv.Flows()) == 2 })
	got := map[string]bool{}
	for _, f := range srv.Flows() {
		got[f.Upstream] = true
	}
	if !got["direct"] || !got["proxy"] {
		t.Fatalf("upstream'ы потоков = %v, хотим direct и proxy", got)
	}
}
