package probe

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// fakeSocks5 — мини-сервер SOCKS5 для тестов: CONNECT к запрошенной цели
// (офлайн: без внешних сетей). reject — отказ CONNECT; hang — зависание
// на приветствии (проверка таймаута).
type fakeSocks5 struct {
	ln       net.Listener
	addr     string
	reject   bool
	hang     bool
	redirect string // если задан — CONNECT уходит сюда, а не в цель запроса
}

func newFakeSocks5(t *testing.T, options ...func(*fakeSocks5)) *fakeSocks5 {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSocks5{ln: ln, addr: ln.Addr().String()}
	for _, configure := range options {
		configure(f)
	}
	go f.serve()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeSocks5) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(conn)
	}
}

func (f *fakeSocks5) handle(conn net.Conn) {
	defer conn.Close()
	if f.hang {
		select {} // зависание: клиент должен отвалиться по таймауту
	}
	buf := make([]byte, 3)
	if _, err := io.ReadFull(conn, buf); err != nil || buf[0] != 5 {
		return
	}
	conn.Write([]byte{5, 0})
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	var target string
	switch head[3] {
	case 0x01:
		b := make([]byte, 6)
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		target = net.JoinHostPort(net.IP(b[:4]).String(), strconv.Itoa(int(b[4])<<8|int(b[5])))
	case 0x03:
		n := make([]byte, 1)
		if _, err := io.ReadFull(conn, n); err != nil {
			return
		}
		domain := make([]byte, int(n[0]))
		port := make([]byte, 2)
		if _, err := io.ReadFull(conn, domain); err != nil {
			return
		}
		if _, err := io.ReadFull(conn, port); err != nil {
			return
		}
		target = net.JoinHostPort(string(domain), strconv.Itoa(int(port[0])<<8|int(port[1])))
	default:
		f.refuse(conn)
		return
	}
	if f.reject {
		f.refuse(conn)
		return
	}
	dialTarget := target
	if f.redirect != "" {
		dialTarget = f.redirect
	}
	upstream, err := net.Dial("tcp4", dialTarget)
	if err != nil {
		f.refuse(conn)
		return
	}
	defer upstream.Close()
	conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	go io.Copy(upstream, conn)
	io.Copy(conn, upstream)
}

func (f *fakeSocks5) refuse(conn net.Conn) {
	conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
}

// TestSocks5DialerConnect — диалер через мини-сервер: CONNECT к httptest.
func TestSocks5DialerConnect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	socks := newFakeSocks5(t)
	client := HTTPClient(socks.addr, 3*time.Second)
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("тело = %q", body)
	}
}

// TestCheckVPNBytes — 262144 байт → ok; 1000 байт → bad; отказ CONNECT → bad.
func TestCheckVPNBytes(t *testing.T) {
	old := vpnCheckURL
	t.Cleanup(func() { vpnCheckURL = old })
	socks := newFakeSocks5(t)

	full := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 262144))
	}))
	defer full.Close()
	vpnCheckURL = full.URL + "/__down?bytes=262144"
	res := CheckVPN(context.Background(), socks.addr, 5*time.Second)
	if res.State != "ok" {
		t.Errorf("262144 байт: State = %q (%s), хотим ok", res.State, res.Detail)
	}

	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 1000))
	}))
	defer short.Close()
	vpnCheckURL = short.URL + "/__down?bytes=262144"
	res = CheckVPN(context.Background(), socks.addr, 5*time.Second)
	if res.State != "bad" {
		t.Errorf("1000 байт: State = %q (%s), хотим bad", res.State, res.Detail)
	}

	socks = newFakeSocks5(t, func(f *fakeSocks5) { f.reject = true })
	vpnCheckURL = full.URL
	res = CheckVPN(context.Background(), socks.addr, 2*time.Second)
	if res.State != "bad" {
		t.Errorf("отказ CONNECT: State = %q (%s), хотим bad", res.State, res.Detail)
	}

	// Пустой прокси — сразу bad (VPN не работает).
	res = CheckVPN(context.Background(), "", 2*time.Second)
	if res.State != "bad" {
		t.Errorf("пустой прокси: State = %q, хотим bad", res.State)
	}
}

// TestCheckVPNHangTimeout — сервер завис на рукопожатии: проба отваливается
// по таймауту и даёт bad.
func TestCheckVPNHangTimeout(t *testing.T) {
	old := vpnCheckURL
	t.Cleanup(func() { vpnCheckURL = old })
	socks := newFakeSocks5(t, func(f *fakeSocks5) { f.hang = true })
	vpnCheckURL = "http://127.0.0.1:1/"
	start := time.Now()
	res := CheckVPN(context.Background(), socks.addr, 700*time.Millisecond)
	if res.State != "bad" {
		t.Errorf("зависание: State = %q, хотим bad", res.State)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("проба не ограничена таймаутом: %v", time.Since(start))
	}
}

// TestHTTPClientIgnoresEnvProxy — env-прокси игнорируется: запрос идёт
// напрямую (мёртвый прокси в env не мешает).
func TestHTTPClientIgnoresEnvProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("direct"))
	}))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	client := HTTPClient("", 3*time.Second)
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("env-прокси повлиял на запрос: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "direct" {
		t.Errorf("тело = %q", body)
	}
}

// TestRunUnknownItem — неизвестная проба: warn (не ok).
func TestRunUnknownItem(t *testing.T) {
	res := Run(context.Background(), Config{}, []string{"unknown"})
	if len(res) != 1 || res[0].State != "warn" {
		t.Errorf("Run = %+v", res)
	}
}
