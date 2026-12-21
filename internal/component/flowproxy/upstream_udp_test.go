package flowproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
)

// upsRelayOpts — поведение локального SOCKS5-входа с UDP ASSOCIATE.
type upsRelayOpts struct {
	user, pass string
	replyRep   byte                                // != 0 — ответить этим REP и закрыть control
	bound      netip.AddrPort                      // валиден — подменить bound в ответе (data-сокета нет)
	rewrite    func(netip.AddrPort) netip.AddrPort // переписать реальный bound data-сокета
	manual     bool                                // не пересылать: считать датаграммы и помнить адрес клиента
}

// upsRelay — минимальный SOCKS5-сервер для тестов DialUpstreamUDP: RFC1929,
// UDP ASSOCIATE и (кроме manual) пересылка датаграмм реальным получателям.
// Одна ассоциация на экземпляр.
type upsRelay struct {
	addr          string
	opts          upsRelayOpts
	datagrams     atomic.Int64
	controlClosed chan struct{}
	closeOnce     sync.Once

	mu     sync.Mutex
	udp    *net.UDPConn
	client *net.UDPAddr
}

func startUPSRelay(t *testing.T, opts upsRelayOpts) *upsRelay {
	t.Helper()
	if opts.user == "" {
		opts.user = "relay"
	}
	if opts.pass == "" {
		opts.pass = "secret"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &upsRelay{addr: ln.Addr().String(), opts: opts, controlClosed: make(chan struct{})}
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

func (r *upsRelay) markControlClosed() {
	r.closeOnce.Do(func() { close(r.controlClosed) })
}

func (r *upsRelay) serve(ln net.Listener) {
	c, err := ln.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	if _, err := ReadGreeting(c, true); err != nil {
		return
	}
	if err := ReadUserPass(c, c, r.opts.user, r.opts.pass); err != nil {
		return
	}
	req, err := ReadRequest(c)
	if err != nil || req.CMD != cmdUDPAssociate {
		return
	}
	if r.opts.replyRep != repSuccess {
		_ = WriteResponse(c, r.opts.replyRep, netip.MustParseAddrPort("127.0.0.1:9"))
		return
	}
	if r.opts.bound.IsValid() {
		// Подменённый bound: data-сокета нет, клиент обязан отбраковать ответ сам.
		if err := WriteResponse(c, repSuccess, r.opts.bound); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, c)
		r.markControlClosed()
		return
	}
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return
	}
	defer pc.Close()
	r.mu.Lock()
	r.udp = pc
	r.mu.Unlock()
	bound := pc.LocalAddr().(*net.UDPAddr).AddrPort()
	bound = netip.AddrPortFrom(bound.Addr().Unmap(), bound.Port())
	if r.opts.rewrite != nil {
		bound = r.opts.rewrite(bound)
	}
	if err := WriteResponse(c, repSuccess, bound); err != nil {
		return
	}
	// Ассоциация живёт, пока открыт control: его закрытие гасит data-сокет.
	go func() {
		_, _ = io.Copy(io.Discard, c)
		r.markControlClosed()
		_ = pc.Close()
	}()
	var out *net.UDPConn
	if !r.opts.manual {
		out, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
		if err != nil {
			return
		}
		defer out.Close()
		go r.forwardReplies(out, pc)
	}
	buf := make([]byte, 65535)
	for {
		n, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		r.datagrams.Add(1)
		r.mu.Lock()
		r.client = from
		r.mu.Unlock()
		if r.opts.manual {
			continue
		}
		target, payload, frag, perr := parseUDPDatagram(buf[:n])
		if perr != nil || frag != 0 {
			continue
		}
		_, _ = out.WriteToUDP(payload, net.UDPAddrFromAddrPort(target))
	}
}

// forwardReplies возвращает ответы получателей клиенту с SOCKS5-заголовком
// реального источника.
func (r *upsRelay) forwardReplies(out, pc *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, from, err := out.ReadFromUDP(buf)
		if err != nil {
			return
		}
		r.mu.Lock()
		client := r.client
		r.mu.Unlock()
		if client == nil {
			continue
		}
		ap := from.AddrPort()
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		_, _ = pc.WriteToUDP(append(buildUDPResponseHeader(ap), buf[:n]...), client)
	}
}

