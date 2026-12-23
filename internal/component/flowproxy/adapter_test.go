package flowproxy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeXray — минимальный noauth-вход движка для тестов адаптера: принимает
// TCP CONNECT (реальный диал) и UDP ASSOCIATE (UDP-эхо дословных датаграмм),
// запоминает DST ASSOCIATE и сырые датаграммы.
type fakeXrayOpts struct {
	requireUserPass bool // отвечает 0xFF на noauth-приветствие
	captureRaw      bool // копировать сырые датаграммы для проверок
	silentConnect   bool // принимает CONNECT-запрос и не отвечает (зависший outbound)
}

type fakeXray struct {
	addr string
	ln   net.Listener
	opts fakeXrayOpts

	mu            sync.Mutex
	associateDsts []netip.AddrPort
	raw           [][]byte
	conns         map[net.Conn]struct{}
	closed        bool

	datagrams     atomic.Int64
	controlClosed atomic.Int64
	wg            sync.WaitGroup
}

func startFakeXray(t *testing.T, opts fakeXrayOpts) *fakeXray {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x := &fakeXray{addr: ln.Addr().String(), ln: ln, opts: opts, conns: map[net.Conn]struct{}{}}
	t.Cleanup(x.Close)
	go x.accept()
	return x
}

func (x *fakeXray) accept() {
	for {
		c, err := x.ln.Accept()
		if err != nil {
			return
		}
		x.mu.Lock()
		if x.closed {
			x.mu.Unlock()
			c.Close()
			return
		}
		x.conns[c] = struct{}{}
		x.wg.Add(1)
		x.mu.Unlock()
		go func() {
			defer x.wg.Done()
			defer func() {
				x.mu.Lock()
				delete(x.conns, c)
				x.mu.Unlock()
			}()
			x.serveConn(c)
		}()
	}
}

func (x *fakeXray) Close() {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return
	}
	x.closed = true
	conns := make([]net.Conn, 0, len(x.conns))
	for c := range x.conns {
		conns = append(conns, c)
	}
	x.mu.Unlock()
	_ = x.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	x.wg.Wait()
}

func (x *fakeXray) serveConn(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	method, err := ReadGreeting(c, x.opts.requireUserPass)
	if err != nil || method != methodNoAuth {
		return
	}
	req, err := ReadRequest(c)
	if err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	if req.CMD == cmdConnect && x.opts.silentConnect {
		// Имитация зависшего outbound: запрос принят, ответа нет до
		// закрытия control адаптером.
		_, _ = io.Copy(io.Discard, c)
		return
	}
	switch req.CMD {
	case cmdConnect:
		x.serveConnect(c, req)
	case cmdUDPAssociate:
		x.serveUDP(c, req)
	}
}

func (x *fakeXray) serveConnect(c net.Conn, req Request) {
	var target string
	if req.Domain != "" {
		target = net.JoinHostPort(req.Domain, strconv.Itoa(int(req.Addr.Port())))
	} else {
		target = net.JoinHostPort(req.Addr.Addr().String(), strconv.Itoa(int(req.Addr.Port())))
	}
	up, err := net.DialTimeout("tcp", target, 3*time.Second)
	if err != nil {
		_ = WriteResponse(c, repConnectionRefused, zeroBound())
		return
	}
	defer up.Close()
	if err := WriteResponse(c, repSuccess, zeroBound()); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, c)
		if tc, ok := up.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(c, up)
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

func (x *fakeXray) serveUDP(c net.Conn, req Request) {
	x.mu.Lock()
	x.associateDsts = append(x.associateDsts, req.Addr)
	x.mu.Unlock()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_ = WriteResponse(c, repGeneralFailure, zeroBound())
		return
	}
	bound := normalizeUDPAddrPort(pc.LocalAddr().(*net.UDPAddr).AddrPort())
	if err := WriteResponse(c, repSuccess, bound); err != nil {
		_ = pc.Close()
		return
	}
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		_, _ = io.Copy(io.Discard, c)
		x.controlClosed.Add(1)
		_ = pc.Close()
	}()
	defer func() {
		_ = c.Close()
		_ = pc.Close()
		<-watcherDone
	}()
	buf := make([]byte, udpMaxDatagram)
	for {
		n, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		x.datagrams.Add(1)
		if x.opts.captureRaw {
			cp := append([]byte(nil), buf[:n]...)
			x.mu.Lock()
			x.raw = append(x.raw, cp)
			x.mu.Unlock()
		}
		// UDP-эхо: датаграмма возвращается клиенту дословно.
		_, _ = pc.WriteToUDP(buf[:n], from)
	}
}

