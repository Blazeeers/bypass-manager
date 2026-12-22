package flowproxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tcpPair возвращает два конца локального TCP-соединения.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		ch <- c
	}()
	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c2 := <-ch
	if c2 == nil {
		c1.Close()
		t.Fatal("accept failed")
	}
	return c1, c2
}

func waitCond(t *testing.T, timeout time.Duration, what string, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestRelayLiveStatsMonotonic(t *testing.T) {
	clientPeer, clientSrv := tcpPair(t)
	upstreamPeer, upstreamSrv := tcpPair(t)
	defer clientPeer.Close()
	defer upstreamPeer.Close()

	var stats LiveStats
	var firstCalls atomic.Int64
	var firstAt atomic.Int64
	var firstTX atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = RelayWithStats(context.Background(), clientSrv, upstreamSrv, &stats, func() {
			firstAt.Store(time.Now().UnixNano())
			firstTX.Store(stats.TX.Load())
			firstCalls.Add(1)
		})
	}()

	time.Sleep(50 * time.Millisecond)
	if stats.RX.Load() != 0 || stats.TX.Load() != 0 || stats.LastRX.Load() != 0 || stats.FirstByte.Load() != 0 || firstCalls.Load() != 0 {
		t.Fatalf("счётчики до передачи не нулевые: rx=%d tx=%d lastrx=%d first=%d firstCalls=%d",
			stats.RX.Load(), stats.TX.Load(), stats.LastRX.Load(), stats.FirstByte.Load(), firstCalls.Load())
	}

	// RX: клиент→вход, порциями; счётчик растёт монотонно и равен записанному.
	chunks := []string{"abc", "de", "fghij"}
	var want int64
	var prev int64
	for _, ch := range chunks {
		if _, err := io.WriteString(clientPeer, ch); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(ch))
		if _, err := io.ReadFull(upstreamPeer, buf); err != nil {
			t.Fatal(err)
		}
		if string(buf) != ch {
			t.Fatalf("получено %q, ожидалось %q", buf, ch)
		}
		want += int64(len(ch))
		waitCond(t, time.Second, "RX", func() bool { return stats.RX.Load() == want })
		cur := stats.RX.Load()
		if cur < prev {
			t.Fatalf("RX уменьшился: %d < %d", cur, prev)
		}
		prev = cur
		if stats.LastRX.Load() == 0 {
			t.Fatal("LastRX не установлен после записи")
		}
		if stats.FirstByte.Load() != 0 {
			t.Fatal("FirstByte установлен до ответа входа")
		}
	}
	if stats.RX.Load() != 10 {
		t.Fatalf("RX=%d, ожидалось 10", stats.RX.Load())
	}

	// TX: вход→клиент; first вызывается только после успешной записи.
	if _, err := io.WriteString(upstreamPeer, "hello"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(clientPeer, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "hello" {
		t.Fatalf("клиент получил %q", buf)
	}
	waitCond(t, time.Second, "TX", func() bool { return stats.TX.Load() == 5 && firstCalls.Load() == 1 })
	if stats.FirstByte.Load() == 0 {
		t.Fatal("FirstByte не установлен после первого ответа")
	}
	if stats.LastTX.Load() == 0 {
		t.Fatal("LastTX не установлен")
	}
	if firstCalls.Load() != 1 {
		t.Fatalf("first вызван %d раз, ожидалось 1", firstCalls.Load())
	}
	if firstTX.Load() != 5 {
		t.Fatalf("в момент first TX=%d, ожидалось 5 (после записи)", firstTX.Load())
	}
	if firstAt.Load() < stats.FirstByte.Load() {
		t.Fatal("first вызван раньше фиксации первого байта")
	}

	if _, err := io.WriteString(upstreamPeer, "world"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(clientPeer, buf); err != nil {
		t.Fatal(err)
	}
	waitCond(t, time.Second, "TX=10", func() bool { return stats.TX.Load() == 10 })
	if firstCalls.Load() != 1 {
		t.Fatalf("first вызван повторно: %d", firstCalls.Load())
	}

	clientPeer.Close()
	upstreamPeer.Close()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("Relay не завершился")
	}
}

var errBoomWrite = errors.New("boom write")

// failWriteConn пропускает записи до limit байт и затем возвращает
// частичную запись с ошибкой, не передавая недописанный хвост.
type failWriteConn struct {
	net.Conn
	mu      sync.Mutex
	limit   int
	written int
	failed  atomic.Bool
}

func (f *failWriteConn) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed.Load() {
		return 0, errBoomWrite
	}
	if f.written+len(p) > f.limit {
		n := f.limit - f.written
		if n < 0 {
			n = 0
		}
		f.written += n
		f.failed.Store(true)
		return n, errBoomWrite
	}
	n, err := f.Conn.Write(p)
	f.written += n
	return n, err
}

