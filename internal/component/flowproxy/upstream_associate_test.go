package flowproxy

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// assocRelayOpts — поведение фейкового noauth-входа движка для
// openUpstreamAssociate.
type assocRelayOpts struct {
	requireUserPass bool // требует RFC1929 и отвечает 0xFF на noauth
	replyRep        byte // != 0 — ответить этим REP
	bound           netip.AddrPort
	rewrite         func(netip.AddrPort) netip.AddrPort
}

// assocRelay — минимальный SOCKS5-сервер без аутентификации для проверки
// openUpstreamAssociate: принимает UDP ASSOCIATE, эхом возвращает датаграммы.
type assocRelay struct {
	addr          string
	opts          assocRelayOpts
	datagrams     atomic.Int64
	controlClosed chan struct{}
	closeOnce     sync.Once

	mu           sync.Mutex
	sawAssociate bool
	associateDst netip.AddrPort
	udp          *net.UDPConn
}

func startAssocRelay(t *testing.T, opts assocRelayOpts) *assocRelay {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &assocRelay{addr: ln.Addr().String(), opts: opts, controlClosed: make(chan struct{})}
	t.Cleanup(func() {
		ln.Close()
		r.mu.Lock()
		pc := r.udp
		r.mu.Unlock()
		if pc != nil {
			pc.Close()
		}
	})
	go r.serve(ln)
	return r
}

func (r *assocRelay) markClosed() { r.closeOnce.Do(func() { close(r.controlClosed) }) }

func (r *assocRelay) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go r.serveConn(c)
	}
}

func (r *assocRelay) serveConn(c net.Conn) {
	defer c.Close()
	if r.opts.requireUserPass {
		_, _ = ReadGreeting(c, true)
		return
	}
	method, err := ReadGreeting(c, false)
	if err != nil || method != methodNoAuth {
		return
	}
	req, err := ReadRequest(c)
	if err != nil || req.CMD != cmdUDPAssociate {
		return
	}
	r.mu.Lock()
	r.sawAssociate = true
	r.associateDst = req.Addr
	r.mu.Unlock()
	if r.opts.replyRep != repSuccess {
		_ = WriteResponse(c, r.opts.replyRep, netip.MustParseAddrPort("127.0.0.1:9"))
		return
	}
	if r.opts.bound.IsValid() {
		if err := WriteResponse(c, repSuccess, r.opts.bound); err != nil {
			return
		}
		_, _ = net.Conn(c).Read(make([]byte, 1))
		r.markClosed()
		return
	}
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return
	}
	r.mu.Lock()
	r.udp = pc
	r.mu.Unlock()
	bound := pc.LocalAddr().(*net.UDPAddr).AddrPort()
	bound = normalizeUDPAddrPort(bound)
	if r.opts.rewrite != nil {
		bound = r.opts.rewrite(bound)
	}
	if err := WriteResponse(c, repSuccess, bound); err != nil {
		pc.Close()
		return
	}
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		_, _ = net.Conn(c).Read(make([]byte, 1))
		r.markClosed()
		_ = pc.Close()
	}()
	defer func() {
		_ = c.Close()
		_ = pc.Close()
		<-watcherDone
	}()
	buf := make([]byte, 65535)
	for {
		n, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		r.datagrams.Add(1)
		_, _ = pc.WriteToUDP(buf[:n], from)
	}
}

func (r *assocRelay) dst() (netip.AddrPort, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.associateDst, r.sawAssociate
}

func (r *assocRelay) waitControlClosed(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-r.controlClosed:
	case <-time.After(d):
		t.Fatal("сервер не увидел закрытие control-соединения")
	}
}