func (x *fakeXray) associateTargets() []netip.AddrPort {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]netip.AddrPort(nil), x.associateDsts...)
}

func (x *fakeXray) capturedRaw() [][]byte {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([][]byte, len(x.raw))
	for i := range x.raw {
		out[i] = append([]byte(nil), x.raw[i]...)
	}
	return out
}

func startTestAdapter(t *testing.T, upstream string, mutate func(*AdapterOptions)) *Adapter {
	t.Helper()
	opts := AdapterOptions{
		Upstream:        upstream,
		Idle:            30 * time.Second,
		MaxAssociations: 64,
		Logf:            func(format string, args ...any) { t.Logf(format, args...) },
	}
	if mutate != nil {
		mutate(&opts)
	}
	a, err := NewAdapter(opts)
	if err != nil {
		t.Fatalf("NewAdapter: %v", err)
	}
	go a.Serve()
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func adapterAddr(a *Adapter) string { return fmt.Sprintf("127.0.0.1:%d", a.Port()) }

func dialSOCKSNoAuth(addr string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		c.Close()
		return nil, err
	}
	var g [2]byte
	if _, err := io.ReadFull(c, g[:]); err != nil {
		c.Close()
		return nil, err
	}
	if g != [2]byte{5, 0} {
		c.Close()
		return nil, fmt.Errorf("greeting=%v", g)
	}
	return c, nil
}

func socksRequest(c net.Conn, wire []byte) (byte, netip.AddrPort, error) {
	if _, err := c.Write(wire); err != nil {
		return 0, netip.AddrPort{}, err
	}
	rep, bound, err := ReadResponse(c)
	if err != nil {
		return 0, netip.AddrPort{}, err
	}
	_ = c.SetDeadline(time.Time{})
	return rep, bound, nil
}

func dialAssociate(serverAddr string, dst netip.AddrPort) (net.Conn, *net.UDPConn, error) {
	ctrl, err := dialSOCKSNoAuth(serverAddr)
	if err != nil {
		return nil, nil, err
	}
	rep, bound, err := socksRequest(ctrl, WriteRequestBytes(cmdUDPAssociate, dst))
	if err != nil {
		ctrl.Close()
		return nil, nil, err
	}
	if rep != repSuccess {
		ctrl.Close()
		return nil, nil, fmt.Errorf("ASSOCIATE rep=%d", rep)
	}
	if bound.Port() == 0 || !bound.Addr().IsLoopback() {
		ctrl.Close()
		return nil, nil, fmt.Errorf("ASSOCIATE bound=%s", bound)
	}
	udp, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		ctrl.Close()
		return nil, nil, err
	}
	return ctrl, udp, nil
}

func openTestAssociate(t *testing.T, serverAddr string, dst netip.AddrPort) (net.Conn, *net.UDPConn, netip.AddrPort) {
	t.Helper()
	ctrl, udp, err := dialAssociate(serverAddr, dst)
	if err != nil {
		t.Fatalf("dialAssociate: %v", err)
	}
	bound := udp.RemoteAddr().(*net.UDPAddr).AddrPort()
	t.Cleanup(func() {
		udp.Close()
		ctrl.Close()
	})
	return ctrl, udp, bound
}

func udpDatagramIPv4(addr string, port uint16, payload []byte) []byte {
	ap := netip.AddrPortFrom(netip.MustParseAddr(addr), port)
	return append(buildUDPResponseHeader(ap), payload...)
}

func udpDatagramIPv6(addr string, port uint16, payload []byte) []byte {
	ap := netip.AddrPortFrom(netip.MustParseAddr(addr), port)
	return append(buildUDPResponseHeader(ap), payload...)
}

func udpDatagramDomain(domain string, port uint16, payload []byte) []byte {
	b := []byte{0, 0, 0, atypDomain, byte(len(domain))}
	b = append(b, domain...)
	b = binary.BigEndian.AppendUint16(b, port)
	return append(b, payload...)
}

func udpExchange(t *testing.T, udp *net.UDPConn, dg []byte, want []byte) {
	t.Helper()
	if _, err := udp.Write(dg); err != nil {
		t.Fatalf("udp.Write: %v", err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, udpMaxDatagram)
	n, err := udp.Read(buf)
	if err != nil {
		t.Fatalf("udp.Read: %v", err)
	}
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("ответ %q, хотим %q", buf[:n], want)
	}
	_ = udp.SetReadDeadline(time.Time{})
}

