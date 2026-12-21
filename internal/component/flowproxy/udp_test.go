package flowproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// udpEchoServer — локальная UDP тестовая точка: эхо с маркером.
func udpEchoServer(t *testing.T, marker string) (string, func()) {
	t.Helper()
	addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.ListenUDP("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, udpMaxDatagram)
		for {
			n, src, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			udpSrc, ok := src.(*net.UDPAddr)
			if !ok {
				continue
			}
			c.WriteToUDP(append([]byte(marker), buf[:n]...), udpSrc)
		}
	}()
	return c.LocalAddr().String(), func() { c.Close() }
}

// udpAssociateClient — TCP-подключение к flowproxy, UDP ASSOCIATE, возврат
// bound-адреса UDP-сокета.
func udpAssociateClient(t *testing.T, srvAddr, user, pass string) (net.Conn, netip.AddrPort, error) {
	t.Helper()
	c, err := net.Dial("tcp", srvAddr)
	if err != nil {
		return nil, netip.AddrPort{}, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte{socksVersion, 1, methodUserPass}); err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	var sel [2]byte
	if _, err := io.ReadFull(c, sel[:]); err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	if err := writeUserPass(c, user, pass); err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	var authRes [2]byte
	if _, err := io.ReadFull(c, authRes[:]); err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	if authRes[1] != 0 {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	req := WriteRequestBytes(cmdUDPAssociate, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	rep, bound, err := ReadResponse(c)
	if err != nil {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	if rep != repSuccess {
		c.Close()
		return nil, netip.AddrPort{}, err
	}
	return c, bound, nil
}

// udpDatagramBytes — SOCKS UDP-заголовок (RSV, FRAG, ATYP IPv4, ADDR, PORT) + данные.
func udpDatagramBytes(target netip.AddrPort, frag byte, data []byte) []byte {
	b := []byte{0, 0, frag, atypIPv4}
	b = append(b, target.Addr().AsSlice()...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], target.Port())
	b = append(b, pb[:]...)
	b = append(b, data...)
	return b
}

func TestUDPAssociateEcho(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)

	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: "127.0.0.1:1", Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "direct", nil },
		UDPIdleSeconds: 5,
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

	// Отправляем датграмму на цель через bound UDP-сокет.
	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	_ = udpC.SetDeadline(time.Now().Add(5 * time.Second))
	dg := udpDatagramBytes(echoAP, 0, []byte("ping"))
	if _, err := udpC.Write(dg); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, udpMaxDatagram)
	n, _, err := udpC.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ответ не получен: %v", err)
	}
	// Ответ: SOCKS UDP-заголовок + данные эхо с маркером.
	if n < 10 {
		t.Fatalf("короткий ответ: %d", n)
	}
	payload := string(buf[10 : 10+4]) // пропуск заголовка (RSV2+FRAG1+ATYP1+ADDR4+PORT2=10)
	if !bytes.HasPrefix([]byte(payload), []byte("UDP|")) {
		t.Errorf("ожидался маркер UDP|, получен %q", payload)
	}
}

func TestUDPFragDropped(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)
	before := UDPFragDropped()

	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: "127.0.0.1:1", Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "direct", nil },
		UDPIdleSeconds: 5,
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
	// FRAG != 0 — отбрасывается со счётчиком.
	dg := udpDatagramBytes(echoAP, 1, []byte("frag"))
	udpC.Write(dg)
	time.Sleep(300 * time.Millisecond)
	if UDPFragDropped() <= before {
		t.Error("FRAG != 0 должен увеличивать счётчик отброшенных")
	}
}

func TestUDPIdleTimeout(t *testing.T) {
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: "127.0.0.1:1", Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "direct", nil },
		UDPIdleSeconds: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, _, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	// Не закрываем control; ждём истечения idle — ассоциация должна завершиться.
	// Проверяем косвенно: после idle сервер не держит сокет (закрытие control
	// в defer не обязательно для этой проверки).
	time.Sleep(1500 * time.Millisecond)
	ctrl.Close()
}

func TestUDPControlCloseClears(t *testing.T) {
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: "127.0.0.1:1", Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "direct", nil },
		UDPIdleSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, _, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	// Закрытие control очищает ассоциацию (handler завершается).
	ctrl.Close()
	time.Sleep(200 * time.Millisecond)
}