func TestOpenUpstreamAssociateRoundTrip(t *testing.T) {
	relay := startAssocRelay(t, assocRelayOpts{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assoc, err := openUpstreamAssociate(ctx, nil, relay.addr)
	if err != nil {
		t.Fatalf("openUpstreamAssociate: %v", err)
	}
	defer assoc.Close()
	dst, ok := relay.dst()
	if !ok {
		t.Fatal("relay не получил ASSOCIATE")
	}
	if dst != netip.MustParseAddrPort("0.0.0.0:0") {
		t.Fatalf("ASSOCIATE DST = %s, хотим 0.0.0.0:0", dst)
	}
	// Датаграмма с заголовком клиента уходит и возвращается дословно.
	dg := append(buildUDPResponseHeader(netip.MustParseAddrPort("127.0.0.1:5353")), []byte("raw-assoc")...)
	if n, err := assoc.Write(dg); err != nil || n != len(dg) {
		t.Fatalf("Write: n=%d err=%v", n, err)
	}
	_ = assoc.data.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	n, err := assoc.Read(buf)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !bytes.Equal(buf[:n], dg) {
		t.Fatalf("Read = %q, хотим %q", buf[:n], dg)
	}
	if relay.datagrams.Load() != 1 {
		t.Fatalf("relay получил %d датаграмм, хотим 1", relay.datagrams.Load())
	}
	if err := assoc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := assoc.Close(); err != nil {
		t.Fatalf("повторный Close: %v", err)
	}
	relay.waitControlClosed(t, 2*time.Second)
	if _, err := assoc.Write([]byte("x")); err == nil {
		t.Fatal("Write после Close не вернул ошибку")
	}
}

func TestOpenUpstreamAssociateRefusals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t.Run("нет noauth (0xFF)", func(t *testing.T) {
		relay := startAssocRelay(t, assocRelayOpts{requireUserPass: true})
		_, err := openUpstreamAssociate(ctx, nil, relay.addr)
		if err == nil {
			t.Fatal("ожидалась ошибка: сервер не принял noauth")
		}
		if !strings.Contains(err.Error(), "ff") {
			t.Fatalf("в ошибке нет выбранного метода ff: %v", err)
		}
	})

	t.Run("rep!=0", func(t *testing.T) {
		relay := startAssocRelay(t, assocRelayOpts{replyRep: repCommandNotSupported})
		_, err := openUpstreamAssociate(ctx, nil, relay.addr)
		if err == nil {
			t.Fatal("ожидалась ошибка с кодом отказа")
		}
		if !strings.Contains(err.Error(), "rep=7") {
			t.Fatalf("в ошибке нет кода rep=7: %v", err)
		}
	})

	t.Run("bound не loopback", func(t *testing.T) {
		relay := startAssocRelay(t, assocRelayOpts{bound: netip.MustParseAddrPort("192.0.2.1:1080")})
		_, err := openUpstreamAssociate(ctx, nil, relay.addr)
		if err == nil {
			t.Fatal("ожидалась ошибка для не-loopback bound")
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("в ошибке нет упоминания loopback: %v", err)
		}
		relay.waitControlClosed(t, 2*time.Second)
	})

	t.Run("bound порт 0", func(t *testing.T) {
		relay := startAssocRelay(t, assocRelayOpts{bound: netip.MustParseAddrPort("127.0.0.1:0")})
		_, err := openUpstreamAssociate(ctx, nil, relay.addr)
		if err == nil {
			t.Fatal("ожидалась ошибка для bound с портом 0")
		}
		if !strings.Contains(err.Error(), "порт 0") {
			t.Fatalf("неожиданная ошибка: %v", err)
		}
	})

	t.Run("недоступный вход", func(t *testing.T) {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		if _, err := openUpstreamAssociate(ctx, nil, addr); err == nil {
			t.Fatal("ожидалась ошибка подключения к закрытому входу")
		}
	})
}

func TestOpenUpstreamAssociateBoundNormalization(t *testing.T) {
	cases := []struct {
		name    string
		rewrite func(netip.AddrPort) netip.AddrPort
	}{
		{"unspecified", func(ap netip.AddrPort) netip.AddrPort {
			return netip.AddrPortFrom(netip.IPv4Unspecified(), ap.Port())
		}},
		{"ipv4-mapped", func(ap netip.AddrPort) netip.AddrPort {
			mapped := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 127, 0, 0, 1})
			return netip.AddrPortFrom(mapped, ap.Port())
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			relay := startAssocRelay(t, assocRelayOpts{rewrite: tc.rewrite})
			assoc, err := openUpstreamAssociate(context.Background(), nil, relay.addr)
			if err != nil {
				t.Fatalf("bound %s должен нормализоваться: %v", tc.name, err)
			}
			defer assoc.Close()
			if _, err := assoc.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			_ = assoc.data.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 16)
			n, err := assoc.Read(buf)
			if err != nil {
				t.Fatalf("ответ эха: %v", err)
			}
			if string(buf[:n]) != "ping" {
				t.Fatalf("получено %q, хотим ping", buf[:n])
			}
		})
	}
}
