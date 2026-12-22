//go:build linux && components

package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// Цели §3 для split-стенда: direct/VPN/запрет, IPv4 и IPv6. Правило
// выбирает mock-точка политики (локальный SOCKS-вход движка), ответчики —
// два управляемых UDP-эха с различимыми маркерами выхода.
const (
	splitTargetDirect4 = "203.0.113.40"
	splitTargetVPN4    = "203.0.113.41"
	splitTargetBlock4  = "203.0.113.42"
	splitTargetDirect6 = "2001:db8::40"
	splitTargetVPN6    = "2001:db8::41"
	splitTargetBlock6  = "2001:db8::42"
)

// splitExitResponder — управляемый UDP-ответчик выхода: маркер выхода + эхо
// полезной нагрузки, журнал номеров пакетов и счётчик попаданий.
type splitExitResponder struct {
	marker string
	conn   *net.UDPConn
	mu     sync.Mutex
	seen   map[string]int
	total  int
}

func newSplitExitResponder(t *testing.T, marker string) *splitExitResponder {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	r := &splitExitResponder{marker: marker, conn: c, seen: map[string]int{}}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, src, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			payload := string(buf[:n])
			r.mu.Lock()
			r.total++
			r.seen[payload]++
			r.mu.Unlock()
			_, _ = c.WriteToUDP([]byte(marker+payload), src)
		}
	}()
	t.Cleanup(func() { c.Close() })
	return r
}

func (r *splitExitResponder) addr() *net.UDPAddr { return r.conn.LocalAddr().(*net.UDPAddr) }

func (r *splitExitResponder) hits() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

func (r *splitExitResponder) count(payload string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[payload]
}

// splitPolicyServer — локальная точка политики split-стенда (тот же SOCKS
// вход, куда TUN-мост направляет final). TCP CONNECT сохраняет прежний
// сценарий ping/pong; UDP ASSOCIATE раскладывает датаграммы по управляемым
// ответчикам direct/VPN либо отбрасывает запрещённую цель, не передавая её
// ни одному выходу.
type splitPolicyServer struct {
	ln       net.Listener
	direct   *splitExitResponder
	vpn      *splitExitResponder
	exits    map[string]string
	mu       sync.Mutex
	blocked  map[string]int
	tcpPongs int
}

func newSplitPolicyServer(t *testing.T) *splitPolicyServer {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &splitPolicyServer{
		ln:      ln,
		direct:  newSplitExitResponder(t, "BM-LAB-DIRECT:"),
		vpn:     newSplitExitResponder(t, "BM-LAB-VPN:"),
		exits:   map[string]string{splitTargetDirect4: "direct", splitTargetVPN4: "vpn", splitTargetDirect6: "direct", splitTargetVPN6: "vpn"},
		blocked: map[string]int{},
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(c)
		}
	}()
	return s
}

func (s *splitPolicyServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *splitPolicyServer) blockedFor(target string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked[target]
}

func (s *splitPolicyServer) pongs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tcpPongs
}

func splitReadAddr(r io.Reader, atyp byte) (string, uint16, error) {
	var host string
	switch atyp {
	case 1:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(b[:]).String()
	case 4:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(b[:]).String()
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return "", 0, err
		}
		b := make([]byte, int(l[0]))
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	default:
		return "", 0, fmt.Errorf("unsupported atyp %d", atyp)
	}
	var pb [2]byte
	if _, err := io.ReadFull(r, pb[:]); err != nil {
		return "", 0, err
	}
	return host, binary.BigEndian.Uint16(pb[:]), nil
}

func splitParseUDP(b []byte) (netip.AddrPort, []byte, int, error) {
	if len(b) < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
		return netip.AddrPort{}, nil, 0, fmt.Errorf("bad socks udp header")
	}
	var addr netip.Addr
	var i int
	switch b[3] {
	case 1:
		if len(b) < 10 {
			return netip.AddrPort{}, nil, 0, fmt.Errorf("short ipv4")
		}
		a, ok := netip.AddrFromSlice(b[4:8])
		if !ok {
			return netip.AddrPort{}, nil, 0, fmt.Errorf("bad ipv4")
		}
		addr = a
		i = 8
	case 4:
		if len(b) < 22 {
			return netip.AddrPort{}, nil, 0, fmt.Errorf("short ipv6")
		}
		a, ok := netip.AddrFromSlice(b[4:20])
		if !ok {
			return netip.AddrPort{}, nil, 0, fmt.Errorf("bad ipv6")
		}
		addr = a
		i = 20
	default:
		return netip.AddrPort{}, nil, 0, fmt.Errorf("unsupported atyp %d", b[3])
	}
	port := binary.BigEndian.Uint16(b[i : i+2])
	i += 2
	return netip.AddrPortFrom(addr, port), b[i:], i, nil
}