func TestRelayFailedWriteNotCounted(t *testing.T) {
	// Ошибка записи в направлении RX: недописанные байты не считаются.
	clientPeer, clientSrv := tcpPair(t)
	upstreamPeer, upstreamSrv := tcpPair(t)
	badUpstream := &failWriteConn{Conn: upstreamSrv, limit: 3}

	var rxStats LiveStats
	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		_, _ = RelayWithStats(context.Background(), clientSrv, badUpstream, &rxStats)
	}()

	if _, err := io.WriteString(clientPeer, "abcdef"); err != nil {
		t.Fatal(err)
	}
	waitCond(t, time.Second, "ошибка записи", func() bool { return badUpstream.failed.Load() })
	// Ничего не должно было уйти в upstream (частичная запись отброшена).
	_ = upstreamPeer.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	buf := make([]byte, 16)
	if n, err := upstreamPeer.Read(buf); err == nil || n > 0 {
		t.Fatalf("недописанные байты ушли в вход: n=%d err=%v", n, err)
	}
	_ = upstreamPeer.SetReadDeadline(time.Time{})
	time.Sleep(50 * time.Millisecond)
	if got := rxStats.RX.Load(); got != 0 {
		t.Fatalf("RX=%d после ошибки записи, ожидалось 0", got)
	}
	if rxStats.LastRX.Load() != 0 {
		t.Fatal("LastRX установлен при ошибке записи")
	}
	clientPeer.Close()
	upstreamPeer.Close()
	select {
	case <-rxDone:
	case <-time.After(4 * time.Second):
		t.Fatal("Relay (RX error) не завершился")
	}

	// Ошибка первой записи в направлении TX: first не вызывается, TX=0.
	clientPeer2, clientSrv2 := tcpPair(t)
	upstreamPeer2, upstreamSrv2 := tcpPair(t)
	badClient := &failWriteConn{Conn: clientSrv2, limit: 2}
	var txStats LiveStats
	var firstCalls atomic.Int64
	txDone := make(chan struct{})
	go func() {
		defer close(txDone)
		_, _ = RelayWithStats(context.Background(), badClient, upstreamSrv2, &txStats, func() {
			firstCalls.Add(1)
		})
	}()

	if _, err := io.WriteString(upstreamPeer2, "hello"); err != nil {
		t.Fatal(err)
	}
	waitCond(t, time.Second, "ошибка записи TX", func() bool { return badClient.failed.Load() })
	time.Sleep(50 * time.Millisecond)
	if got := txStats.TX.Load(); got != 0 {
		t.Fatalf("TX=%d после ошибки записи, ожидалось 0", got)
	}
	if txStats.FirstByte.Load() != 0 {
		t.Fatal("FirstByte установлен при ошибке первой записи")
	}
	if firstCalls.Load() != 0 {
		t.Fatalf("first вызван %d раз при ошибке записи", firstCalls.Load())
	}
	clientPeer2.Close()
	upstreamPeer2.Close()
	select {
	case <-txDone:
	case <-time.After(4 * time.Second):
		t.Fatal("Relay (TX error) не завершился")
	}
}

type eventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *eventLog) add(e Event) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *eventLog) snapshot() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.events...)
}

