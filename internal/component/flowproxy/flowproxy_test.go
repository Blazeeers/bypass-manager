package flowproxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// markerServer — эхо-сервер, добавляющий маркер к каждому ответу.
func markerServer(t *testing.T, marker string) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				c.Write([]byte(marker))
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					c.Write(buf[:n])
				}
			}(c)
		}
	}()
	return ln.Addr().String(), func() { ln.Close() }
}

// fakeUpstream — фиктивный SOCKS5-вход движка: аутентифицирует, принимает
// CONNECT и пересылает на target. Считает обслуженные соединения.
type fakeUpstream struct {
	ln      net.Listener
	user    string
	pass    string
	target  string
	handled atomic.Int64
	lastDst atomic.Value // string: адрес последней цели
}

func newFakeUpstream(t *testing.T, user, pass, target string) *fakeUpstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fu := &fakeUpstream{ln: ln, user: user, pass: pass, target: target}
	go fu.serve()
	return fu
}

func (fu *fakeUpstream) addr() string { return fu.ln.Addr().String() }

func (fu *fakeUpstream) serve() {
	for {
		c, err := fu.ln.Accept()
		if err != nil {
			return
		}
		go fu.handle(c)
	}
}

func (fu *fakeUpstream) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	defer c.SetDeadline(time.Time{})
	if _, err := ReadGreeting(c, true); err != nil {
		return
	}
	if err := ReadUserPass(c, c, fu.user, fu.pass); err != nil {
		return
	}
	req, err := ReadRequest(c)
	if err != nil {
		return
	}
	fu.handled.Add(1)
	fu.lastDst.Store(reqAddr(req))
	up, err := net.Dial("tcp", fu.target)
	if err != nil {
		_ = WriteResponse(c, repGeneralFailure, netipAddrPort())
		return
	}
	defer up.Close()
	_ = WriteResponse(c, repSuccess, netipAddrPort())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _ = Relay(ctx, c, up)
}

// socksClientDial — клиент: подключение к SOCKS5-серверу, аутентификация,
// CONNECT к доменной цели host:port, обмен.
func socksClientDial(t *testing.T, addr, user, pass, host string, port int) (net.Conn, error) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte{socksVersion, 1, methodUserPass}); err != nil {
		c.Close()
		return nil, err
	}
	var sel [2]byte
	if _, err := io.ReadFull(c, sel[:]); err != nil {
		c.Close()
		return nil, err
	}
	if sel[1] != methodUserPass {
		c.Close()
		return nil, fmt.Errorf("метод не принят: %02x", sel[1])
	}
	if err := writeUserPass(c, user, pass); err != nil {
		c.Close()
		return nil, err
	}
	var authRes [2]byte
	if _, err := io.ReadFull(c, authRes[:]); err != nil {
		c.Close()
		return nil, err
	}
	if authRes[1] != 0 {
		c.Close()
		return nil, fmt.Errorf("auth rep=%d", authRes[1])
	}
	req, err := WriteRequestDomainBytes(cmdConnect, host, uint16(port))
	if err != nil {
		c.Close()
		return nil, err
	}
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, err
	}
	rep, _, err := ReadResponse(c)
	if err != nil {
		c.Close()
		return nil, err
	}
	if rep != repSuccess {
		c.Close()
		return nil, fmt.Errorf("connect rep=%d", rep)
	}
	return c, nil
}

