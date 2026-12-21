package flowproxy

import (
	"bytes"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Фаза 1: две UDP-цели в одной ассоциации. Первая работает через прямой
// путь; у второй первый путь недоступен — подтверждённый отказ, новая
// попытка приложения уходит на разрешённую альтернативу. Пакеты не
// повторяются, маршрут первой цели не меняется.
func TestUDPPerDestinationFailoverNoReplay(t *testing.T) {
	echo1Addr, close1 := udpEchoServer(t, "ONE|")
	defer close1()
	echo2Addr, close2 := udpEchoServer(t, "TWO|")
	defer close2()
	ap1, _ := netip.ParseAddrPort(echo1Addr)
	ap2, _ := netip.ParseAddrPort(echo2Addr)

	var eventsMu sync.Mutex
	var events []Event
	var calls2 atomic.Int32
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		UDPIdleSeconds: 5,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"},
			"dead":   {Tag: "dead", Addr: "127.0.0.1:1", Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: testUDPRelay(t), Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			if reqAddr(req) == ap2.String() {
				if calls2.Add(1) == 1 {
					return RouteDecision{Primary: "dead", Allowed: []string{"dead"}, Reason: "test_first_attempt"}
				}
				return RouteDecision{Primary: "vpn-a", Allowed: []string{"vpn-a"}, Reason: "switched_vpn"}
			}
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "direct"}
		},
		OnEvent: func(e Event) {
			eventsMu.Lock()
			events = append(events, e)
			eventsMu.Unlock()
		},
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
	udpC, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer udpC.Close()
	_ = udpC.SetDeadline(time.Now().Add(5 * time.Second))
	read := func(want string) {
		_ = udpC.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, udpMaxDatagram)
		n, _, err := udpC.ReadFrom(buf)
		if err != nil {
			t.Fatalf("ответ %q не получен: %v", want, err)
		}
		if n < 14 || !bytes.Contains(buf[:n], []byte(want)) {
			t.Fatalf("ожидался маркер %q, получено %q", want, buf[:n])
		}
	}
	// Первая цель — direct, отвечает.
	if _, err := udpC.Write(udpDatagramBytes(ap1, 0, []byte("a1"))); err != nil {
		t.Fatal(err)
	}
	read("a1")
	// Вторая цель: первый путь (dead) не открывается → connect_error один раз,
	// действие routing.action_required не отправлено (оно только при запрете).
	if _, err := udpC.Write(udpDatagramBytes(ap2, 0, []byte("b1"))); err != nil {
		t.Fatal(err)
	}
	// Первая цель продолжает работать через тот же путь, пока вторая ждёт cooldown.
	if _, err := udpC.Write(udpDatagramBytes(ap1, 0, []byte("a2"))); err != nil {
		t.Fatal(err)
	}
	read("a2")
	// Новая попытка приложения после cooldown уходит на разрешённый direct.
	time.Sleep(1100 * time.Millisecond)
	if _, err := udpC.Write(udpDatagramBytes(ap2, 0, []byte("b2"))); err != nil {
		t.Fatal(err)
	}
	read("b2")
	// Первая цель по-прежнему на прежнем маршруте (порт/путь не менялись).
	if _, err := udpC.Write(udpDatagramBytes(ap1, 0, []byte("a3"))); err != nil {
		t.Fatal(err)
	}
	read("a3")

	eventsMu.Lock()
	defer eventsMu.Unlock()
	var connectErrs, firstRep, actionReq int
	var errTarget string
	for _, e := range events {
		switch e.Type {
		case EventConnectError:
			connectErrs++
			errTarget = e.Target
		case EventFirstReply:
			firstRep++
		case EventActionRequired:
			actionReq++
		}
	}
	if connectErrs == 0 || firstRep < 2 {
		t.Fatalf("события: connectErr=%d firstReply=%d target=%s", connectErrs, firstRep, errTarget)
	}
	if actionReq != 0 {
		t.Fatalf("routing.action_required при доступной альтернативе: %d", actionReq)
	}
}

// Фаза 1: при запрете перехода — ровно одно routing.action_required на
// назначение с причиной, rule ID, действиями и TTL.
func TestUDPActionRequiredOnce(t *testing.T) {
	echoAddr, closeEcho := udpEchoServer(t, "X|")
	defer closeEcho()
	ap, _ := netip.ParseAddrPort(echoAddr)
	var mu sync.Mutex
	var actions []Event
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 5,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: testUDPRelay(t), Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Reason: "vpn_only_blocked", Scope: "rule-42", PolicyRevision: "rev-7"}
		},
		OnEvent: func(e Event) { mu.Lock(); actions = append(actions, e); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, _ := srv.Listen()
	defer srv.Close()
	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	udpC, _ := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	defer udpC.Close()
	for i := 0; i < 3; i++ {
		_, _ = udpC.Write(udpDatagramBytes(ap, 0, []byte("x")))
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, e := range actions {
		if e.Type == EventActionRequired {
			n++
			if e.Target != ap.String() || e.Reason != "vpn_only_blocked" || e.RuleID != "rule-42" ||
				e.PolicyRevision != "rev-7" || e.TTLMS != udpActionTTL.Milliseconds() || len(e.Actions) == 0 {
				t.Errorf("action_required поля: %+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("routing.action_required отправлено %d раз, ожидалось 1", n)
	}
}