func (l *eventLog) waitFor(t *testing.T, timeout time.Duration, what string, pred func(Event) bool) Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, e := range l.snapshot() {
			if pred(e) {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("событие не получено: %s (всего %d)", what, len(l.snapshot()))
	return Event{}
}

func deadAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestDecideEmptyAllowedRejects(t *testing.T) {
	target, closeTarget := markerServer(t, "DIRECT|")
	defer closeTarget()
	direct := newFakeUpstream(t, "u", "p", target)
	t.Cleanup(func() { direct.ln.Close() })

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Reason: "blocked by policy", Scope: "game", PolicyRevision: "rev-7", Confidence: 0.9}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	if _, err := socksClientDial(t, addr, "svc", "secret", "x.example", 443); err == nil {
		t.Fatal("ожидался отказ при пустом Allowed")
	} else if !strings.Contains(err.Error(), "rep=2") {
		t.Fatalf("ожидался REP=not_allowed(2), получено: %v", err)
	}
	e := log.waitFor(t, time.Second, "ConnectError", func(e Event) bool { return e.Type == EventConnectError && e.Target == "x.example:443" })
	if e.Reason != "blocked by policy" || !strings.Contains(e.Err, "blocked by policy") {
		t.Errorf("Reason/Err: %q / %q", e.Reason, e.Err)
	}
	if e.DecisionReason != "blocked by policy" || e.Scope != "game" || e.PolicyRevision != "rev-7" {
		t.Errorf("метаданные решения потеряны: %+v", e)
	}
	if e.FlowID == 0 {
		t.Error("FlowID должен быть ненулевым")
	}
	if len(e.Allowed) != 0 {
		t.Errorf("Allowed=%v, ожидалось пусто", e.Allowed)
	}
	if direct.handled.Load() != 0 {
		t.Error("вход не должен вызываться при отказе")
	}
	if flows := srv.Flows(); len(flows) != 0 {
		t.Errorf("Flows=%v после отказа", flows)
	}
}

func TestDecideAllowedOnlyProxyVPNOnly(t *testing.T) {
	directTarget, closeDirect := markerServer(t, "DIRECT|")
	defer closeDirect()
	proxyTarget, closeProxy := markerServer(t, "PROXY|")
	defer closeProxy()
	direct := newFakeUpstream(t, "u", "p", directTarget)
	proxy := newFakeUpstream(t, "u", "p", proxyTarget)
	t.Cleanup(func() { direct.ln.Close(); proxy.ln.Close() })

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u", Password: "p"},
			"proxy":  {Tag: "proxy", Addr: proxy.addr(), Username: "u", Password: "p"},
		},
		Fallback: true, // при Decide не должен применяться
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "proxy", Allowed: []string{"proxy"}, Reason: "vpn-only", Scope: "site", PolicyRevision: "p2"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := socksClientDial(t, addr, "svc", "secret", "site.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "hi"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(buf[:n]), "PROXY|") {
		t.Fatalf("ожидался PROXY, получен %q", buf[:n])
	}
	if direct.handled.Load() != 0 || proxy.handled.Load() != 1 {
		t.Fatalf("direct=%d proxy=%d, ожидалось 0 и 1", direct.handled.Load(), proxy.handled.Load())
	}
	ok := log.waitFor(t, time.Second, "ConnectOK", func(e Event) bool { return e.Type == EventConnectOK })
	if ok.FlowID == 0 || len(ok.Allowed) != 1 || ok.Allowed[0] != "proxy" || ok.DecisionReason != "vpn-only" {
		t.Errorf("ConnectOK: %+v", ok)
	}
	fr := log.waitFor(t, time.Second, "FirstReply", func(e Event) bool { return e.Type == EventFirstReply })
	if fr.FlowID != ok.FlowID || fr.FirstReplyAt == 0 || fr.LastActivity == 0 || fr.UDP {
		t.Errorf("FirstReply: %+v", fr)
	}
}