// TestFlowproxyTwoDestinationsDistinctPaths — контрольный сценарий: два
// назначения одной игры идут разными путями (разные входы, разные эхо-
// точки), реальный обмен данными.
func TestFlowproxyTwoDestinationsDistinctPaths(t *testing.T) {
	directTarget, closeDirect := markerServer(t, "DIRECT|")
	defer closeDirect()
	proxyTarget, closeProxy := markerServer(t, "PROXY|")
	defer closeProxy()

	direct := newFakeUpstream(t, "u-direct", "p-direct", directTarget)
	proxy := newFakeUpstream(t, "u-proxy", "p-proxy", proxyTarget)

	var mu sync.Mutex
	seen := map[string]string{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr(), Username: "u-direct", Password: "p-direct"},
			"proxy":  {Tag: "proxy", Addr: proxy.addr(), Username: "u-proxy", Password: "p-proxy"},
		},
		Route: func(req Request) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			tag := "direct"
			if req.Domain == "game.example" {
				tag = "proxy"
			}
			seen[req.Domain] = tag
			return tag, nil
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

	// Назначение 1 (cdn.example) → direct.
	c1, err := socksClientDial(t, addr, "svc", "secret", "cdn.example", 443)
	if err != nil {
		t.Fatalf("client1: %v", err)
	}
	defer c1.Close()
	c1.Write([]byte("ping"))
	buf := make([]byte, 64)
	n, _ := c1.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "DIRECT|") {
		t.Errorf("cdn.example: ожидался DIRECT, получен %q", string(buf[:n]))
	}

	// Назначение 2 (game.example) → proxy.
	c2, err := socksClientDial(t, addr, "svc", "secret", "game.example", 10830)
	if err != nil {
		t.Fatalf("client2: %v", err)
	}
	defer c2.Close()
	c2.Write([]byte("match"))
	n, _ = c2.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "PROXY|") {
		t.Errorf("game.example: ожидался PROXY, получен %q", string(buf[:n]))
	}

	if direct.handled.Load() != 1 || proxy.handled.Load() != 1 {
		t.Errorf("входы: direct=%d proxy=%d; ожидалось 1 и 1", direct.handled.Load(), proxy.handled.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if seen["cdn.example"] != "direct" || seen["game.example"] != "proxy" {
		t.Errorf("маршрутизация: %+v", seen)
	}
}

func TestFlowproxyAuthReject(t *testing.T) {
	target, closeTarget := markerServer(t, "X")
	defer closeTarget()
	up := newFakeUpstream(t, "u", "p", target)
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: up.addr(), Username: "u", Password: "p"}},
		Route:     func(req Request) (string, error) { return "direct", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if _, err := socksClientDial(t, addr, "svc", "wrong", "x.example", 443); err == nil {
		t.Error("ожидался отказ аутентификации")
	}
}

func TestFlowproxySocksProtocolRoundtrip(t *testing.T) {
	// Разбор запроса IPv4 и домена.
	var reqBuf bytes.Buffer
	reqBuf.Write([]byte{socksVersion, cmdConnect, 0, atypIPv4, 127, 0, 0, 1, 0x2B, 5}) // 127.0.0.1:11013
	req, err := ReadRequest(&reqBuf)
	if err != nil {
		t.Fatal(err)
	}
	if req.CMD != cmdConnect || req.Addr.Port() != 11013 || req.Domain != "" {
		t.Errorf("IPv4-запрос разобран неверно: %+v", req)
	}

	var domBuf bytes.Buffer
	domBuf.Write([]byte{socksVersion, cmdConnect, 0, atypDomain, 4, 'g', 'a', 'm', 'e', 0x2B, 5})
	req2, err := ReadRequest(&domBuf)
	if err != nil {
		t.Fatal(err)
	}
	if req2.Domain != "game" || req2.Addr.Port() != 11013 {
		t.Errorf("доменный запрос разобран неверно: %+v", req2)
	}
}

func TestFlowproxyNormalizePort(t *testing.T) {
	// Проверка сериализации доменного запроса с портом.
	b, err := WriteRequestDomainBytes(cmdConnect, "game", 10830)
	if err != nil {
		t.Fatal(err)
	}
	if b[3] != atypDomain || b[4] != 4 {
		t.Errorf("неверный заголовок домена: %v", b)
	}
	port := int(b[len(b)-2])<<8 | int(b[len(b)-1])
	if port != 10830 {
		t.Errorf("порт %d != 10830", port)
	}
}

func TestFlowproxyPinsExistingTCPAfterSwitch(t *testing.T) {
	paths := map[string]UpstreamConfig{}
	for _, tag := range []string{"direct", "proxy"} {
		addr, stop := markerServer(t, tag)
		t.Cleanup(stop)
		u := newFakeUpstream(t, "u", "p", addr)
		t.Cleanup(func() { u.ln.Close() })
		paths[tag] = UpstreamConfig{Tag: tag, Addr: u.addr(), Username: "u", Password: "p"}
	}
	var switched atomic.Bool
	srv, err := NewServer(ServerOptions{ListenAddr: "127.0.0.1:0", Username: "user", Password: "pass", Upstreams: paths, Route: func(Request) (string, error) {
		if switched.Load() {
			return "proxy", nil
		}
		return "direct", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	read := func(c net.Conn, want string) {
		t.Helper()
		b := make([]byte, len(want))
		if _, e := io.ReadFull(c, b); e != nil || string(b) != want {
			t.Fatalf("expected %q got %q %v", want, b, e)
		}
	}
	open := func(tag string) net.Conn {
		c, err := socksClientDial(t, addr, "user", "pass", "game.example", 10830)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(4 * time.Second))
		read(c, tag)
		return c
	}
	first := open("direct")
	defer first.Close()
	switched.Store(true)
	second := open("proxy")
	defer second.Close()
	for i, c := range []net.Conn{first, second, first} {
		msg := fmt.Sprintf("payload-%d", i)
		if _, err := io.WriteString(c, msg); err != nil {
			t.Fatal(err)
		}
		read(c, msg)
	}
}