func waitAdapterCond(t *testing.T, a *Adapter, what string, check func(AdapterStats) bool) AdapterStats {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := a.Stats()
		if check(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("таймаут ожидания: %s (stats=%+v)", what, st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startTCPEcho(t *testing.T) netip.AddrPort {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	ap := ln.Addr().(*net.TCPAddr).AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func TestAdapterConnectEcho(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{})
	a := startTestAdapter(t, x.addr, nil)
	echo := startTCPEcho(t)

	for _, tc := range []struct {
		name string
		req  []byte
	}{
		{"ipv4", WriteRequestBytes(cmdConnect, echo)},
		{"domain", mustDomainRequest(t, "127.0.0.1", echo.Port())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := dialSOCKSNoAuth(adapterAddr(a))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			rep, _, err := socksRequest(c, tc.req)
			if err != nil {
				t.Fatalf("CONNECT: %v", err)
			}
			if rep != repSuccess {
				t.Fatalf("CONNECT rep=%d", rep)
			}
			want := []byte("hello-" + tc.name)
			if _, err := c.Write(want); err != nil {
				t.Fatal(err)
			}
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 64)
			n, err := io.ReadFull(c, buf[:len(want)])
			if err != nil {
				t.Fatalf("read echo: %v", err)
			}
			if !bytes.Equal(buf[:n], want) {
				t.Fatalf("echo = %q, хотим %q", buf[:n], want)
			}
		})
	}
}

func mustDomainRequest(t *testing.T, domain string, port uint16) []byte {
	t.Helper()
	wire, err := WriteRequestDomainBytes(cmdConnect, domain, port)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// TestAdapterConnectUpstreamTimeout — Xray принял CONNECT-запрос и молчит
// (зависший outbound): адаптер обязан оборвать ожидание по HandshakeTimeout
// на up-соединении и вернуть repGeneralFailure, а не висеть.
func TestAdapterConnectUpstreamTimeout(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{silentConnect: true})
	a := startTestAdapter(t, x.addr, func(o *AdapterOptions) { o.HandshakeTimeout = 150 * time.Millisecond })
	c, err := dialSOCKSNoAuth(adapterAddr(a))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	rep, _, err := socksRequest(c, WriteRequestBytes(cmdConnect, netip.MustParseAddrPort("127.0.0.1:9")))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ReadResponse после таймаута: %v", err)
	}
	if rep != repGeneralFailure {
		t.Fatalf("CONNECT rep=%d, хотим %d", rep, repGeneralFailure)
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("CONNECT завершился за %s, хотим около 150 мс", elapsed)
	}
}

func TestAdapterHandshakeFailures(t *testing.T) {
	t.Run("нет noauth — 0xFF и закрытие", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		a := startTestAdapter(t, x.addr, nil)
		c, err := net.DialTimeout("tcp4", adapterAddr(a), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write([]byte{5, 1, methodUserPass}); err != nil {
			t.Fatal(err)
		}
		var g [2]byte
		if _, err := io.ReadFull(c, g[:]); err != nil {
			t.Fatal(err)
		}
		if g != [2]byte{5, methodNoAccept} {
			t.Fatalf("выбранный метод = %v, хотим 5 ff", g)
		}
		var one [1]byte
		if _, err := c.Read(one[:]); err == nil {
			t.Fatal("соединение не закрыто после отказа метода")
		}
	})

	t.Run("BIND отвергнут", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		a := startTestAdapter(t, x.addr, nil)
		c, err := dialSOCKSNoAuth(adapterAddr(a))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write(WriteRequestBytes(cmdBind, netip.MustParseAddrPort("127.0.0.1:9"))); err != nil {
			t.Fatal(err)
		}
		var buf [16]byte
		if _, err := c.Read(buf[:]); err == nil {
			t.Fatal("BIND не был отвергнут")
		}
	})

	t.Run("вход требует пароль — repGeneralFailure", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{requireUserPass: true})
		a := startTestAdapter(t, x.addr, nil)
		c, err := dialSOCKSNoAuth(adapterAddr(a))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		rep, _, err := socksRequest(c, WriteRequestBytes(cmdConnect, netip.MustParseAddrPort("127.0.0.1:9")))
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if rep != repGeneralFailure {
			t.Fatalf("CONNECT rep=%d, хотим %d", rep, repGeneralFailure)
		}
	})

	t.Run("вход требует пароль — ASSOCIATE repGeneralFailure и Rejected", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{requireUserPass: true})
		a := startTestAdapter(t, x.addr, nil)
		c, err := dialSOCKSNoAuth(adapterAddr(a))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		rep, _, err := socksRequest(c, WriteRequestBytes(cmdUDPAssociate, netip.MustParseAddrPort("0.0.0.0:0")))
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if rep != repGeneralFailure {
			t.Fatalf("ASSOCIATE rep=%d, хотим %d", rep, repGeneralFailure)
		}
		// Associations — живой счётчик занятых ассоциаций: release() в
		// serveUDPAssociate вызывается уже после WriteResponse, поэтому клиент
		// может прочитать ответ раньше, чем счётчик вернётся к нулю.
		st := waitAdapterCond(t, a, "Associations вернулась к 0 после отказа", func(s AdapterStats) bool {
			return s.Associations == 0
		})
		if st.Rejected != 1 || st.Opened != 0 {
			t.Fatalf("stats = %+v, хотим Rejected=1 Opened=0 Associations=0", st)
		}
	})

	t.Run("вход недоступен — repGeneralFailure", func(t *testing.T) {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		dead := ln.Addr().String()
		ln.Close()
		a := startTestAdapter(t, dead, nil)
		c, err := dialSOCKSNoAuth(adapterAddr(a))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		rep, _, err := socksRequest(c, WriteRequestBytes(cmdUDPAssociate, netip.MustParseAddrPort("0.0.0.0:0")))
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if rep != repGeneralFailure {
			t.Fatalf("ASSOCIATE rep=%d, хотим %d", rep, repGeneralFailure)
		}
		if st := a.Stats(); st.Rejected != 1 {
			t.Fatalf("Rejected = %d, хотим 1", st.Rejected)
		}
	})
}