// sendToClient шлёт клиенту готовую SOCKS5-датаграмму с data-сокета релея.
func (r *upsRelay) sendToClient(dg []byte) error {
	r.mu.Lock()
	pc, client := r.udp, r.client
	r.mu.Unlock()
	if pc == nil || client == nil {
		return errors.New("upsRelay: клиент ещё не слал датаграмм")
	}
	_, err := pc.WriteToUDP(dg, client)
	return err
}

func (r *upsRelay) boundAddr(t *testing.T) netip.AddrPort {
	t.Helper()
	r.mu.Lock()
	pc := r.udp
	r.mu.Unlock()
	if pc == nil {
		t.Fatal("upsRelay: data-сокет не создан")
	}
	ap := pc.LocalAddr().(*net.UDPAddr).AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func (r *upsRelay) waitControlClosed(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-r.controlClosed:
	case <-time.After(d):
		t.Fatal("сервер не увидел закрытие control-соединения")
	}
}

func waitUPSCond(t *testing.T, check func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("таймаут ожидания: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// upsDatagram собирает SOCKS5 UDP-датаграмму с произвольным источником.
func upsDatagram(src netip.AddrPort, frag byte, payload []byte) []byte {
	hdr := buildUDPResponseHeader(netip.AddrPortFrom(src.Addr().Unmap(), src.Port()))
	hdr[2] = frag
	return append(hdr, payload...)
}

// upsEcho — простой UDP-эхо на 127.0.0.1:0.
func upsEcho(t *testing.T) netip.AddrPort {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		b := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFromUDP(b)
			if err != nil {
				return
			}
			_, _ = conn.WriteToUDP(b[:n], from)
		}
	}()
	ap := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// TestDialUpstreamUDPProbeRoundTrip — udpresponder.Probe через настоящий
// SOCKS5 UDP ASSOCIATE релей: 30 пакетов туда-обратно, датаграммы реально
// прошли через релей и ответчик.
func TestDialUpstreamUDPProbeRoundTrip(t *testing.T) {
	relay := startUPSRelay(t, upsRelayOpts{})
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	resp := udpresponder.NewResponder(conn, udpresponder.Policy{})
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = resp.Serve(serveCtx) }()
	t.Cleanup(func() {
		serveCancel()
		_ = conn.Close()
		<-serveDone
	})
	ap := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	target := netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cfg := udpresponder.DefaultClientConfig()
	obs := udpresponder.Probe(ctx, func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "udp" {
			return nil, fmt.Errorf("проба запросила сеть %q", network)
		}
		tgt, err := netip.ParseAddrPort(addr)
		if err != nil {
			return nil, err
		}
		return DialUpstreamUDP(ctx, nil, up, tgt)
	}, target.String(), cfg)

	if obs.Err != "" {
		t.Fatalf("проба через релей: Err=%q", obs.Err)
	}
	if obs.Sent != cfg.Packets {
		t.Fatalf("Sent = %d, хотим %d", obs.Sent, cfg.Packets)
	}
	if obs.Pairs < cfg.MinPairs {
		t.Fatalf("Pairs = %d, хотим >= %d", obs.Pairs, cfg.MinPairs)
	}
	if !obs.RTTMS.Valid || !obs.JitterMS.Valid || !obs.Loss.Valid {
		t.Fatalf("невалидные метрики: RTT=%+v Jitter=%+v Loss=%+v", obs.RTTMS, obs.JitterMS, obs.Loss)
	}
	if obs.RTTMS.Value < 0 || obs.JitterMS.Value < 0 || obs.Loss.Value < 0 || obs.Loss.Value > 1 {
		t.Fatalf("метрики вне диапазона: %+v", obs)
	}
	if relay.datagrams.Load() <= 0 {
		t.Fatal("релей не получил ни одной датаграммы")
	}
	if st := resp.Stats(); st.Received == 0 {
		t.Fatal("ответчик не получил ни одного запроса")
	}
}

