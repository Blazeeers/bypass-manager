//go:build integration && components

package integration

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

// TestUDP6DirectLab — изолированный стенд этапа 5 (без TUN): реальный Xray
// 26.11.9 из BM_COMPONENTS, socks-inbound noauth udp:true на 127.0.0.1,
// outbounds direct(freedom) и block(blackhole), routing: [::1]→direct,
// 2001:db8::22→block. Клиент SOCKS5 → адаптер с ASSOCIATE DST [::1]:<echo>
// (как sing-box в TUN-режиме) и датаграммой ATYP=4 на [::1]:<echo>; ждём
// ответ через адаптер → Xray (DST 0.0.0.0:0) → freedom → echo. Гейт
// BM_UDP6_LAB=1, чтобы не бежал в обычных прогонах.
func TestUDP6DirectLab(t *testing.T) {
	if os.Getenv("BM_UDP6_LAB") != "1" {
		t.Skip("requires BM_UDP6_LAB=1 and real Xray in BM_COMPONENTS")
	}
	base := os.Getenv("BM_COMPONENTS")
	if !filepath.IsAbs(base) {
		t.Fatal("BM_COMPONENTS must be an absolute path")
	}
	file := "xray"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if _, err := os.Stat(filepath.Join(base, file)); err != nil {
		t.Fatalf("BM_COMPONENTS missing %s: %v", file, err)
	}

	echo6, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.ParseIP("::1"), Port: 0})
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer echo6.Close()
	v6 := echo6.LocalAddr().(*net.UDPAddr).AddrPort()
	v6 = netip.AddrPortFrom(v6.Addr().WithZone(""), v6.Port())
	var echo6Count atomic.Int64
	go labEchoLoop(echo6, &echo6Count)

	echo4, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer echo4.Close()
	v4 := echo4.LocalAddr().(*net.UDPAddr).AddrPort()
	v4 = netip.AddrPortFrom(v4.Addr().Unmap(), v4.Port())
	var echo4Count atomic.Int64
	go labEchoLoop(echo4, &echo4Count)

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg := map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"listen": "127.0.0.1", "port": port, "protocol": "socks",
			"settings": map[string]any{"auth": "noauth", "udp": true},
		}},
		"outbounds": []any{
			map[string]any{"protocol": "freedom", "tag": "direct"},
			map[string]any{"protocol": "blackhole", "tag": "block"},
		},
		"routing": map[string]any{
			"domainStrategy": "AsIs",
			"rules": []any{
				map[string]any{"type": "field", "ip": []string{"::1/128"}, "outboundTag": "direct"},
				map[string]any{"type": "field", "ip": []string{"2001:db8::22/128"}, "outboundTag": "block"},
			},
		},
	}
	child, err := component.Start(base, "xray", cfg)
	if err != nil {
		t.Fatalf("component.Start(xray): %v", err)
	}
	defer func() { _ = child.Stop() }()
	xrayAddr := fmt.Sprintf("127.0.0.1:%d", port)
	labWaitTCP(t, xrayAddr, 8*time.Second)

	adapter, err := flowproxy.NewAdapter(flowproxy.AdapterOptions{
		Upstream:        xrayAddr,
		Idle:            30 * time.Second,
		MaxAssociations: 8,
		Logf:            t.Logf,
	})
	if err != nil {
		t.Fatalf("NewAdapter: %v", err)
	}
	go adapter.Serve()
	defer func() { _ = adapter.Close() }()
	adapterAddr := fmt.Sprintf("127.0.0.1:%d", adapter.Port())

	// Клиент как sing-box в TUN-режиме: ASSOCIATE DST — адрес назначения
	// [::1]:<echo>, а не 0.0.0.0:0.
	ctrl, udp := labAssociate(t, adapterAddr, v6)
	defer ctrl.Close()
	defer udp.Close()

	// 1. [::1] датаграммой ATYP=4: ответ доходит, эхо получило ровно 1 запись.
	if _, err := udp.Write(labDatagram(v6, []byte("lab-v6"))); err != nil {
		t.Fatal(err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 2048)
	n, err := udp.Read(buf)
	if err != nil {
		t.Fatalf("IPv6 UDP через адаптер: %v", err)
	}
	payload, err := labPayload(buf[:n])
	if err != nil {
		t.Fatalf("ответ IPv6: %v", err)
	}
	if string(payload) != "lab-v6" {
		t.Fatalf("IPv6 payload = %q, хотим lab-v6", payload)
	}
	if got := echo6Count.Load(); got != 1 {
		t.Fatalf("эхо ::1 получило %d записей, хотим 1", got)
	}
	t.Logf("IPv6 direct ok: echo=%s payload=%q echo_records=1", v6, payload)

	// 2. [2001:db8::22] уходит в block: тишина, эхо ::1 не растёт.
	blocked := netip.AddrPortFrom(netip.MustParseAddr("2001:db8::22"), v6.Port())
	if _, err := udp.Write(labDatagram(blocked, []byte("blocked"))); err != nil {
		t.Fatal(err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	if n, err := udp.Read(buf); err == nil {
		t.Fatalf("заблокированная цель вернула %d байт", n)
	} else {
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("ожидался таймаут для заблокированной цели, получено %v", err)
		}
	}
	if got := echo6Count.Load(); got != 1 {
		t.Fatalf("эхо ::1 получило %d записей после block, хотим 1", got)
	}

	// 3. IPv4-эхо через тот же адаптер.
	_ = udp.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := udp.Write(labDatagram(v4, []byte("lab-v4"))); err != nil {
		t.Fatal(err)
	}
	n, err = udp.Read(buf)
	if err != nil {
		t.Fatalf("IPv4 UDP через адаптер: %v", err)
	}
	payload4, err := labPayload(buf[:n])
	if err != nil || string(payload4) != "lab-v4" {
		t.Fatalf("IPv4 payload = %q err=%v", payload4, err)
	}
	if got := echo4Count.Load(); got != 1 {
		t.Fatalf("IPv4-эхо получило %d записей, хотим 1", got)
	}
	t.Logf("IPv4 direct ok: echo=%s payload=%q", v4, payload4)
}

func labEchoLoop(conn *net.UDPConn, count *atomic.Int64) {
	buf := make([]byte, 65535)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		count.Add(1)
		_, _ = conn.WriteToUDP(buf[:n], from)
	}
}