func TestDecideFailedAllowedNoDirectFallback(t *testing.T) {
	directTarget, closeDirect := markerServer(t, "DIRECT|")
	defer closeDirect()
	direct := newFakeUpstream(t, "u", "p", directTarget)
	t.Cleanup(func() { direct.ln.Close() })

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u", Password: "p"},
			"proxy":  {Tag: "proxy", Addr: deadAddr(t), Username: "u", Password: "p"},
		},
		Fallback: true,
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "proxy", Allowed: []string{"proxy"}, Reason: "vpn-only", PolicyRevision: "p3"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	if _, err := socksClientDial(t, addr, "svc", "secret", "game.example", 443); err == nil {
		t.Fatal("ожидался отказ: единственный разрешённый путь proxy недоступен")
	} else if !strings.Contains(err.Error(), "rep=1") {
		t.Fatalf("ожидался REP=general_failure(1), получено: %v", err)
	}
	if direct.handled.Load() != 0 {
		t.Fatal("direct не должен пробоваться при Allowed=[proxy]")
	}
	e := log.waitFor(t, time.Second, "ConnectError proxy", func(e Event) bool {
		return e.Type == EventConnectError && e.Upstream == "proxy"
	})
	if e.Reason == "" || e.Err == "" || e.PolicyRevision != "p3" || e.FlowID == 0 {
		t.Errorf("ConnectError: %+v", e)
	}
	if len(e.Allowed) != 1 || e.Allowed[0] != "proxy" {
		t.Errorf("Allowed=%v", e.Allowed)
	}
	waitCond(t, time.Second, "Flows пуст", func() bool { return len(srv.Flows()) == 0 })
}

func TestDecidePrimaryOrdering(t *testing.T) {
	directTarget, closeDirect := markerServer(t, "DIRECT|")
	defer closeDirect()
	proxyTarget, closeProxy := markerServer(t, "PROXY|")
	defer closeProxy()
	direct := newFakeUpstream(t, "u", "p", directTarget)
	proxy := newFakeUpstream(t, "u", "p", proxyTarget)
	t.Cleanup(func() { direct.ln.Close(); proxy.ln.Close() })

	var primary atomic.Value
	primary.Store("proxy")
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u", Password: "p"},
			"proxy":  {Tag: "proxy", Addr: proxy.addr(), Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: primary.Load().(string), Allowed: []string{"direct", "proxy"}, Reason: "both"}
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
			t.Fatalf("ожидалось %q, получено %q err=%v", want, b, err)
		}
	}
	c1, err := socksClientDial(t, addr, "svc", "secret", "a.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	readPrefix(c1, "PROXY|")
	c1.Close()

	primary.Store("direct")
	c2, err := socksClientDial(t, addr, "svc", "secret", "b.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	readPrefix(c2, "DIRECT|")
	c2.Close()

	// Вне Allowed Primary игнорируется.
	if got := decisionAttempts(RouteDecision{Primary: "direct", Allowed: []string{"proxy"}}); len(got) != 1 || got[0] != "proxy" {
		t.Fatalf("decisionAttempts=%v", got)
	}
	if got := decisionAttempts(RouteDecision{Primary: "proxy", Allowed: []string{"direct", "proxy"}}); len(got) != 2 || got[0] != "proxy" || got[1] != "direct" {
		t.Fatalf("decisionAttempts=%v", got)
	}
}

func TestLegacyFallbackOnlyWithoutDecide(t *testing.T) {
	proxyTarget, closeProxy := markerServer(t, "PROXY|")
	defer closeProxy()
	proxy := newFakeUpstream(t, "u", "p", proxyTarget)
	t.Cleanup(func() { proxy.ln.Close() })

	upstreams := map[string]UpstreamConfig{
		"direct": {Tag: "direct", Addr: deadAddr(t), Username: "u", Password: "p"},
		"proxy":  {Tag: "proxy", Addr: proxy.addr(), Username: "u", Password: "p"},
	}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: upstreams,
		Route:     func(req Request) (string, error) { return "direct", nil },
		Fallback:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := socksClientDial(t, addr, "svc", "secret", "cdn.example", 443)
	if err != nil {
		t.Fatalf("старый путь с Fallback должен перейти на proxy: %v", err)
	}
	b := make([]byte, len("PROXY|"))
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "PROXY|" {
		t.Fatalf("ожидался PROXY, получено %q err=%v", b, err)
	}
	c.Close()
	if proxy.handled.Load() != 1 {
		t.Fatalf("proxy.handled=%d", proxy.handled.Load())
	}
}

func TestFlowsTCPSnapshot(t *testing.T) {
	target, closeTarget := markerServer(t, "E|")
	defer closeTarget()
	up := newFakeUpstream(t, "u", "p", target)
	t.Cleanup(func() { up.ln.Close() })

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: up.addr(), Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "default"}
		},
		Epoch:   func() uint64 { return 42 },
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := socksClientDial(t, addr, "svc", "secret", "cdn.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "hello"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 7)
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "E|hello" {
		t.Fatalf("эхо: %q err=%v", buf, err)
	}
	// Даём обработчику зафиксировать счётчики, затем снимаем FlowInfo.
	time.Sleep(50 * time.Millisecond)
	fl := srv.Flows()
	if len(fl) != 1 {
		t.Fatalf("Flows=%v", fl)
	}
	fi := fl[0]
	if fi.RX != 5 || fi.TX != 7 {
		t.Fatalf("FlowInfo RX=%d TX=%d, ожидалось 5 и 7", fi.RX, fi.TX)
	}
	if fi.FlowID == 0 || fi.Epoch != 42 || fi.UDP {
		t.Errorf("идентификация потока: %+v", fi)
	}
	if fi.Target != "cdn.example:443" || fi.Upstream != "direct" {
		t.Errorf("Target/Upstream: %q / %q", fi.Target, fi.Upstream)
	}
	if fi.FirstByteAt == 0 || fi.LastActivity == 0 || fi.StartedAt == 0 {
		t.Errorf("времена: %+v", fi)
	}
	if len(fi.Allowed) != 1 || fi.Allowed[0] != "direct" {
		t.Errorf("Allowed=%v", fi.Allowed)
	}
	if fi.LastActivity < fi.StartedAt {
		t.Errorf("LastActivity раньше StartedAt: %+v", fi)
	}
	// Скорость: между двумя снимками передаём ещё данные.
	before := srv.Flows()
	time.Sleep(100 * time.Millisecond)
	if _, err := io.WriteString(c, "more"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, buf[:4]); err != nil || string(buf[:4]) != "more" {
		t.Fatalf("эхо 2: %q err=%v", buf[:4], err)
	}
	time.Sleep(50 * time.Millisecond)
	after := srv.Flows()
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("Flows before=%v after=%v", before, after)
	}
	if after[0].RX <= before[0].RX || after[0].TX <= before[0].TX {
		t.Fatalf("счётчики не выросли: before=%+v after=%+v", before[0], after[0])
	}
	if after[0].RXRate <= 0 || after[0].TXRate <= 0 {
		t.Errorf("скорости должны быть положительными при передаче: rx=%v tx=%v", after[0].RXRate, after[0].TXRate)
	}

	// После закрытия поток исчезает из снимка.
	c.Close()
	waitCond(t, 4*time.Second, "Flows пуст после закрытия", func() bool { return len(srv.Flows()) == 0 })
	closeEv := log.waitFor(t, 2*time.Second, "FlowClose", func(e Event) bool { return e.Type == EventFlowClose })
	if closeEv.FlowID != fi.FlowID || closeEv.RX != 9 || closeEv.TX != 11 || closeEv.Epoch != 42 {
		t.Errorf("FlowClose: %+v", closeEv)
	}
	if closeEv.FirstReplyAt == 0 || closeEv.LastActivity == 0 || closeEv.Upstream != "direct" {
		t.Errorf("FlowClose времена/вход: %+v", closeEv)
	}
}

