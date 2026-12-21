package flowproxy

import (
	"errors"

	"net"
	"net/netip"
	"testing"
	"time"
)

func TestReviewUDPDenied(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)

	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: "127.0.0.1:1", Username: "u", Password: "p"}},
		Route:          func(req Request) (string, error) { return "", errors.New("deny") },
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
	_ = udpC.SetDeadline(time.Now().Add(300 * time.Millisecond))
	dg := udpDatagramBytes(echoAP, 0, []byte("ping"))
	if _, err := udpC.Write(dg); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, udpMaxDatagram)
	if _, _, err := udpC.ReadFrom(buf); err == nil {
		t.Fatal("denied datagram received a response")
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatal(err)
	}
}

func TestReviewClose(t *testing.T) {
	target, stop := markerServer(t, "OK")
	defer stop()
	up := newFakeUpstream(t, "u", "p", target)
	s, e := NewServer(ServerOptions{ListenAddr: "127.0.0.1:0", Username: "u", Password: "p", Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: up.addr(), Username: "u", Password: "p"}}, Route: func(Request) (string, error) { return "direct", nil }})
	if e != nil {
		t.Fatal(e)
	}
	addr, e := s.Listen()
	if e != nil {
		t.Fatal(e)
	}
	c, e := socksClientDial(t, addr, "u", "p", "cdn.example", 443)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
		c.Close()
	case <-time.After(3 * time.Second):
		c.Close()
		t.Error("Close blocked on active TCP for 3s")
		<-done
	}
}