func (s *splitPolicyServer) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	var head [2]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 5 {
		return
	}
	host, port, err := splitReadAddr(c, req[3])
	if err != nil {
		return
	}
	switch req[1] {
	case 1:
		// Прежний TCP-сценарий: CONNECT 203.0.113.8:443, ping → pong.
		if host != "203.0.113.8" || port != 443 {
			_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			return
		}
		if _, err := c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 1, 1}); err != nil {
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
			return
		}
		s.mu.Lock()
		s.tcpPongs++
		s.mu.Unlock()
		if _, err := c.Write([]byte("pong")); err != nil {
			return
		}
		_ = c.SetDeadline(time.Now().Add(500 * time.Millisecond))
		_, _ = io.Copy(io.Discard, c)
	case 3:
		s.serveUDPAssociate(c)
	default:
		_, _ = c.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
	}
}

func (s *splitPolicyServer) serveUDPAssociate(c net.Conn) {
	relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_, _ = c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer relay.Close()
	port := relay.LocalAddr().(*net.UDPAddr).Port
	reply := []byte{5, 0, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)}
	if _, err := c.Write(reply); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	go func() {
		_, _ = io.Copy(io.Discard, c)
		_ = relay.Close()
	}()
	ups := map[string]*net.UDPConn{}
	defer func() {
		for _, u := range ups {
			_ = u.Close()
		}
	}()
	buf := make([]byte, 65535)
	for {
		n, from, err := relay.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 4 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 {
			continue
		}
		target, payload, hdrLen, err := splitParseUDP(buf[:n])
		if err != nil {
			continue
		}
		key := target.Addr().String()
		exit := s.exits[key]
		if exit == "" {
			// Запрещённая цель: политика отбрасывает пакет, ни один выход его
			// не получает и ответ клиенту не отправляется.
			s.mu.Lock()
			s.blocked[key]++
			s.mu.Unlock()
			continue
		}
		resp := s.direct
		if exit == "vpn" {
			resp = s.vpn
		}
		up := ups[key]
		if up == nil {
			nu, err := net.DialUDP("udp4", nil, resp.addr())
			if err != nil {
				continue
			}
			ups[key] = nu
			up = nu
		}
		_ = up.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := up.Write(payload); err != nil {
			continue
		}
		rb := make([]byte, 65535)
		m, err := up.Read(rb)
		if err != nil {
			continue
		}
		out := append([]byte(nil), buf[:hdrLen]...)
		out = append(out, rb[:m]...)
		_, _ = relay.WriteToUDP(out, from)
	}
}