func TestUDPAssociationLiveEvents(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)
	fragBefore := UDPFragDropped()

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "rule:udp", Scope: "scope-udp", PolicyRevision: "p1"}
		},
		Epoch:          func() uint64 { return 7 },
		UDPIdleSeconds: 1,
		OnEvent:        log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatalf("associate: %v", err)
	}
	defer ctrl.Close()

	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	_ = udpC.SetDeadline(time.Now().Add(3 * time.Second))
	dg := udpDatagramBytes(echoAP, 0, []byte("ping"))
	if _, err := udpC.Write(dg); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, udpMaxDatagram)
	n, _, err := udpC.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ответ не получен: %v", err)
	}
	if !bytes.Contains(buf[:n], []byte("UPR|ping")) {
		t.Fatalf("ответ: %q", buf[:n])
	}

	fr := log.waitFor(t, 2*time.Second, "FirstReply UDP", func(e Event) bool {
		return e.Type == EventFirstReply && e.UDP
	})
	if fr.FlowID == 0 || fr.Epoch != 7 || fr.Upstream != "direct" {
		t.Errorf("FirstReply: %+v", fr)
	}
	if fr.UDPRX != 1 || fr.UDPTX != 1 || fr.RX != 4 || fr.TX != 8 {
		t.Errorf("байты/дейтаграммы FirstReply: rx=%d tx=%d udprx=%d udptx=%d", fr.RX, fr.TX, fr.UDPRX, fr.UDPTX)
	}
	if fr.FirstReplyAt == 0 || fr.LastActivity == 0 {
		t.Errorf("времена FirstReply: %+v", fr)
	}
	if len(fr.Allowed) != 1 || fr.Allowed[0] != "direct" || fr.DecisionReason != "rule:udp" || fr.Scope != "scope-udp" || fr.PolicyRevision != "p1" {
		t.Errorf("решение FirstReply: %+v", fr)
	}

	// Снимок активной UDP-ассоциации.
	fl := srv.Flows()
	if len(fl) != 1 || !fl[0].UDP {
		t.Fatalf("Flows=%+v", fl)
	}
	fi := fl[0]
	if fi.FlowID == fr.FlowID || fi.FlowID == 0 || fr.FlowID == 0 || fi.Epoch != 7 || fi.Target != echoAddr || fi.Upstream != "direct" {
		t.Errorf("FlowInfo: %+v", fi)
	}
	if fi.RX != 4 || fi.TX != 8 || fi.UDPRX != 1 || fi.UDPTX != 1 {
		t.Errorf("FlowInfo счётчики: %+v", fi)
	}
	if fi.FirstByteAt != fr.FirstReplyAt || fi.LastActivity == 0 || len(fi.Allowed) != 1 || fi.Allowed[0] != "direct" {
		t.Errorf("FlowInfo метаданные: %+v", fi)
	}

	// SOCKS-фрагмент отбрасывается: ответа нет, счётчики не растут.
	frag := udpDatagramBytes(echoAP, 1, []byte("fragment"))
	if _, err := udpC.Write(frag); err != nil {
		t.Fatal(err)
	}
	_ = udpC.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	if _, _, err := udpC.ReadFrom(buf); err == nil {
		t.Fatal("на фрагмент пришёл ответ")
	}
	if UDPFragDropped() <= fragBefore {
		t.Error("UDPFragDropped не увеличился")
	}
	time.Sleep(50 * time.Millisecond)
	if fl := srv.Flows(); len(fl) != 1 || fl[0].UDPRX != 1 || fl[0].RX != 4 {
		t.Errorf("фрагмент изменил счётчики: %+v", fl)
	}

	// Посторонний источник отбрасывается.
	foreign, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if _, err := foreign.Write(udpDatagramBytes(echoAP, 0, []byte("evil"))); err != nil {
		t.Fatal(err)
	}
	_ = foreign.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	// foreign — connected сокет: либо timeout, либо ошибка ICMP; данных быть не должно.
	if m, err := foreign.Read(buf); err == nil || m > 0 {
		t.Fatalf("постороннему источнику пришёл ответ: n=%d err=%v", m, err)
	}
	time.Sleep(50 * time.Millisecond)
	if fl := srv.Flows(); len(fl) != 1 || fl[0].UDPRX != 1 || fl[0].RX != 4 || fl[0].UDPTX != 1 {
		t.Errorf("посторонний источник изменил счётчики: %+v", fl)
	}

	// Закрытие по idle: событие FlowClose с итогами и причиной.
	closeEv := log.waitFor(t, 4*time.Second, "FlowClose UDP idle", func(e Event) bool {
		return e.Type == EventFlowClose && e.UDP && e.FlowID == fi.FlowID
	})
	if closeEv.EndReason != "idle" {
		t.Errorf("EndReason=%q, ожидалось idle", closeEv.EndReason)
	}
	if closeEv.FlowID != fi.FlowID || closeEv.Epoch != 7 || closeEv.Upstream != "direct" || closeEv.Target != echoAddr {
		t.Errorf("FlowClose: %+v", closeEv)
	}
	if closeEv.RX != 4 || closeEv.TX != 8 || closeEv.UDPRX != 1 || closeEv.UDPTX != 1 {
		t.Errorf("FlowClose счётчики: rx=%d tx=%d udprx=%d udptx=%d", closeEv.RX, closeEv.TX, closeEv.UDPRX, closeEv.UDPTX)
	}
	if closeEv.FirstReplyAt != fr.FirstReplyAt || closeEv.LastActivity < closeEv.FirstReplyAt {
		t.Errorf("FlowClose времена: %+v", closeEv)
	}
	if len(closeEv.Allowed) != 1 || closeEv.Allowed[0] != "direct" {
		t.Errorf("FlowClose Allowed=%v", closeEv.Allowed)
	}
	if fl := srv.Flows(); len(fl) != 0 {
		t.Errorf("Flows после закрытия: %+v", fl)
	}

	// После закрытия ассоциации датаграммы не пересылаются.
	_, _ = udpC.Write(dg)
	_ = udpC.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	if m, _, err := udpC.ReadFrom(buf); err == nil && m > 0 {
		t.Fatal("датаграмма получена после закрытия ассоциации")
	}
}