func labWaitTCP(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		c, err := net.DialTimeout("tcp4", addr, 300*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Xray не начал слушать %s: %v", addr, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func labAssociate(t *testing.T, serverAddr string, dst netip.AddrPort) (net.Conn, *net.UDPConn) {
	t.Helper()
	ctrl, err := net.DialTimeout("tcp4", serverAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = ctrl.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := ctrl.Write([]byte{5, 1, 0}); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	var g [2]byte
	if _, err := io.ReadFull(ctrl, g[:]); err != nil || g != [2]byte{5, 0} {
		ctrl.Close()
		t.Fatalf("greeting: %v %v", g, err)
	}
	if _, err := ctrl.Write(flowproxy.WriteRequestBytes(3, dst)); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	rep, bound, err := flowproxy.ReadResponse(ctrl)
	if err != nil || rep != 0 || bound.Port() == 0 || !bound.Addr().IsLoopback() {
		ctrl.Close()
		t.Fatalf("ASSOCIATE: rep=%d bound=%s err=%v", rep, bound, err)
	}
	_ = ctrl.SetDeadline(time.Time{})
	udp, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	return ctrl, udp
}

// labDatagram собирает SOCKS5 UDP-датаграмму к dst (ATYP по семейству адреса).
func labDatagram(dst netip.AddrPort, payload []byte) []byte {
	var b []byte
	if dst.Addr().Is4() {
		b = append(b, 0, 0, 0, 1)
		b = append(b, dst.Addr().AsSlice()...)
	} else {
		b = append(b, 0, 0, 0, 4)
		b = append(b, dst.Addr().AsSlice()...)
	}
	b = binary.BigEndian.AppendUint16(b, dst.Port())
	return append(b, payload...)
}

// labPayload вырезает полезную нагрузку из SOCKS5 UDP-ответа (ATYP 1/4/3).
func labPayload(dg []byte) ([]byte, error) {
	if len(dg) < 4 || dg[2] != 0 {
		return nil, errors.New("короткий или фрагментированный заголовок")
	}
	rest := dg[4:]
	switch dg[3] {
	case 1:
		if len(rest) < 4+2 {
			return nil, errors.New("короткий IPv4-заголовок")
		}
		return rest[6:], nil
	case 4:
		if len(rest) < 16+2 {
			return nil, errors.New("короткий IPv6-заголовок")
		}
		return rest[18:], nil
	case 3:
		if len(rest) < 1 || len(rest) < 1+int(rest[0])+2 {
			return nil, errors.New("короткий доменный заголовок")
		}
		return rest[1+int(rest[0])+2:], nil
	}
	return nil, fmt.Errorf("неизвестный ATYP %d", dg[3])
}