// TestAdapterUDPTargetsVerbatim — IPv4, IPv6 (ATYP=4) и доменная цель
// проходят дословно; клиентский ASSOCIATE DST (0.0.0.0:0, [2001:db8::20]:19221,
// [::]:0) не влияет на DST ассоциации к Xray — он всегда 0.0.0.0:0.
func TestAdapterUDPTargetsVerbatim(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{captureRaw: true})
	a := startTestAdapter(t, x.addr, nil)

	var sent [][]byte
	associateDsts := []netip.AddrPort{
		netip.MustParseAddrPort("0.0.0.0:0"),
		netip.MustParseAddrPort("[2001:db8::20]:19221"),
		netip.MustParseAddrPort("[::]:0"),
	}
	for i, dst := range associateDsts {
		ctrl, udp, _ := openTestAssociate(t, adapterAddr(a), dst)
		dgs := []struct {
			name string
			dg   []byte
		}{
			{"ipv4", udpDatagramIPv4("127.0.0.1", uint16(5353+i), []byte(fmt.Sprintf("v4-%d", i)))},
			{"ipv6", udpDatagramIPv6("2001:db8::20", uint16(19221+i), []byte(fmt.Sprintf("v6-%d", i)))},
			{"domain", udpDatagramDomain("echo.test", uint16(5353+i), []byte(fmt.Sprintf("dom-%d", i)))},
		}
		for _, tc := range dgs {
			if _, reason := classifySOCKS5UDP(tc.dg); reason != udpDropOK {
				t.Fatalf("%s: тестовая датаграмма невалидна: %v", tc.name, reason)
			}
			udpExchange(t, udp, tc.dg, tc.dg)
			sent = append(sent, tc.dg)
		}
		ctrl.Close()
		udp.Close()
	}

	// DST ассоциаций к Xray — всегда 0.0.0.0:0, хотя клиент просил другое.
	targets := x.associateTargets()
	if len(targets) != len(associateDsts) {
		t.Fatalf("Xray получил %d ASSOCIATE, хотим %d", len(targets), len(associateDsts))
	}
	for i, got := range targets {
		if got != netip.MustParseAddrPort("0.0.0.0:0") {
			t.Fatalf("ASSOCIATE[%d] DST к Xray = %s, хотим 0.0.0.0:0", i, got)
		}
	}

	// Сырые датаграммы на входе Xray совпадают с отправленными дословно.
	raw := x.capturedRaw()
	if len(raw) != len(sent) {
		t.Fatalf("Xray получил %d датаграмм, хотим %d", len(raw), len(sent))
	}
	for i := range sent {
		if !bytes.Equal(raw[i], sent[i]) {
			t.Fatalf("датаграмма %d искажена: %q != %q", i, raw[i], sent[i])
		}
	}
	st := waitAdapterCond(t, a, "счётчики Up/Down", func(s AdapterStats) bool {
		return s.DatagramsUp == int64(len(sent)) && s.DatagramsDown == int64(len(sent))
	})
	if st.FragDropped+st.MalformedDropped+st.OversizeDropped+st.QueueDropped != 0 {
		t.Fatalf("неожиданные дропы: %+v", st)
	}
}