func TestUDPEpochChangeClears(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)

	var epoch atomic.Uint64
	epoch.Store(10)
	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "direct", nil },
		Epoch:          epoch.Load,
		UDPIdleSeconds: 30,
		OnEvent:        log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	_ = udpC.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := udpC.Write(udpDatagramBytes(echoAP, 0, []byte("ping"))); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, udpMaxDatagram)
	if _, _, err := udpC.ReadFrom(buf); err != nil {
		t.Fatal(err)
	}
	if fl := srv.Flows(); len(fl) != 1 || fl[0].Epoch != 10 {
		t.Fatalf("Flows до смены поколения: %+v", fl)
	}

	epoch.Store(11)
	closeEv := log.waitFor(t, 3*time.Second, "FlowClose epoch_changed", func(e Event) bool {
		return e.Type == EventFlowClose && e.UDP
	})
	if closeEv.EndReason != "epoch_changed" {
		t.Errorf("EndReason=%q, ожидалось epoch_changed", closeEv.EndReason)
	}
	if fl := srv.Flows(); len(fl) != 0 {
		t.Errorf("Flows после смены поколения: %+v", fl)
	}
	// После смены поколения старый bound-сокет ничего не пересылает.
	_ = udpC.SetDeadline(time.Now().Add(250 * time.Millisecond))
	_, _ = udpC.Write(udpDatagramBytes(echoAP, 0, []byte("again")))
	if m, _, err := udpC.ReadFrom(buf); err == nil && m > 0 {
		t.Fatal("ответ получен после смены поколения")
	}
}

