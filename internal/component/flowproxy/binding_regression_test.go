package flowproxy

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestUDPClosesEveryDestinationBinding(t *testing.T) {
	ids := make(chan uint64, 4)
	closed := make(chan uint64, 8)
	s, e := NewServer(ServerOptions{ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 3, Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: newFwdRelay(t).addr, Username: "u", Password: "p"}}, Decide: func(r Request) RouteDecision {
		ids <- r.FlowID
		return RouteDecision{Primary: "direct", Allowed: []string{"direct"}}
	}, OnEvent: func(e Event) {
		if e.Type == EventFlowClose {
			closed <- e.FlowID
		}
	}})
	if e != nil {
		t.Fatal(e)
	}
	addr, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctrl, b, err := udpAssociateClient(t, addr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(b))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 2; i++ {
		d, end := udpEchoServer(t, "ok")
		defer end()
		if _, err := c.Write(udpDatagramBytes(netip.MustParseAddrPort(d), 0, []byte("x"))); err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(time.Second))
		if _, e := c.Read(make([]byte, 128)); e != nil {
			t.Fatal(e)
		}
	}
	pending := map[uint64]bool{}
	for range 2 {
		select {
		case id := <-ids:
			pending[id] = true
		case <-time.After(time.Second):
			t.Fatal("missing decision")
		}
	}
	if len(pending) != 2 {
		t.Fatal("duplicate binding ID")
	}
	ctrl.Close()
	deadline := time.After(1500 * time.Millisecond)
	for len(pending) > 0 {
		select {
		case id := <-closed:
			delete(pending, id)
		case <-deadline:
			t.Fatalf("missing FlowClose for %v, activeUDP=%d", pending, s.ActiveUDP())
		}
	}
}