func TestAdapterUDPDrops(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{})
	a := startTestAdapter(t, x.addr, nil)
	ctrl, udp, bound := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))

	// Первая валидная датаграмма закрепляет адрес клиента.
	okDg := udpDatagramIPv4("127.0.0.1", 5353, []byte("pin"))
	udpExchange(t, udp, okDg, okDg)

	frag := append([]byte(nil), okDg...)
	frag[2] = 1 // FRAG != 0
	short := []byte{0, 0, 0, 1, 127}
	badRSV := append([]byte(nil), okDg...)
	badRSV[0] = 1
	unknownATYP := append([]byte(nil), okDg...)
	unknownATYP[3] = 0x05
	portZero := udpDatagramIPv4("127.0.0.1", 0, []byte("zero"))
	emptyDomain := udpDatagramDomain("", 5353, []byte("empty"))
	truncatedDomain := []byte{0, 0, 0, atypDomain, 5, 'a', 'b'}
	bad := [][]byte{frag, short, badRSV, unknownATYP, portZero, emptyDomain, truncatedDomain}
	for _, dg := range bad {
		if _, err := udp.Write(dg); err != nil {
			t.Fatalf("udp.Write(битая): %v", err)
		}
	}

	// После всех отброшенных доходит только последняя валидная.
	final := udpDatagramIPv4("127.0.0.1", 5354, []byte("final"))
	udpExchange(t, udp, final, final)

	waitAdapterCond(t, a, "счётчики дропов и Up/Down", func(s AdapterStats) bool {
		return s.FragDropped == 1 && s.MalformedDropped == int64(len(bad)-1) &&
			s.DatagramsUp == 2 && s.DatagramsDown == 2
	})
	if got := x.datagrams.Load(); got != 2 {
		t.Fatalf("Xray получил %d датаграмм, хотим 2", got)
	}

	// Чужой источник на клиентский UDP-сокет адаптера отбрасывается.
	foreign, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	foreignDg := udpDatagramIPv4("127.0.0.1", 5355, []byte("foreign"))
	if _, err := foreign.Write(foreignDg); err != nil {
		t.Fatal(err)
	}
	afterForeign := udpDatagramIPv4("127.0.0.1", 5356, []byte("after-foreign"))
	udpExchange(t, udp, afterForeign, afterForeign)
	if got := x.datagrams.Load(); got != 3 {
		t.Fatalf("чужая датаграмма дошла до Xray: всего %d, хотим 3", got)
	}
	waitAdapterCond(t, a, "счётчик Up после чужого источника", func(s AdapterStats) bool {
		return s.DatagramsUp == 3 && s.DatagramsDown == 3
	})
	ctrl.Close()

	// Oversize (> 65507) проверяется классификатором: один UDP-пакет IPv4
	// столько не несёт, но ветка обязана отбрасывать без паники.
	big := make([]byte, maxSOCKSUDPDatagram)
	copy(big, udpDatagramIPv4("127.0.0.1", 5353, nil))
	if _, reason := classifySOCKS5UDP(big); reason != udpDropOK {
		t.Fatalf("граничная датаграмма %d байт отклонена: %v", len(big), reason)
	}
	if _, reason := classifySOCKS5UDP(append(big, 1)); reason != udpDropOversize {
		t.Fatalf("датаграмма %d байт не распознана как oversize: %v", len(big)+1, reason)
	}
}