// TestDialUpstreamUDPErrors — отказы на этапе ASSOCIATE: неверный пароль,
// rep != 0 (с кодом в тексте), bound не на loopback, bound с портом 0.
func TestDialUpstreamUDPErrors(t *testing.T) {
	target := netip.MustParseAddrPort("127.0.0.1:5353")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t.Run("неверный пароль", func(t *testing.T) {
		relay := startUPSRelay(t, upsRelayOpts{pass: "right"})
		up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "wrong"}
		conn, err := DialUpstreamUDP(ctx, nil, up, target)
		if err == nil {
			conn.Close()
			t.Fatal("ожидалась ошибка аутентификации")
		}
		if !strings.Contains(err.Error(), "аутентификации") {
			t.Fatalf("неожиданная ошибка: %v", err)
		}
	})

	t.Run("rep!=0", func(t *testing.T) {
		relay := startUPSRelay(t, upsRelayOpts{replyRep: repCommandNotSupported})
		up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
		conn, err := DialUpstreamUDP(ctx, nil, up, target)
		if err == nil {
			conn.Close()
			t.Fatal("ожидалась ошибка с кодом отказа")
		}
		if !strings.Contains(err.Error(), "rep=7") {
			t.Fatalf("в ошибке нет кода rep=7: %v", err)
		}
	})

	t.Run("bound не loopback", func(t *testing.T) {
		relay := startUPSRelay(t, upsRelayOpts{bound: netip.MustParseAddrPort("192.0.2.1:1080")})
		up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
		conn, err := DialUpstreamUDP(ctx, nil, up, target)
		if err == nil {
			conn.Close()
			t.Fatal("ожидалась ошибка для не-loopback bound")
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("в ошибке нет упоминания loopback: %v", err)
		}
		relay.waitControlClosed(t, 2*time.Second)
	})

	t.Run("bound порт 0", func(t *testing.T) {
		relay := startUPSRelay(t, upsRelayOpts{bound: netip.MustParseAddrPort("127.0.0.1:0")})
		up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
		conn, err := DialUpstreamUDP(ctx, nil, up, target)
		if err == nil {
			conn.Close()
			t.Fatal("ожидалась ошибка для bound с портом 0")
		}
		if !strings.Contains(err.Error(), "порт 0") {
			t.Fatalf("неожиданная ошибка: %v", err)
		}
		relay.waitControlClosed(t, 2*time.Second)
	})

	t.Run("недопустимая цель", func(t *testing.T) {
		up := UpstreamConfig{Tag: "direct", Addr: "127.0.0.1:1", Username: "relay", Password: "secret"}
		if _, err := DialUpstreamUDP(ctx, nil, up, netip.AddrPort{}); err == nil {
			t.Fatal("ожидалась ошибка для нулевой цели")
		}
		if _, err := DialUpstreamUDP(ctx, nil, up, netip.MustParseAddrPort("127.0.0.1:0")); err == nil {
			t.Fatal("ожидалась ошибка для порта цели 0")
		}
	})
}

// TestDialUpstreamUDPBoundNormalization — unspecified и IPv4-mapped IPv6 в
// ответе ASSOCIATE приводятся к 127.0.0.1, ассоциация работает.
func TestDialUpstreamUDPBoundNormalization(t *testing.T) {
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
			relay := startUPSRelay(t, upsRelayOpts{rewrite: tc.rewrite})
			target := upsEcho(t)
			up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
			conn, err := DialUpstreamUDP(context.Background(), nil, up, target)
			if err != nil {
				t.Fatalf("bound %s должен нормализоваться: %v", tc.name, err)
			}
			defer conn.Close()
			if _, err := conn.Write([]byte("norm")); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 32)
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("ответ через релей: %v", err)
			}
			if string(buf[:n]) != "norm" {
				t.Fatalf("получено %q, хотим %q", buf[:n], "norm")
			}
		})
	}
}