// This test must never change the runner's default network namespace.
func TestSplitIsolated(t *testing.T) {
	if os.Getenv("BM_SPLIT_NS") != "1" {
		t.Skip("requires disposable namespace")
	}
	self, e := os.Stat("/proc/self/ns/net")
	if e != nil {
		t.Fatal(e)
	}
	initNS, e := os.Stat("/proc/1/ns/net")
	if e != nil || os.SameFile(self, initNS) {
		t.Fatal("host network")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	iface, e := splitInterface(ctx)
	if e != nil || iface != "testwan" {
		t.Fatal(iface, e)
	}
	policy := newSplitPolicyServer(t)
	p := &splitPlan{name: "bypass-tun-1234", iface: iface, dir: "/usr/lib/bypass-manager"}
	stop, e := openSplitTunnel(ctx, policy.port(), p)
	if e != nil {
		t.Fatal(e)
	}
	defer stop()

	// --- TCP: прежний сценарий через мост и локальную точку политики ---
	done := make(chan error, 1)
	go func() {
		c, e := net.DialTimeout("tcp4", "203.0.113.8:443", 5*time.Second)
		if e == nil {
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			if _, e = c.Write([]byte("ping")); e == nil {
				var msg [4]byte
				_, e = io.ReadFull(c, msg[:])
				if e == nil && string(msg[:]) != "pong" {
					e = io.ErrUnexpectedEOF
				}
			}
		}
		done <- e
	}()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("TCP через split TUN не завершился")
	}
	if policy.pongs() != 1 {
		t.Fatalf("локальная точка политики не подтвердила TCP ping/pong: %d", policy.pongs())
	}

	// --- §3: UDP IPv4/IPv6 direct/VPN через обычный сокет и TUN ---
	type udpCase struct {
		name, target, marker string
		resp                 *splitExitResponder
	}
	cases := []udpCase{
		{"v4-direct", net.JoinHostPort(splitTargetDirect4, "19001"), "BM-LAB-DIRECT:", policy.direct},
		{"v4-vpn", net.JoinHostPort(splitTargetVPN4, "19002"), "BM-LAB-VPN:", policy.vpn},
		{"v6-direct", net.JoinHostPort(splitTargetDirect6, "19011"), "BM-LAB-DIRECT:", policy.direct},
		{"v6-vpn", net.JoinHostPort(splitTargetVPN6, "19012"), "BM-LAB-VPN:", policy.vpn},
	}
	for _, tc := range cases {
		network := "udp4"
		if strings.HasPrefix(tc.target, "[") {
			network = "udp6"
		}
		conn, err := net.DialTimeout(network, tc.target, 5*time.Second)
		if err != nil {
			t.Fatalf("%s: dial: %v", tc.name, err)
		}
		before := tc.resp.hits()
		buf := make([]byte, 65535)
		sent := 0
		for i := 1; i <= 5; i++ {
			payload := fmt.Sprintf("%s:%d", tc.name, i)
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write([]byte(payload)); err != nil {
				t.Fatalf("%s: запись %q: %v", tc.name, payload, err)
			}
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("%s: ответ на %q: %v", tc.name, payload, err)
			}
			want := tc.marker + payload
			if string(buf[:n]) != want {
				t.Fatalf("%s: ответ %q != %q", tc.name, buf[:n], want)
			}
			if n := tc.resp.count(payload); n != 1 {
				t.Fatalf("%s: выход увидел %q x%d (дубль/повтор)", tc.name, payload, n)
			}
			sent++
		}
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if n, err := conn.Read(buf); err == nil {
			t.Fatalf("%s: лишний ответ после серии: %q", tc.name, buf[:n])
		}
		conn.Close()
		if got := tc.resp.hits() - before; got != sent {
			t.Fatalf("%s: выход получил %d пакетов, ожидалось %d", tc.name, got, sent)
		}
		t.Logf("PASS split UDP %s: %d нумерованных пакетов через TUN, payload=точно, exit=%s, без дублей", tc.name, sent, strings.TrimSuffix(tc.marker, ":"))
	}

	// --- §3: запрет — ответа нет, ни один выход не получает пакет ---
	blockCases := []struct {
		name, target string
	}{
		{"v4-block", net.JoinHostPort(splitTargetBlock4, "19003")},
		{"v6-block", net.JoinHostPort(splitTargetBlock6, "19013")},
	}
	for _, tc := range blockCases {
		network := "udp4"
		if strings.HasPrefix(tc.target, "[") {
			network = "udp6"
		}
		conn, err := net.DialTimeout(network, tc.target, 5*time.Second)
		if err != nil {
			t.Fatalf("%s: dial: %v", tc.name, err)
		}
		dBefore, vBefore := policy.direct.hits(), policy.vpn.hits()
		buf := make([]byte, 1024)
		for i := 1; i <= 3; i++ {
			payload := fmt.Sprintf("%s:%d", tc.name, i)
			_ = conn.SetDeadline(time.Now().Add(400 * time.Millisecond))
			if _, err := conn.Write([]byte(payload)); err != nil {
				t.Fatalf("%s: запись %q: %v", tc.name, payload, err)
			}
			if n, err := conn.Read(buf); err == nil {
				t.Fatalf("%s: запрещённый пакет получил ответ %q", tc.name, buf[:n])
			}
		}
		conn.Close()
		if policy.direct.hits() != dBefore || policy.vpn.hits() != vBefore {
			t.Fatalf("%s: запрещённый пакет дошёл до выхода (direct %d->%d vpn %d->%d)",
				tc.name, dBefore, policy.direct.hits(), vBefore, policy.vpn.hits())
		}
		host, _, _ := net.SplitHostPort(tc.target)
		if n := policy.blockedFor(host); n < 3 {
			t.Fatalf("%s: точка политики увидела %d запрещённых пакетов, ожидалось 3", tc.name, n)
		}
		t.Logf("PASS split UDP %s: ответа нет, ни один выход не получил пакет, политика отбросила %d", tc.name, policy.blockedFor(host))
	}

	if e := stop(); e != nil {
		t.Fatal(e)
	}
	if _, e := net.InterfaceByName(p.name); e == nil {
		t.Fatal("TUN still present")
	}
}

// Exercise real route notifications while both uplinks remain up.
func TestUplinkIsolated(t *testing.T) {
	if os.Getenv("BM_SPLIT_NS") != "1" {
		t.Skip("requires disposable network")
	}
	self, e := os.Stat("/proc/self/ns/net")
	if e != nil {
		t.Fatal(e)
	}
	host, e := os.Stat("/proc/1/ns/net")
	if e != nil || os.SameFile(self, host) {
		t.Fatal("host network")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ip := func(args string) {
		t.Helper()
		if out, e := exec.CommandContext(ctx, "ip", strings.Fields(args)...).CombinedOutput(); e != nil {
			t.Fatal(args, string(out), e)
		}
	}
	ip("link add testwan2 type dummy")
	defer ip("link del testwan2")
	ip("addr add 198.51.100.2/24 dev testwan2")
	ip("link set testwan2 up")
	ip("-6 addr add 2001:db8:2::2/64 dev testwan2 nodad")
	info := linuxNetInfo{}
	before := info.Snapshot(ctx)
	events := info.Watch(ctx)
	time.Sleep(150 * time.Millisecond)
	change := func(v4, v6, dev string) string {
		ip("route replace default via " + v4 + " dev " + dev)
		ip("-6 route replace default via " + v6 + " dev " + dev)
		select {
		case _, ok := <-events:
			if !ok {
				t.Fatal("watcher stopped")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no route event")
		}
		iface, err := splitInterface(ctx)
		if err != nil || iface != dev {
			t.Fatal(iface, err)
		}
		return info.Snapshot(ctx).StableKey()
	}
	if change("198.51.100.1", "2001:db8:2::1", "testwan2") == before.StableKey() {
		t.Fatal("network change missed")
	}
	if change("192.0.2.1", "2001:db8::1", "testwan") != before.StableKey() {
		t.Fatal("network did not recover")
	}
}