func TestAdapterControlCloseAndIdle(t *testing.T) {
	t.Run("закрытие control", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		a := startTestAdapter(t, x.addr, nil)
		ctrl, udp, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
		dg := udpDatagramIPv4("127.0.0.1", 5353, []byte("ctrl"))
		udpExchange(t, udp, dg, dg)
		st := a.Stats()
		if st.Associations != 1 || st.Opened != 1 {
			t.Fatalf("stats = %+v, хотим Associations=1 Opened=1", st)
		}
		ctrl.Close()
		udp.Close()
		st = waitAdapterCond(t, a, "ассоциация закрыта по control", func(s AdapterStats) bool {
			return s.Associations == 0
		})
		if st.Opened != 1 || st.IdleClosed != 0 {
			t.Fatalf("stats = %+v, хотим Opened=1 IdleClosed=0", st)
		}
		deadline := time.Now().Add(2 * time.Second)
		for x.controlClosed.Load() < 1 {
			if time.Now().After(deadline) {
				t.Fatal("Xray не увидел закрытие control-соединения ассоциации")
			}
			time.Sleep(5 * time.Millisecond)
		}
	})

	t.Run("idle", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		a := startTestAdapter(t, x.addr, func(o *AdapterOptions) { o.Idle = 100 * time.Millisecond })
		ctrl, udp, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
		defer ctrl.Close()
		defer udp.Close()
		dg := udpDatagramIPv4("127.0.0.1", 5353, []byte("idle"))
		udpExchange(t, udp, dg, dg)
		st := waitAdapterCond(t, a, "ассоциация закрыта по idle", func(s AdapterStats) bool {
			return s.Associations == 0 && s.IdleClosed >= 1
		})
		if st.Opened != 1 {
			t.Fatalf("stats = %+v, хотим Opened=1", st)
		}
		waitClosed := time.Now().Add(2 * time.Second)
		for x.controlClosed.Load() < 1 {
			if time.Now().After(waitClosed) {
				t.Fatal("Xray не увидел закрытие control после idle")
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

func TestAdapterMaxAssociations(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{})
	a := startTestAdapter(t, x.addr, func(o *AdapterOptions) { o.MaxAssociations = 2 })

	ctrlA, udpA, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
	ctrlB, udpB, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
	dg := udpDatagramIPv4("127.0.0.1", 5353, []byte("max"))
	udpExchange(t, udpA, dg, dg)
	udpExchange(t, udpB, dg, dg)

	// Третья — отказ по лимиту.
	thirdCtrl, err := dialSOCKSNoAuth(adapterAddr(a))
	if err != nil {
		t.Fatal(err)
	}
	rep, _, err := socksRequest(thirdCtrl, WriteRequestBytes(cmdUDPAssociate, netip.MustParseAddrPort("0.0.0.0:0")))
	thirdCtrl.Close()
	if err != nil {
		t.Fatalf("третья ASSOCIATE: %v", err)
	}
	if rep != repGeneralFailure {
		t.Fatalf("третья ASSOCIATE rep=%d, хотим %d", rep, repGeneralFailure)
	}
	st := a.Stats()
	if st.Associations != 2 || st.Opened != 2 || st.Rejected != 1 {
		t.Fatalf("stats = %+v, хотим Associations=2 Opened=2 Rejected=1", st)
	}

	// Освободили слот — следующая пускает.
	ctrlA.Close()
	udpA.Close()
	waitAdapterCond(t, a, "слот освобождён", func(s AdapterStats) bool { return s.Associations == 1 })
	ctrlC, udpC, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
	udpExchange(t, udpC, dg, dg)
	st = a.Stats()
	if st.Associations != 2 || st.Opened != 3 || st.Rejected != 1 {
		t.Fatalf("stats = %+v, хотим Associations=2 Opened=3 Rejected=1", st)
	}
	ctrlB.Close()
	ctrlC.Close()
	udpB.Close()
	udpC.Close()
	waitAdapterCond(t, a, "все ассоциации закрыты", func(s AdapterStats) bool { return s.Associations == 0 })
}

// TestAdapterManyAssociations — 16 ассоциаций × 200 датаграмм без потерь и
// дублей; после Close адаптера горутины завершаются.
func TestAdapterManyAssociations(t *testing.T) {
	x := startFakeXray(t, fakeXrayOpts{})
	baseline := runtime.NumGoroutine()
	a := startTestAdapter(t, x.addr, func(o *AdapterOptions) { o.Idle = 30 * time.Second })

	const assocs = 16
	const perAssoc = 200
	var wg sync.WaitGroup
	errs := make(chan error, assocs)
	for id := 0; id < assocs; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctrl, udp, err := dialAssociate(adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
			if err != nil {
				errs <- fmt.Errorf("assoc %d: open: %w", id, err)
				return
			}
			defer ctrl.Close()
			defer udp.Close()
			buf := make([]byte, udpMaxDatagram)
			for i := 0; i < perAssoc; i++ {
				payload := fmt.Sprintf("a%02d-%03d", id, i)
				dg := udpDatagramIPv4("127.0.0.1", 5353, []byte(payload))
				if _, err := udp.Write(dg); err != nil {
					errs <- fmt.Errorf("assoc %d seq %d: write: %w", id, i, err)
					return
				}
				_ = udp.SetReadDeadline(time.Now().Add(5 * time.Second))
				n, err := udp.Read(buf)
				if err != nil {
					errs <- fmt.Errorf("assoc %d seq %d: read: %w", id, i, err)
					return
				}
				if !bytes.Equal(buf[:n], dg) {
					errs <- fmt.Errorf("assoc %d seq %d: получено %q, хотим %q (потеря/дубль)", id, i, buf[:n], dg)
					return
				}
			}
		}(id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	st := waitAdapterCond(t, a, "все ассоциации закрыты", func(s AdapterStats) bool { return s.Associations == 0 })
	if st.Opened != assocs || st.Rejected != 0 || st.DatagramsUp != assocs*perAssoc || st.DatagramsDown != assocs*perAssoc {
		t.Fatalf("stats = %+v, хотим Opened=%d Up/Down=%d", st, assocs, assocs*perAssoc)
	}
	if st.FragDropped+st.MalformedDropped+st.OversizeDropped+st.QueueDropped != 0 {
		t.Fatalf("неожиданные дропы: %+v", st)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline+2 {
		if time.Now().After(deadline) {
			t.Fatalf("горутины не завершились после Close: %d > baseline %d + 2", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdapterClose(t *testing.T) {
	t.Run("закрывает listener и ассоциации", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		a := startTestAdapter(t, x.addr, nil)
		ctrl1, udp1, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
		defer ctrl1.Close()
		defer udp1.Close()
		ctrl2, udp2, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
		defer ctrl2.Close()
		defer udp2.Close()
		dg := udpDatagramIPv4("127.0.0.1", 5353, []byte("close"))
		udpExchange(t, udp1, dg, dg)
		udpExchange(t, udp2, dg, dg)

		addr := adapterAddr(a)
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("повторный Close: %v", err)
		}
		if c, err := net.DialTimeout("tcp4", addr, 300*time.Millisecond); err == nil {
			c.Close()
			t.Fatal("listener всё ещё слушает после Close")
		}
		waitAdapterCond(t, a, "Close завершил ассоциации", func(s AdapterStats) bool { return s.Associations == 0 })
		_ = ctrl1.SetReadDeadline(time.Now().Add(time.Second))
		var one [1]byte
		if _, err := ctrl1.Read(one[:]); err == nil {
			t.Fatal("control клиента не закрыт после Close адаптера")
		}
	})

	t.Run("Logf получает итоговые счётчики при дропах", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		var mu sync.Mutex
		var logs []string
		a, err := NewAdapter(AdapterOptions{
			Upstream: x.addr,
			Idle:     30 * time.Second,
			Logf: func(format string, args ...any) {
				mu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		go a.Serve()
		ctrl, udp, _ := openTestAssociate(t, adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
		dg := udpDatagramIPv4("127.0.0.1", 5353, []byte("logf"))
		frag := append([]byte(nil), dg...)
		frag[2] = 1
		if _, err := udp.Write(frag); err != nil {
			t.Fatal(err)
		}
		waitAdapterCond(t, a, "FragDropped=1", func(s AdapterStats) bool { return s.FragDropped == 1 })
		ctrl.Close()
		udp.Close()
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		found := false
		for _, line := range logs {
			if strings.Contains(line, "drops") && strings.Contains(line, "frag=1") {
				found = true
			}
		}
		if !found {
			t.Fatalf("Logf не получил счётчики дропов: %v", logs)
		}
	})

	t.Run("без дропов Logf молчит", func(t *testing.T) {
		x := startFakeXray(t, fakeXrayOpts{})
		var mu sync.Mutex
		var logs []string
		a, err := NewAdapter(AdapterOptions{
			Upstream: x.addr,
			Logf: func(format string, args ...any) {
				mu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		go a.Serve()
		if err := a.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(logs) != 0 {
			t.Fatalf("Logf вызван без дропов: %v", logs)
		}
	})
}

// benchUDP — общий цикл бенчмарка: одна ассоциация, одна датаграмма туда-обратно.
func benchUDP(b *testing.B, serverAddr string) {
	b.Helper()
	ctrl, udp, err := dialAssociate(serverAddr, netip.MustParseAddrPort("0.0.0.0:0"))
	if err != nil {
		b.Fatal(err)
	}
	defer ctrl.Close()
	defer udp.Close()
	payload := bytes.Repeat([]byte("b"), 64)
	dg := udpDatagramIPv4("127.0.0.1", 5353, payload)
	buf := make([]byte, udpMaxDatagram)
	_ = udp.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := udp.Write(dg); err != nil {
		b.Fatal(err)
	}
	if _, err := udp.Read(buf); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := udp.Write(dg); err != nil {
			b.Fatal(err)
		}
		n, err := udp.Read(buf)
		if err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(buf[:n], dg) {
			b.Fatal("искажённая датаграмма")
		}
	}
	b.StopTimer()
}

func BenchmarkAdapterUDP(b *testing.B) {
	x := startFakeXrayB(b, fakeXrayOpts{})
	a, err := NewAdapter(AdapterOptions{Upstream: x.addr, Idle: time.Minute})
	if err != nil {
		b.Fatal(err)
	}
	go a.Serve()
	defer a.Close()
	benchUDP(b, adapterAddr(a))
}

func BenchmarkDirectSocksUDP(b *testing.B) {
	x := startFakeXrayB(b, fakeXrayOpts{})
	benchUDP(b, x.addr)
}

// startFakeXrayB — тот же фейковый Xray без testing.T для бенчмарков.
func startFakeXrayB(b *testing.B, opts fakeXrayOpts) *fakeXray {
	b.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	x := &fakeXray{addr: ln.Addr().String(), ln: ln, opts: opts, conns: map[net.Conn]struct{}{}}
	b.Cleanup(x.Close)
	go x.accept()
	return x
}

// TestAdapterLoad — 64 ассоциации × 2000 датаграмм: p50/p99 RTT и потери.
// Порог жёсткий только на потери (0 в loopback); p99 логируется.
func TestAdapterLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("нагрузочный тест пропущен в -short")
	}
	const assocs = 64
	const perAssoc = 2000
	x := startFakeXray(t, fakeXrayOpts{})
	a := startTestAdapter(t, x.addr, func(o *AdapterOptions) {
		o.Idle = 2 * time.Minute
		o.MaxAssociations = assocs
	})

	var wg sync.WaitGroup
	results := make([][]time.Duration, assocs)
	var lost atomic.Int64
	var bad atomic.Int64
	for id := 0; id < assocs; id++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctrl, udp, err := dialAssociate(adapterAddr(a), netip.MustParseAddrPort("0.0.0.0:0"))
			if err != nil {
				t.Errorf("assoc %d: open: %v", id, err)
				lost.Add(perAssoc)
				return
			}
			defer ctrl.Close()
			defer udp.Close()
			buf := make([]byte, udpMaxDatagram)
			rtts := make([]time.Duration, 0, perAssoc)
			payload := make([]byte, 64)
			for i := 0; i < perAssoc; i++ {
				copy(payload, fmt.Sprintf("l%03d-%05d", id, i))
				dg := udpDatagramIPv4("127.0.0.1", 5353, payload)
				start := time.Now()
				if _, err := udp.Write(dg); err != nil {
					lost.Add(int64(perAssoc - i))
					return
				}
				_ = udp.SetReadDeadline(time.Now().Add(2 * time.Second))
				n, err := udp.Read(buf)
				if err != nil {
					lost.Add(int64(perAssoc - i))
					if !errors.Is(err, net.ErrClosed) {
						t.Logf("assoc %d seq %d: %v", id, i, err)
					}
					return
				}
				if !bytes.Equal(buf[:n], dg) {
					bad.Add(1)
				}
				rtts = append(rtts, time.Since(start))
			}
			results[id] = rtts
		}(id)
	}
	wg.Wait()

	var all []time.Duration
	for _, r := range results {
		all = append(all, r...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	if len(all) == 0 {
		t.Fatal("нет измерений RTT")
	}
	pct := func(p float64) time.Duration {
		idx := int(float64(len(all)) * p)
		if idx >= len(all) {
			idx = len(all) - 1
		}
		return all[idx]
	}
	l := lost.Load()
	t.Logf("adapter load: assocs=%d sent=%d received=%d lost=%d bad=%d p50=%s p99=%s max=%s",
		assocs, assocs*perAssoc, len(all), l, bad.Load(), pct(0.50), pct(0.99), all[len(all)-1])
	if l != 0 {
		t.Fatalf("потери в loopback-тесте: %d", l)
	}
	if bad.Load() != 0 {
		t.Fatalf("искажённых датаграмм: %d", bad.Load())
	}
	st := waitAdapterCond(t, a, "все ассоциации закрыты и счётчики полны", func(s AdapterStats) bool {
		return s.Associations == 0 && s.DatagramsUp == assocs*perAssoc && s.DatagramsDown == assocs*perAssoc
	})
	if st.Opened != assocs || st.Rejected != 0 || st.QueueDropped != 0 {
		t.Fatalf("stats = %+v, хотим Opened=%d Rejected=0 QueueDropped=0", st, assocs)
	}
}