// TestDialUpstreamUDPFiltersSource — Read отбрасывает датаграммы не от target
// (другой порт, другой адрес), с FRAG != 0, и возвращает только правильную;
// большой ответ усекается без ошибки.
func TestDialUpstreamUDPFiltersSource(t *testing.T) {
	relay := startUPSRelay(t, upsRelayOpts{manual: true})
	up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
	target := netip.MustParseAddrPort("192.0.2.10:5000")
	conn, err := DialUpstreamUDP(context.Background(), nil, up, target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	la, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || la == nil || la.IP == nil || !la.IP.IsLoopback() || la.Port == 0 {
		t.Fatalf("LocalAddr = %v, хотим loopback UDP с портом", conn.LocalAddr())
	}
	ra, ok := conn.RemoteAddr().(*net.UDPAddr)
	if !ok || ra == nil || ra.Port != int(relay.boundAddr(t).Port()) {
		t.Fatalf("RemoteAddr = %v, хотим bound релея %s", conn.RemoteAddr(), relay.boundAddr(t))
	}
	if _, err := conn.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	waitUPSCond(t, func() bool { return relay.datagrams.Load() > 0 }, "первая датаграмма на релее")

	// Чужие датаграммы: другой порт, другой адрес, ненулевой FRAG.
	otherPort := netip.AddrPortFrom(target.Addr(), target.Port()+1)
	otherAddr := netip.MustParseAddrPort("192.0.2.11:5000")
	for _, dg := range [][]byte{
		upsDatagram(otherPort, 0, []byte("wrong-port")),
		upsDatagram(otherAddr, 0, []byte("wrong-ip")),
		upsDatagram(target, 1, []byte("frag")),
	} {
		if err := relay.sendToClient(dg); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buf := make([]byte, 64)
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("чужая датаграмма принята: %q", buf[:n])
	} else {
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("ожидался таймаут после отброшенных датаграмм, получено %v", err)
		}
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	want := []byte("right-answer")
	if err := relay.sendToClient(upsDatagram(target, 0, want)); err != nil {
		t.Fatal(err)
	}
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("правильная датаграмма не прочитана: %v", err)
	}
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("получено %q, хотим %q", buf[:n], want)
	}

	// Усечение: датаграмма больше буфера читателя.
	big := bytes.Repeat([]byte("x"), 40)
	if err := relay.sendToClient(upsDatagram(target, 0, big)); err != nil {
		t.Fatal(err)
	}
	small := make([]byte, 8)
	n, err = conn.Read(small)
	if err != nil {
		t.Fatalf("усечённое чтение: %v", err)
	}
	if n != len(small) || !bytes.Equal(small, big[:len(small)]) {
		t.Fatalf("усечение: n=%d data=%q", n, small)
	}
}

// TestDialUpstreamUDPClose — Close закрывает data и control, идемпотентен;
// после Close Read/Write возвращают net.ErrClosed, сервер видит обрыв control.
func TestDialUpstreamUDPClose(t *testing.T) {
	relay := startUPSRelay(t, upsRelayOpts{manual: true})
	up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
	conn, err := DialUpstreamUDP(context.Background(), nil, up, netip.MustParseAddrPort("127.0.0.1:9"))
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("первый Close: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("повторный Close: %v", err)
	}
	relay.waitControlClosed(t, 2*time.Second)
	if _, err := conn.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write после Close: %v", err)
	}
	if _, err := conn.Read(make([]byte, 8)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read после Close: %v", err)
	}
}

// TestDialUpstreamUDPWriteLimit — датаграмма сверх предела (65507 минус
// заголовок) отклоняется ошибкой, граничная — уходит целиком.
func TestDialUpstreamUDPWriteLimit(t *testing.T) {
	relay := startUPSRelay(t, upsRelayOpts{manual: true})
	up := UpstreamConfig{Tag: "direct", Addr: relay.addr, Username: "relay", Password: "secret"}
	target := netip.MustParseAddrPort("192.0.2.10:5000")
	conn, err := DialUpstreamUDP(context.Background(), nil, up, target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	limit := maxSOCKSUDPDatagram - len(buildUDPResponseHeader(target))
	if n, err := conn.Write(make([]byte, limit+1)); err == nil {
		t.Fatalf("датаграмма сверх предела принята: n=%d", n)
	}
	if n, err := conn.Write(make([]byte, limit)); err != nil || n != limit {
		t.Fatalf("граничная датаграмма: n=%d err=%v", n, err)
	}
	waitUPSCond(t, func() bool { return relay.datagrams.Load() == 1 }, "граничная датаграмма на релее")
}
