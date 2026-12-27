package flowproxy

import (
	"bytes"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestDecideUDPEmitsConnectOKBeforeFirstReply(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "UDP|")
	defer closeEcho()
	echoAP, _ := netip.ParseAddrPort(echoAddr)

	var mu sync.Mutex
	var events []Event
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 5,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
		},
		OnEvent: func(e Event) {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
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
	ctrl, bound, err := udpAssociateClient(t, addr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	if _, err := udpC.Write(udpDatagramBytes(echoAP, 0, []byte("ping"))); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, udpMaxDatagram)
	_ = udpC.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, _, err := udpC.ReadFrom(buf)
	if err != nil || n < 14 || !bytes.Contains(buf[:n], []byte("ping")) {
		t.Fatalf("udp reply = %q err=%v", buf[:n], err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hasOK, hasFirst := false, false
		for _, e := range events {
			if e.Type == EventConnectOK && e.UDP && e.Upstream == "direct" && e.FlowID != 0 {
				hasOK = true
			}
			if e.Type == EventFirstReply && e.UDP && e.FlowID != 0 {
				hasFirst = true
			}
		}
		mu.Unlock()
		if hasOK && hasFirst {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	okIdx, firstIdx := -1, -1
	for i, e := range events {
		if okIdx < 0 && e.Type == EventConnectOK && e.UDP && e.Upstream == "direct" && e.FlowID != 0 {
			okIdx = i
		}
		if firstIdx < 0 && e.Type == EventFirstReply && e.UDP && e.FlowID != 0 {
			firstIdx = i
		}
	}
	if okIdx < 0 || firstIdx < 0 || okIdx > firstIdx {
		t.Fatalf("UDP ConnectOK/FirstReply order wrong: ok=%d first=%d events=%+v", okIdx, firstIdx, events)
	}
}

func TestPOL169LocalUDPCapacitySkipCleanupRegression32(t *testing.T) {
	echoA, closeA := udpEchoServer(t, "A|")
	defer closeA()
	echoB, closeB := udpEchoServer(t, "B|")
	defer closeB()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)

	decided := make(chan Request, 8)
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 10,
		MaxUDP: 1,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: newFwdRelay(t).addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			decided <- req
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "capacity"}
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

	ctrl1, uc1 := openUDPClient(t, addr, "svc", "secret")
	if _, err := uc1.Write(udpDatagramBytes(apA, 0, []byte("a1"))); err != nil {
		t.Fatal(err)
	}
	reqA := waitDecision(t, decided)
	waitUDPEvents(t, log, 3*time.Second, "first UDP binding", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventConnectOK && e.FlowID == reqA.FlowID && e.Upstream == "direct"
		}) == 1 && srv.ActiveUDP() == 1
	})

	ctrl2, uc2 := openUDPClient(t, addr, "svc", "secret")
	defer ctrl2.Close()
	defer uc2.Close()
	if _, err := uc2.Write(udpDatagramBytes(apB, 0, []byte("b1"))); err != nil {
		t.Fatal(err)
	}
	reqB := waitDecision(t, decided)
	ev := waitUDPEvents(t, log, 3*time.Second, "capacity rejection cleanup", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool {
			return e.FlowID == reqB.FlowID && e.Type == EventFlowClose && e.EndReason == "udp_capacity"
		}) == 1
	})
	if n := countUDPEvents(ev, func(e Event) bool {
		return e.FlowID == reqB.FlowID && e.Upstream != "" &&
			(e.Type == EventConnectError || e.Type == EventConnectSkipped)
	}); n != 0 {
		t.Fatalf("capacity rejection produced %d tagged failure/skip events for flow %d", n, reqB.FlowID)
	}
	if got := countUDPEvents(ev, func(e Event) bool {
		return e.FlowID == reqB.FlowID && e.Type == EventConnectSkipped && e.Upstream == ""
	}); got != 1 {
		t.Fatalf("capacity skip events=%d want 1 untagged skip", got)
	}
	if srv.ActiveUDP() != 1 {
		t.Fatalf("capacity rejection leaked association count=%d want 1", srv.ActiveUDP())
	}

	// Free capacity in the first association; the same second association must
	// retry immediately without a poisoned per-destination cooldown.
	ctrl1.Close()
	uc1.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && srv.ActiveUDP() != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.ActiveUDP() != 0 {
		t.Fatalf("capacity not released: activeUDP=%d", srv.ActiveUDP())
	}
	if _, err := uc2.Write(udpDatagramBytes(apB, 0, []byte("b2"))); err != nil {
		t.Fatal(err)
	}
	reqB2 := waitDecision(t, decided)
	waitUDPEvents(t, log, 3*time.Second, "retry after capacity freed", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventConnectOK && e.FlowID == reqB2.FlowID && e.Upstream == "direct"
		}) == 1 && srv.ActiveUDP() == 1
	})
}