func TestUDPControlCloseAndDecideDenied(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)

	var log eventLog
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"}},
		Decide:         func(req Request) RouteDecision { return RouteDecision{Reason: "udp blocked"} },
		UDPIdleSeconds: 30,
		OnEvent:        log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	_ = udpC.SetDeadline(time.Now().Add(300 * time.Millisecond))
	_, _ = udpC.Write(udpDatagramBytes(echoAP, 0, []byte("ping")))
	buf := make([]byte, udpMaxDatagram)
	if m, _, err := udpC.ReadFrom(buf); err == nil && m > 0 {
		t.Fatal("ответ при пустом Allowed")
	}
	e := log.waitFor(t, time.Second, "ConnectError UDP", func(e Event) bool {
		return e.Type == EventConnectError && e.UDP
	})
	if e.Reason != "udp blocked" || e.DecisionReason != "udp blocked" || e.FlowID == 0 || e.Target != echoAddr {
		t.Errorf("ConnectError UDP: %+v", e)
	}
	if fl := srv.Flows(); len(fl) != 1 || fl[0].RX != 0 || fl[0].TX != 0 || fl[0].UDPRX != 0 {
		t.Errorf("Flows после отказа: %+v", fl)
	}

	// Закрытие control очищает ассоциацию.
	ctrl.Close()
	closeEv := log.waitFor(t, 2*time.Second, "FlowClose control_closed", func(e Event) bool {
		return e.Type == EventFlowClose && e.UDP
	})
	if closeEv.EndReason != "control_closed" {
		t.Errorf("EndReason=%q, ожидалось control_closed", closeEv.EndReason)
	}
	if fl := srv.Flows(); len(fl) != 0 {
		t.Errorf("Flows после закрытия control: %+v", fl)
	}
}
