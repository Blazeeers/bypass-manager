package flowproxy

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// udpEchoServer6 — IPv6-эхо на [::1] с маркером.
func udpEchoServer6(t *testing.T, marker string) (string, func()) {
	t.Helper()
	c, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback, Port: 0})
	if err != nil {
		t.Skipf("IPv6 loopback недоступен: %v", err)
	}
	go func() {
		buf := make([]byte, udpMaxDatagram)
		for {
			n, src, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = c.WriteToUDP(append([]byte(marker), buf[:n]...), src)
		}
	}()
	return c.LocalAddr().String(), func() { c.Close() }
}

// udpDatagramAddr — SOCKS UDP-заголовок с ATYP по семейству адреса цели.
func udpDatagramAddr(target netip.AddrPort, frag byte, data []byte) []byte {
	if target.Addr().Is4() {
		return udpDatagramBytes(target, frag, data)
	}
	b := []byte{0, 0, frag, atypIPv6}
	b = append(b, target.Addr().AsSlice()...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], target.Port())
	b = append(b, pb[:]...)
	return append(b, data...)
}

type udpEventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *udpEventLog) add(e Event) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *udpEventLog) all() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.events...)
}

func waitUDPEvents(t *testing.T, log *udpEventLog, timeout time.Duration, desc string, ok func([]Event) bool) []Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ev := log.all()
		if ok(ev) {
			return ev
		}
		if time.Now().After(deadline) {
			var types []string
			for _, e := range ev {
				types = append(types, fmt.Sprintf("%s/%d/%s/%s", e.Type, e.FlowID, e.Target, e.EndReason))
			}
			t.Fatalf("не дождались событий: %s; есть: %v", desc, types)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func snapshotCounts(mu *sync.Mutex, m map[string]int) map[string]int {
	mu.Lock()
	defer mu.Unlock()
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func countUDPEvents(ev []Event, pred func(Event) bool) int {
	n := 0
	for _, e := range ev {
		if pred(e) {
			n++
		}
	}
	return n
}

func openUDPClient(t *testing.T, srvAddr, user, pass string) (net.Conn, *net.UDPConn) {
	t.Helper()
	ctrl, bound, err := udpAssociateClient(t, srvAddr, user, pass)
	if err != nil {
		t.Fatal(err)
	}
	uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	return ctrl, uc
}

func waitDecision(t *testing.T, ch chan Request) Request {
	t.Helper()
	select {
	case req := <-ch:
		return req
	case <-time.After(3 * time.Second):
		t.Fatal("решение политики не запрошено")
		return Request{}
	}
}

// TestUDPBindingEventsCarryPerTargetDecision: в одной ассоциации две цели с
// разными решениями; ответ A приходит после решения B. FirstReply и FlowClose
// каждой привязки несут её собственные ID, цель, поколение и решение, а
// итоги ассоциации лежат в отдельном событии с ID ассоциации.
func TestUDPBindingEventsCarryPerTargetDecision(t *testing.T) {
	echoA, closeA := udpEchoServer(t, "EA|")
	defer closeA()
	echoB, closeB := udpEchoServer(t, "EB|")
	defer closeB()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)
	direct := newFwdRelay(t)
	vpnA := newFwdRelay(t)
	// A идёт через vpn-a: задержка ответа именно на этом выходе гарантирует,
	// что решение B перезапишет состояние ассоциации до FirstReply(A).
	vpnA.setDelay(apA.String(), 500*time.Millisecond)

	decided := make(chan Request, 8)
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		UDPIdleSeconds: 30,
		Epoch:          func() uint64 { return 7 },
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: vpnA.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			decided <- req
			if reqAddr(req) == apA.String() {
				return RouteDecision{Primary: "vpn-a", Allowed: []string{"vpn-a"}, Reason: "policy_a", Scope: "scope-a", PolicyRevision: "rev-a"}
			}
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "policy_b", Scope: "scope-b", PolicyRevision: "rev-b"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer uc.Close()
	if _, err := uc.Write(udpDatagramBytes(apA, 0, []byte("a1"))); err != nil {
		t.Fatal(err)
	}
	reqA := waitDecision(t, decided)
	if reqA.Domain != "" || reqAddr(reqA) != apA.String() {
		t.Fatalf("решение A: %+v", reqA)
	}
	if _, err := uc.Write(udpDatagramBytes(apB, 0, []byte("b1"))); err != nil {
		t.Fatal(err)
	}
	reqB := waitDecision(t, decided)
	if reqAddr(reqB) != apB.String() {
		t.Fatalf("решение B: %+v", reqB)
	}
	if reqA.FlowID == 0 || reqB.FlowID == 0 || reqA.FlowID == reqB.FlowID {
		t.Fatalf("ID привязок не различны: A=%d B=%d", reqA.FlowID, reqB.FlowID)
	}
	// Дождаться обоих ответов (A с задержкой) и закрыть control.
	_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, udpMaxDatagram)
	for i := 0; i < 2; i++ {
		if _, _, err := uc.ReadFrom(buf); err != nil {
			t.Fatalf("ответ %d: %v", i, err)
		}
	}
	_ = ctrl.Close()
	ev := waitUDPEvents(t, log, 4*time.Second, "close ассоциации и привязок", func(ev []Event) bool {
		closesA := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID })
		closesB := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqB.FlowID })
		assoc := countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventFlowClose && e.Target == apB.String() && e.FlowID != reqA.FlowID && e.FlowID != reqB.FlowID
		})
		return closesA >= 1 && closesB >= 1 && assoc >= 1
	})
	// Небольшая пауза: дублей закрытия быть не должно.
	time.Sleep(300 * time.Millisecond)
	ev = log.all()
	open := 0
	var assocID uint64
	for _, e := range ev {
		if e.Type == EventFlowOpen && e.UDP {
			open++
			assocID = e.FlowID
		}
	}
	if open != 1 {
		t.Fatalf("открытий ассоциации: %d", open)
	}
	if assocID == reqA.FlowID || assocID == reqB.FlowID || assocID == 0 {
		t.Fatalf("ID ассоциации %d совпал с привязкой A=%d B=%d", assocID, reqA.FlowID, reqB.FlowID)
	}

	wantFirst := map[uint64]struct {
		target, upstream, reason, scope, rev string
		allowed                              []string
	}{
		reqA.FlowID: {apA.String(), "vpn-a", "policy_a", "scope-a", "rev-a", []string{"vpn-a"}},
		reqB.FlowID: {apB.String(), "direct", "policy_b", "scope-b", "rev-b", []string{"direct"}},
	}
	firstSeen := map[uint64]int{}
	firstIdx := map[uint64]int{}
	firstAt := map[uint64]int64{}
	closeIdx := map[uint64]int{}
	for i, e := range ev {
		if e.Type == EventFirstReply {
			want, ok := wantFirst[e.FlowID]
			if !ok {
				t.Fatalf("FirstReply с неизвестным ID: %+v", e)
			}
			firstSeen[e.FlowID]++
			firstIdx[e.FlowID] = i
			firstAt[e.FlowID] = e.FirstReplyAt
			if !e.UDP || e.Epoch != 7 || e.Target != want.target || e.Upstream != want.upstream ||
				e.DecisionReason != want.reason || e.Scope != want.scope || e.PolicyRevision != want.rev ||
				strings.Join(e.Allowed, ",") != strings.Join(want.allowed, ",") {
				t.Fatalf("FirstReply ID %d: %+v, ожидалось %+v", e.FlowID, e, want)
			}
		}
		if e.Type == EventFlowClose {
			if _, isBinding := wantFirst[e.FlowID]; isBinding {
				closeIdx[e.FlowID] = i
			}
		}
	}
	if firstSeen[reqA.FlowID] != 1 || firstSeen[reqB.FlowID] != 1 {
		t.Fatalf("FirstReply: %v", firstSeen)
	}
	// B ответил раньше A: решение B гарантированно успело перезаписать
	// ассоциацию до FirstReply(A).
	if firstIdx[reqB.FlowID] >= firstIdx[reqA.FlowID] {
		t.Fatalf("порядок ответов не воспроизводит регрессию: B=%d A=%d", firstIdx[reqB.FlowID], firstIdx[reqA.FlowID])
	}
	if firstAt[reqA.FlowID] == 0 || firstAt[reqB.FlowID] == 0 || firstAt[reqA.FlowID] <= firstAt[reqB.FlowID] {
		t.Fatalf("FirstReplyAt: A=%d B=%d (ожидалось A позже B)", firstAt[reqA.FlowID], firstAt[reqB.FlowID])
	}
	for _, id := range []uint64{reqA.FlowID, reqB.FlowID} {
		if closeIdx[id] <= firstIdx[id] {
			t.Fatalf("FlowClose привязки %d (idx %d) не позже FirstReply (idx %d)", id, closeIdx[id], firstIdx[id])
		}
	}

	closeSeen := map[uint64]int{}
	for _, e := range ev {
		want, isBinding := wantFirst[e.FlowID]
		if !isBinding || e.Type != EventFlowClose {
			continue
		}
		closeSeen[e.FlowID]++
		if !e.UDP || e.Epoch != 7 || e.Target != want.target || e.Upstream != want.upstream ||
			e.DecisionReason != want.reason || e.Scope != want.scope || e.PolicyRevision != want.rev ||
			strings.Join(e.Allowed, ",") != strings.Join(want.allowed, ",") ||
			e.EndReason != "control_closed" || e.FirstReplyAt != firstAt[e.FlowID] || e.FirstReplyAt == 0 {
			t.Fatalf("FlowClose привязки %d: %+v", e.FlowID, e)
		}
	}
	if closeSeen[reqA.FlowID] != 1 || closeSeen[reqB.FlowID] != 1 {
		t.Fatalf("закрытий привязок: %v", closeSeen)
	}
	assocCloses := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == assocID })
	if assocCloses != 1 {
		t.Fatalf("закрытий ассоциации: %d", assocCloses)
	}
	var assocClose Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == assocID {
			assocClose = e
		}
	}
	if !assocClose.UDP || assocClose.Epoch != 7 || assocClose.EndReason != "control_closed" ||
		assocClose.UDPRX != 2 || assocClose.UDPTX != 2 || assocClose.RX != 4 || assocClose.TX != 10 {
		t.Fatalf("итоги ассоциации: %+v", assocClose)
	}
}

// TestUDPBindingIdleCloseOnceWhileOtherTargetActive: привязка, по которой
// перестали слать, закрывается ровно один раз с причиной idle, пока соседняя
// цель держит ассоциацию живой.
func TestUDPBindingIdleCloseOnceWhileOtherTargetActive(t *testing.T) {
	echoA, closeA := udpEchoServer(t, "A|")
	defer closeA()
	echoB, closeB := udpEchoServer(t, "B|")
	defer closeB()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)
	relay := newFwdRelay(t)
	decided := make(chan Request, 8)
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret",
		UDPIdleSeconds: 3,
		Epoch:          func() uint64 { return 11 },
		Upstreams:      map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			decided <- req
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "reason-idle", Scope: "scope-idle", PolicyRevision: "rev-idle"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer uc.Close()
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a0"))); err != nil {
		t.Fatal(err)
	}
	reqA := waitDecision(t, decided)
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b0"))); err != nil {
		t.Fatal(err)
	}
	reqB := waitDecision(t, decided)
	if reqA.FlowID == 0 || reqB.FlowID == 0 || reqA.FlowID == reqB.FlowID {
		t.Fatalf("ID привязок: A=%d B=%d", reqA.FlowID, reqB.FlowID)
	}
	_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, udpMaxDatagram)
	for i := 0; i < 2; i++ {
		if _, _, err := uc.ReadFrom(buf); err != nil {
			t.Fatalf("ответ %d: %v", i, err)
		}
	}
	_ = uc.SetReadDeadline(time.Time{})
	// По B больше не шлём; A шлём каждые 400 мс, ассоциация живёт.
	stop := time.After(9 * time.Second)
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	closedB := false
	for !closedB {
		select {
		case <-stop:
			t.Fatalf("привязка B не закрылась по idle; события: %d", len(log.all()))
		case <-tick.C:
			if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("keep"))); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range log.all() {
			if e.Type == EventFlowClose && e.FlowID == reqB.FlowID {
				closedB = true
			}
		}
	}
	waitUDPEvents(t, log, 2*time.Second, "idle-закрытие B", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqB.FlowID }) >= 1
	})
	time.Sleep(400 * time.Millisecond)
	ev := log.all()
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqB.FlowID }); n != 1 {
		t.Fatalf("закрытий B по idle: %d", n)
	}
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }); n != 0 {
		t.Fatalf("A закрылась раньше времени: %d", n)
	}
	var closeEvB Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == reqB.FlowID {
			closeEvB = e
		}
	}
	if closeEvB.EndReason != "idle" || closeEvB.Target != apB.String() || closeEvB.Upstream != "direct" || closeEvB.Epoch != 11 || closeEvB.FirstReplyAt == 0 ||
		closeEvB.DecisionReason != "reason-idle" || closeEvB.Scope != "scope-idle" || closeEvB.PolicyRevision != "rev-idle" ||
		strings.Join(closeEvB.Allowed, ",") != "direct" {
		t.Fatalf("FlowClose B: %+v", closeEvB)
	}
	_ = ctrl.Close()
	ev = waitUDPEvents(t, log, 3*time.Second, "закрытие ассоциации и A", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }) == 1 &&
			len(filterAssocCloses(ev, reqA.FlowID, reqB.FlowID)) >= 1
	})
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqB.FlowID }); n != 1 {
		t.Fatalf("B закрылась повторно: %d", n)
	}
	var closeEvA Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == reqA.FlowID {
			closeEvA = e
		}
	}
	if closeEvA.EndReason != "control_closed" || closeEvA.DecisionReason != "reason-idle" || closeEvA.Epoch != 11 || closeEvA.FirstReplyAt == 0 {
		t.Fatalf("FlowClose A: %+v", closeEvA)
	}
}

func filterAssocCloses(ev []Event, bindingIDs ...uint64) []Event {
	var out []Event
	for _, e := range ev {
		if e.Type != EventFlowClose {
			continue
		}
		skip := false
		for _, id := range bindingIDs {
			if e.FlowID == id {
				skip = true
			}
		}
		if !skip {
			out = append(out, e)
		}
	}
	return out
}

// TestUDPBindingCloseOnceOnErrorEpochAndStop: ровно одно закрытие привязки с
// причиной и решением при ошибке входа, смене эпохи и Stop; поколение — то,
// в котором привязка была открыта.
func TestUDPBindingCloseOnceOnErrorEpochAndStop(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		echoA, closeA := udpEchoServer(t, "A|")
		defer closeA()
		apA, _ := netip.ParseAddrPort(echoA)
		relay := newFwdRelay(t)
		decided := make(chan Request, 4)
		log := &udpEventLog{}
		srv, err := NewServer(ServerOptions{
			ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
			Epoch:     func() uint64 { return 21 },
			Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
			Decide: func(req Request) RouteDecision {
				decided <- req
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "err-policy", Scope: "scope-err", PolicyRevision: "rev-err"}
			},
			OnEvent: log.add,
		})
		if err != nil {
			t.Fatal(err)
		}
		srvAddr, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
		defer ctrl.Close()
		defer uc.Close()
		if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a1"))); err != nil {
			t.Fatal(err)
		}
		reqA := waitDecision(t, decided)
		_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := uc.ReadFrom(make([]byte, udpMaxDatagram)); err != nil {
			t.Fatalf("ответ: %v", err)
		}
		// Вход закрывает своё control-соединение ассоциации — ошибка пути.
		relay.dropAssoc()
		ev := waitUDPEvents(t, log, 3*time.Second, "закрытие привязки по ошибке", func(ev []Event) bool {
			return countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }) >= 1
		})
		time.Sleep(400 * time.Millisecond)
		ev = log.all()
		if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }); n != 1 {
			t.Fatalf("закрытий привязки: %d", n)
		}
		var closeEvA Event
		for _, e := range ev {
			if e.Type == EventFlowClose && e.FlowID == reqA.FlowID {
				closeEvA = e
			}
		}
		if closeEvA.EndReason != "closed" || closeEvA.Epoch != 21 || closeEvA.Target != apA.String() || closeEvA.Upstream != "direct" || closeEvA.FirstReplyAt == 0 ||
			closeEvA.DecisionReason != "err-policy" || closeEvA.Scope != "scope-err" || closeEvA.PolicyRevision != "rev-err" ||
			strings.Join(closeEvA.Allowed, ",") != "direct" {
			t.Fatalf("FlowClose по ошибке: %+v", closeEvA)
		}
	})

	t.Run("epoch", func(t *testing.T) {
		echoA, closeA := udpEchoServer(t, "A|")
		defer closeA()
		apA, _ := netip.ParseAddrPort(echoA)
		relay := newFwdRelay(t)
		var epoch atomic.Uint64
		epoch.Store(31)
		decided := make(chan Request, 4)
		log := &udpEventLog{}
		srv, err := NewServer(ServerOptions{
			ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
			Epoch:     epoch.Load,
			Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
			Decide: func(req Request) RouteDecision {
				decided <- req
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "epoch-policy", Scope: "scope-epoch", PolicyRevision: "rev-epoch"}
			},
			OnEvent: log.add,
		})
		if err != nil {
			t.Fatal(err)
		}
		srvAddr, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
		defer ctrl.Close()
		defer uc.Close()
		if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a1"))); err != nil {
			t.Fatal(err)
		}
		reqA := waitDecision(t, decided)
		_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := uc.ReadFrom(make([]byte, udpMaxDatagram)); err != nil {
			t.Fatalf("ответ: %v", err)
		}
		openID := uint64(0)
		for _, e := range log.all() {
			if e.Type == EventFlowOpen {
				openID = e.FlowID
			}
		}
		epoch.Store(32)
		ev := waitUDPEvents(t, log, 3*time.Second, "закрытие по смене эпохи", func(ev []Event) bool {
			return countUDPEvents(ev, func(e Event) bool {
				return e.Type == EventFlowClose && e.FlowID == reqA.FlowID && e.EndReason == "epoch_changed"
			}) >= 1 && countUDPEvents(ev, func(e Event) bool {
				return e.Type == EventFlowClose && e.FlowID == openID && e.EndReason == "epoch_changed"
			}) >= 1
		})
		time.Sleep(400 * time.Millisecond)
		ev = log.all()
		if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }); n != 1 {
			t.Fatalf("закрытий привязки: %d", n)
		}
		var closeEvA Event
		for _, e := range ev {
			if e.Type == EventFlowClose && e.FlowID == reqA.FlowID {
				closeEvA = e
			}
		}
		if closeEvA.Epoch != 31 || closeEvA.EndReason != "epoch_changed" || closeEvA.FirstReplyAt == 0 || closeEvA.DecisionReason != "epoch-policy" ||
			closeEvA.Scope != "scope-epoch" || closeEvA.PolicyRevision != "rev-epoch" || closeEvA.Target != apA.String() {
			t.Fatalf("FlowClose при смене эпохи: %+v", closeEvA)
		}
	})

	t.Run("stop", func(t *testing.T) {
		echoA, closeA := udpEchoServer(t, "A|")
		defer closeA()
		echoB, closeB := udpEchoServer(t, "B|")
		defer closeB()
		apA, _ := netip.ParseAddrPort(echoA)
		apB, _ := netip.ParseAddrPort(echoB)
		relay := newFwdRelay(t)
		decided := make(chan Request, 4)
		log := &udpEventLog{}
		srv, err := NewServer(ServerOptions{
			ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
			Epoch:     func() uint64 { return 41 },
			Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
			Decide: func(req Request) RouteDecision {
				decided <- req
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "stop-policy", Scope: "scope-stop", PolicyRevision: "rev-stop"}
			},
			OnEvent: log.add,
		})
		if err != nil {
			t.Fatal(err)
		}
		srvAddr, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
		defer ctrl.Close()
		defer uc.Close()
		if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a1"))); err != nil {
			t.Fatal(err)
		}
		reqA := waitDecision(t, decided)
		if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b1"))); err != nil {
			t.Fatal(err)
		}
		reqB := waitDecision(t, decided)
		_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, udpMaxDatagram)
		for i := 0; i < 2; i++ {
			if _, _, err := uc.ReadFrom(buf); err != nil {
				t.Fatalf("ответ %d: %v", i, err)
			}
		}
		openID := uint64(0)
		for _, e := range log.all() {
			if e.Type == EventFlowOpen {
				openID = e.FlowID
			}
		}
		if err := srv.Close(); err != nil {
			t.Fatal(err)
		}
		ev := waitUDPEvents(t, log, 2*time.Second, "закрытие по Stop", func(ev []Event) bool {
			return countUDPEvents(ev, func(e Event) bool {
				return e.Type == EventFlowClose && e.FlowID == reqA.FlowID
			}) == 1 && countUDPEvents(ev, func(e Event) bool {
				return e.Type == EventFlowClose && e.FlowID == reqB.FlowID
			}) == 1 && countUDPEvents(ev, func(e Event) bool {
				return e.Type == EventFlowClose && e.FlowID == openID
			}) == 1
		})
		time.Sleep(300 * time.Millisecond)
		ev = log.all()
		for _, id := range []uint64{reqA.FlowID, reqB.FlowID} {
			if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == id }); n != 1 {
				t.Fatalf("закрытий привязки %d: %d", id, n)
			}
			var closeEv Event
			for _, e := range ev {
				if e.Type == EventFlowClose && e.FlowID == id {
					closeEv = e
				}
			}
			if closeEv.EndReason != "server_closed" || closeEv.Epoch != 41 || closeEv.FirstReplyAt == 0 || closeEv.DecisionReason != "stop-policy" ||
				closeEv.Scope != "scope-stop" || closeEv.PolicyRevision != "rev-stop" || closeEv.Upstream != "direct" ||
				strings.Join(closeEv.Allowed, ",") != "direct" {
				t.Fatalf("FlowClose при Stop для %d: %+v", id, closeEv)
			}
		}
		var assocClose Event
		for _, e := range ev {
			if e.Type == EventFlowClose && e.FlowID == openID {
				assocClose = e
			}
		}
		if assocClose.EndReason != "server_closed" || assocClose.Epoch != 41 || assocClose.UDPRX != 2 || assocClose.UDPTX != 2 {
			t.Fatalf("итоги ассоциации при Stop: %+v", assocClose)
		}
		if n := srv.ActiveUDP(); n != 0 {
			t.Fatalf("после Stop осталось UDP-сокетов: %d", n)
		}
		if flows := srv.Flows(); len(flows) != 0 {
			t.Fatalf("после Stop осталось потоков: %d", len(flows))
		}
	})
}

func waitPayloadCount(t *testing.T, get func() []string, want int, timeout time.Duration, desc string) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		got := get()
		if len(got) >= want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: получено %d, ожидалось %d", desc, len(got), want)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func assertUnique(t *testing.T, payloads []string, label string) {
	t.Helper()
	seen := map[string]bool{}
	for _, p := range payloads {
		if seen[p] {
			t.Fatalf("%s: дубль полезной нагрузки %q", label, p)
		}
		seen[p] = true
	}
}

// TestUDPDegradedTargetSwitchesOnlyOnNewAttemptNoReplay: поток A идёт
// непрерывно, ответы B прекращаются после успешного обмена. По трём пустым
// окнам привязка B становится suspect, но выход не меняется, пока не придёт
// новая попытка B; она уходит только на разрешённый новой политикой выход,
// без дублей и повтора прежних данных; A не затронут.
func TestUDPDegradedTargetSwitchesOnlyOnNewAttemptNoReplay(t *testing.T) {
	t.Parallel()
	echoA, closeA := udpEchoServer(t, "A|")
	defer closeA()
	echoB, closeB := udpEchoServer(t, "B|")
	defer closeB()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)
	direct := newFwdRelay(t)
	direct.setTag("DIRECT")
	vpn := newFwdRelay(t)
	vpn.setTag("VPN")

	log := &udpEventLog{}
	decided := make(chan Request, 16)
	var bMu sync.Mutex
	var bReqs []Request
	var aCalls atomic.Int32
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: vpn.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			decided <- req
			if reqAddr(req) == apA.String() {
				aCalls.Add(1)
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "a-direct", Scope: "scope-a", PolicyRevision: "rev-a"}
			}
			bMu.Lock()
			bReqs = append(bReqs, req)
			n := len(bReqs)
			bMu.Unlock()
			if n == 1 {
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "b-direct", Scope: "scope-b", PolicyRevision: "rev-b"}
			}
			return RouteDecision{Primary: "vpn-a", Allowed: []string{"vpn-a"}, Reason: "b-vpn", Scope: "scope-b2", PolicyRevision: "rev-b2"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer ctrl.Close()
	defer uc.Close()

	var rmu sync.Mutex
	replies := map[string]int{}
	go func() {
		buf := make([]byte, udpMaxDatagram)
		for {
			n, _, err := uc.ReadFrom(buf)
			if err != nil {
				return
			}
			// IPv4-цели: заголовок SOCKS UDP ответа 10 байт.
			if n <= 10 {
				continue
			}
			rmu.Lock()
			replies[string(buf[10:n])]++
			rmu.Unlock()
		}
	}()

	// Начальный успешный обмен с обеими целями.
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a:0"))); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b:0"))); err != nil {
		t.Fatal(err)
	}
	reqA := waitDecision(t, decided)
	if reqAddr(reqA) != apA.String() {
		t.Fatalf("первое решение: %+v", reqA)
	}
	reqB := waitDecision(t, decided)
	if reqAddr(reqB) != apB.String() {
		t.Fatalf("первое решение B: %+v", reqB)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rmu.Lock()
		okA, okB := replies["DIRECT|A|a:0"] == 1, replies["DIRECT|B|b:0"] == 1
		rmu.Unlock()
		if okA && okB {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("начальные ответы не получены: %v", snapshotCounts(&rmu, replies))
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Ответы B прекращаются; запросы B продолжаются, A идёт непрерывно.
	direct.setSilent(apB.String(), true)
	aTick := time.NewTicker(20 * time.Millisecond)
	defer aTick.Stop()
	bTick := time.NewTicker(120 * time.Millisecond)
	defer bTick.Stop()
	sentA, sentB := []string{"a:0"}, []string{"b:0"}
	suspect := false
	stopAfter := time.After(25 * time.Second)
	sawSuspect := func() bool {
		for _, e := range log.all() {
			if e.Type == EventFlowClose && e.FlowID == reqB.FlowID {
				return true
			}
		}
		return false
	}
	switched := func() bool {
		return sawSuspect() && len(vpn.recvPayloads(apB.String())) > 0
	}
	for !switched() {
		select {
		case <-stopAfter:
			t.Fatalf("переключение B не произошло: suspect=%v directB=%d vpnB=%d", sawSuspect(), direct.count(apB.String()), vpn.count(apB.String()))
		case <-aTick.C:
			p := fmt.Sprintf("a:%d", len(sentA))
			if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte(p))); err != nil {
				t.Fatal(err)
			}
			sentA = append(sentA, p)
		case <-bTick.C:
			if sawSuspect() {
				continue
			}
			p := fmt.Sprintf("b:%d", len(sentB))
			if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte(p))); err != nil {
				t.Fatal(err)
			}
			sentB = append(sentB, p)
		}
		if sawSuspect() {
			suspect = true
		}
	}
	_ = suspect
	// Дать ещё немного трафика после переключения.
	time.Sleep(500 * time.Millisecond)
	aTick.Stop()
	bTick.Stop()
	time.Sleep(300 * time.Millisecond)

	// Все отправленные B-пакеты дошли ровно по одному разу: старые — до
	// прямого выхода, новая попытка — до VPN; пересечений нет.
	directB := direct.recvPayloads(apB.String())
	vpnB := vpn.recvPayloads(apB.String())
	assertUnique(t, directB, "B/direct")
	assertUnique(t, vpnB, "B/vpn")
	if len(vpnB) == 0 {
		t.Fatal("новая попытка B не дошла до разрешённого VPN-выхода")
	}
	inDirect := map[string]bool{}
	for _, p := range directB {
		inDirect[p] = true
	}
	for _, p := range vpnB {
		if inDirect[p] {
			t.Fatalf("пакет %q повторён на двух выходах", p)
		}
	}
	totalB := len(directB) + len(vpnB)
	if totalB != len(sentB) {
		t.Fatalf("B-пакетов отправлено %d, дошло до выходов %d (direct=%d vpn=%d)", len(sentB), totalB, len(directB), len(vpnB))
	}
	// A: все пакеты ровно по одному разу через свой выход, без ответов с VPN.
	directA := direct.recvPayloads(apA.String())
	assertUnique(t, directA, "A/direct")
	if len(directA) != len(sentA) {
		t.Fatalf("A-пакетов отправлено %d, дошло до direct-выхода %d", len(sentA), len(directA))
	}
	if n := len(vpn.recvPayloads(apA.String())); n != 0 {
		t.Fatalf("A ушёл на VPN-выход: %d", n)
	}
	// Ответы клиенту: каждый запрос A — один ответ, без дублей.
	rmu.Lock()
	for _, p := range sentA {
		if c := replies["DIRECT|A|"+p]; c != 1 {
			rmu.Unlock()
			t.Fatalf("ответ на A %q: %d (ожидалось 1)", p, c)
		}
	}
	rmu.Unlock()
	// Новая попытка B получила ответ только от VPN и ровно один.
	for _, p := range vpnB {
		rmu.Lock()
		cDirect, cVPN := replies["DIRECT|B|"+p], replies["VPN|B|"+p]
		rmu.Unlock()
		if cDirect != 0 || cVPN != 1 {
			t.Fatalf("ответ на новую попытку B %q: direct=%d vpn=%d", p, cDirect, cVPN)
		}
	}
	// Ровно одно закрытие старой привязки B, ровно одно решение о смене с Avoid.
	ev := log.all()
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqB.FlowID }); n != 1 {
		t.Fatalf("закрытий старой привязки B: %d", n)
	}
	var closeEvB Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == reqB.FlowID {
			closeEvB = e
		}
	}
	if closeEvB.EndReason != "udp_suspect" || closeEvB.DecisionReason != "b-direct" || closeEvB.Scope != "scope-b" || closeEvB.PolicyRevision != "rev-b" {
		t.Fatalf("FlowClose деградировавшей B: %+v", closeEvB)
	}
	bMu.Lock()
	reqs := append([]Request(nil), bReqs...)
	bMu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("решений для B: %d, ожидалось 2", len(reqs))
	}
	if reqs[1].Avoid != "direct" {
		t.Fatalf("новая попытка B не исключила отказавший выход: %+v", reqs[1])
	}
	if reqs[1].FlowID == 0 || reqs[1].FlowID == reqs[0].FlowID {
		t.Fatalf("ID новой привязки B не отличается: %d/%d", reqs[0].FlowID, reqs[1].FlowID)
	}
	if aCalls.Load() != 1 {
		t.Fatalf("A переспрашивал политику %d раз", aCalls.Load())
	}
	var firstNew Event
	for _, e := range ev {
		if e.Type == EventFirstReply && e.FlowID == reqs[1].FlowID {
			firstNew = e
		}
	}
	if firstNew.FlowID == 0 || firstNew.Upstream != "vpn-a" || firstNew.DecisionReason != "b-vpn" ||
		firstNew.Scope != "scope-b2" || firstNew.PolicyRevision != "rev-b2" || strings.Join(firstNew.Allowed, ",") != "vpn-a" {
		t.Fatalf("FirstReply новой привязки B: %+v", firstNew)
	}
}

// TestUDPDegradedSwitchBlockedNoTransmission: новая попытка B после
// подтверждённой деградации запрещена политикой — событие есть, ни один выход
// не получает пакет, A продолжает работать.
func TestUDPDegradedSwitchBlockedNoTransmission(t *testing.T) {
	t.Parallel()
	echoA, closeA := udpEchoServer(t, "A|")
	defer closeA()
	echoB, closeB := udpEchoServer(t, "B|")
	defer closeB()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)
	direct := newFwdRelay(t)
	direct.setTag("DIRECT")
	vpn := newFwdRelay(t)
	vpn.setTag("VPN")

	log := &udpEventLog{}
	var bMu sync.Mutex
	var bReqs []Request
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: vpn.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			if reqAddr(req) == apA.String() {
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "a-direct", Scope: "scope-a", PolicyRevision: "rev-a"}
			}
			bMu.Lock()
			bReqs = append(bReqs, req)
			n := len(bReqs)
			bMu.Unlock()
			if n == 1 {
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "b-direct", Scope: "scope-b", PolicyRevision: "rev-b"}
			}
			return RouteDecision{Reason: "blocked", Scope: "rule-block-9", PolicyRevision: "rev-block", Strict: true}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer ctrl.Close()
	defer uc.Close()
	var rmu sync.Mutex
	replies := map[string]int{}
	go func() {
		buf := make([]byte, udpMaxDatagram)
		for {
			n, _, err := uc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n <= 10 {
				continue
			}
			rmu.Lock()
			replies[string(buf[10:n])]++
			rmu.Unlock()
		}
	}()
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a:0"))); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b:0"))); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rmu.Lock()
		ok := replies["DIRECT|A|a:0"] == 1 && replies["DIRECT|B|b:0"] == 1
		rmu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("начальные ответы не получены: %v", snapshotCounts(&rmu, replies))
		}
		time.Sleep(10 * time.Millisecond)
	}
	bMu.Lock()
	firstBID := bReqs[0].FlowID
	bMu.Unlock()
	direct.setSilent(apB.String(), true)
	aTick := time.NewTicker(20 * time.Millisecond)
	bTick := time.NewTicker(120 * time.Millisecond)
	stop := time.After(20 * time.Second)
	for {
		select {
		case <-stop:
			t.Fatal("деградация B не подтверждена окнами")
		case <-aTick.C:
			if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a:keep"))); err != nil {
				t.Fatal(err)
			}
		case <-bTick.C:
			has := false
			for _, e := range log.all() {
				if e.Type == EventFlowClose && e.FlowID == firstBID {
					has = true
				}
			}
			if !has {
				if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b:keep"))); err != nil {
					t.Fatal(err)
				}
			}
		}
		done := false
		for _, e := range log.all() {
			if e.Type == EventFlowClose && e.FlowID == firstBID {
				done = true
			}
		}
		if done {
			break
		}
	}
	aTick.Stop()
	bTick.Stop()
	time.Sleep(150 * time.Millisecond)
	// Фиксируем число дошедших датаграмм B до запрещённой попытки.
	beforeDirect, beforeVPN := direct.count(apB.String()), vpn.count(apB.String())
	// Новая попытка B: политика запрещает.
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("blocked:1"))); err != nil {
		t.Fatal(err)
	}
	ev := waitUDPEvents(t, log, 3*time.Second, "события запрета", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool { return e.Type == EventActionRequired && e.Target == apB.String() }) >= 1
	})
	bMu.Lock()
	blockedReq := bReqs[len(bReqs)-1]
	bMu.Unlock()
	if blockedReq.Avoid != "direct" {
		t.Fatalf("запрещённая попытка B без Avoid: %+v", blockedReq)
	}
	if n := countUDPEvents(ev, func(e Event) bool {
		return e.Type == EventConnectError && e.FlowID == blockedReq.FlowID && e.Target == apB.String() &&
			e.Reason == "blocked" && e.DecisionReason == "blocked" && e.Scope == "rule-block-9" &&
			e.PolicyRevision == "rev-block" && len(e.Allowed) == 0
	}); n != 1 {
		t.Fatalf("ConnectError запрета: %d; события: %+v", n, ev)
	}
	var actions []Event
	for _, e := range ev {
		if e.Type == EventActionRequired && e.Target == apB.String() {
			actions = append(actions, e)
		}
	}
	if len(actions) != 1 {
		t.Fatalf("action_required: %d", len(actions))
	}
	a := actions[0]
	if a.RuleID != "rule-block-9" || a.Reason != "blocked" || a.PolicyRevision != "rev-block" ||
		len(a.Actions) != 1 || a.Actions[0] != "keep_blocked" || a.TTLMS != udpActionTTL.Milliseconds() {
		t.Fatalf("action_required поля: %+v", a)
	}
	// Повторная попытка после cooldown: снова запрет, пакетов на выходах нет.
	time.Sleep(1100 * time.Millisecond)
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("blocked:2"))); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if direct.count(apB.String()) != beforeDirect || vpn.count(apB.String()) != beforeVPN {
		t.Fatalf("запрещённые пакеты B дошли до выходов: direct %d->%d vpn %d->%d",
			beforeDirect, direct.count(apB.String()), beforeVPN, vpn.count(apB.String()))
	}
	if n := countUDPEvents(log.all(), func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == blockedReq.FlowID }); n != 0 {
		t.Fatalf("закрытие никогда не открытой привязки: %d", n)
	}
	if n := countUDPEvents(log.all(), func(e Event) bool { return e.Type == EventActionRequired && e.Target == apB.String() }); n != 1 {
		t.Fatalf("action_required повторилось: %d", n)
	}
	snap := snapshotCounts(&rmu, replies)
	for p, c := range snap {
		if strings.Contains(p, "blocked") {
			t.Fatalf("запрещённый пакет получил ответ %q x%d", p, c)
		}
	}
	// A продолжает работать через свой выход.
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a:after"))); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		rmu.Lock()
		got := replies["DIRECT|A|a:after"]
		rmu.Unlock()
		if got == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("A перестал работать после запрета B: %v", snapshotCounts(&rmu, replies))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if vpn.count(apB.String()) != beforeVPN {
		t.Fatalf("VPN-выход получил пакеты запрещённой B: %d->%d", beforeVPN, vpn.count(apB.String()))
	}
}

// TestUDPIPv6TargetsDirectVPNAndBlocked: IPv6-цели в SOCKS UDP ASSOCIATE —
// прямой выход, VPN-выход и запрет без передачи по любому выходу.
func TestUDPIPv6TargetsDirectVPNAndBlocked(t *testing.T) {
	echoA, closeA := udpEchoServer6(t, "A6|")
	defer closeA()
	echoB, closeB := udpEchoServer6(t, "B6|")
	defer closeB()
	echoC, closeC := udpEchoServer6(t, "C6|")
	defer closeC()
	apA, _ := netip.ParseAddrPort(echoA)
	apB, _ := netip.ParseAddrPort(echoB)
	apC, _ := netip.ParseAddrPort(echoC)
	if !apA.Addr().Is6() || !apB.Addr().Is6() || !apC.Addr().Is6() {
		t.Skip("IPv6 loopback недоступен")
	}
	direct := newFwdRelay(t)
	direct.setTag("DIRECT")
	vpn := newFwdRelay(t)
	vpn.setTag("VPN")
	var mu sync.Mutex
	var decisions []Request
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 8,
		Epoch: func() uint64 { return 51 },
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: vpn.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			mu.Lock()
			decisions = append(decisions, req)
			mu.Unlock()
			switch reqAddr(req) {
			case apA.String():
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "v6-direct", Scope: "scope-v6a", PolicyRevision: "rev-6a"}
			case apB.String():
				return RouteDecision{Primary: "vpn-a", Allowed: []string{"vpn-a"}, Reason: "v6-vpn", Scope: "scope-v6b", PolicyRevision: "rev-6b"}
			default:
				return RouteDecision{Reason: "blocked", Scope: "rule-v6-block", PolicyRevision: "rev-6c", Strict: true}
			}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer ctrl.Close()
	defer uc.Close()
	// IPv6-цель A — direct.
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a6"))); err != nil {
		t.Fatal(err)
	}
	_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, udpMaxDatagram)
	n, _, err := uc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("IPv6 direct ответ: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "DIRECT|A6|a6") {
		t.Fatalf("IPv6 direct ответ: %q", buf[:n])
	}
	// IPv6-цель B — VPN.
	if _, err := uc.Write(udpDatagramAddr(apB, 0, []byte("b6"))); err != nil {
		t.Fatal(err)
	}
	n, _, err = uc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("IPv6 VPN ответ: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "VPN|B6|b6") {
		t.Fatalf("IPv6 VPN ответ: %q", buf[:n])
	}
	// IPv6-цель C — запрет: ответа нет, ни один выход не получает пакет.
	if _, err := uc.Write(udpDatagramAddr(apC, 0, []byte("c6"))); err != nil {
		t.Fatal(err)
	}
	_ = uc.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	if n, _, err := uc.ReadFrom(buf); err == nil {
		t.Fatalf("запрещённая IPv6-цель получила ответ: %q", buf[:n])
	}
	ev := waitUDPEvents(t, log, 2*time.Second, "IPv6 запрет", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventActionRequired && e.Target == apC.String() && e.DecisionReason == "blocked" && e.Scope == "rule-v6-block"
		}) == 1
	})
	_ = ev
	if direct.count(apC.String()) != 0 || vpn.count(apC.String()) != 0 {
		t.Fatalf("IPv6 запрет дошёл до выхода: direct=%d vpn=%d", direct.count(apC.String()), vpn.count(apC.String()))
	}
	if direct.count(apA.String()) != 1 || direct.count(apB.String()) != 0 || vpn.count(apB.String()) != 1 || vpn.count(apA.String()) != 0 {
		t.Fatalf("IPv6 выходы: direct A=%d B=%d; vpn A=%d B=%d",
			direct.count(apA.String()), direct.count(apB.String()), vpn.count(apA.String()), vpn.count(apB.String()))
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, req := range decisions {
		if reqAddr(req) == apA.String() {
			if req.Addr.Addr() != apA.Addr() || req.Domain != "" {
				t.Fatalf("IPv6 direct решение: %+v", req)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("IPv6-цель не распарсена: %+v", decisions)
	}
}

// TestUDPAssociationQuotaReleasedAcrossTargets: после серии уникальных целей
// в нескольких ассоциациях аренды UDP-сокетов и записи потоков освобождены.
func TestUDPAssociationQuotaReleasedAcrossTargets(t *testing.T) {
	relay := newFwdRelay(t).addr
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 2,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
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
	for a := 0; a < 3; a++ {
		ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
		for i := 0; i < 200; i++ {
			ap := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(21000+a*1000+i))
			if _, err := uc.Write(udpDatagramAddr(ap, 0, []byte("q"))); err != nil {
				t.Fatal(err)
			}
		}
		if n := srv.ActiveUDP(); n > 128*3 {
			t.Fatalf("ассоциаций %d: привязок сверх лимита: %d", a+1, n)
		}
		_ = uc.Close()
		_ = ctrl.Close()
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && (srv.ActiveUDP() != 0 || len(srv.Flows()) != 0) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := srv.ActiveUDP(); n != 0 {
		t.Fatalf("после закрытия осталось UDP-сокетов: %d", n)
	}
	if flows := srv.Flows(); len(flows) != 0 {
		t.Fatalf("после закрытия осталось потоков: %d", len(flows))
	}
}

// TestUDPErrorClosePacketBeforeEvaluate: пакет приходит после закрытия
// привязки по ошибке входа, но до тика evaluate — причина должна быть closed,
// а не idle; закрытие ровно одно.
func TestUDPErrorClosePacketBeforeEvaluate(t *testing.T) {
	echoA, stopA := udpEchoServer(t, "A|")
	defer stopA()
	apA, _ := netip.ParseAddrPort(echoA)
	relay := newFwdRelay(t)
	decided := make(chan Request, 4)
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
		Epoch:     func() uint64 { return 61 },
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			decided <- req
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "err-policy", Scope: "scope-err", PolicyRevision: "rev-err"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer ctrl.Close()
	defer uc.Close()
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("a1"))); err != nil {
		t.Fatal(err)
	}
	reqA := waitDecision(t, decided)
	_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := uc.ReadFrom(make([]byte, udpMaxDatagram)); err != nil {
		t.Fatalf("ответ: %v", err)
	}
	relay.dropAssoc()
	deadline := time.Now().Add(2 * time.Second)
	for srv.ActiveUDP() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("UDP-сокет привязки не закрылся после ошибки входа")
		}
		time.Sleep(time.Millisecond)
	}
	// Привязка закрыта (l.close), но тик evaluate ещё не снял её из таблицы.
	if _, err := uc.Write(udpDatagramAddr(apA, 0, []byte("after-close"))); err != nil {
		t.Fatal(err)
	}
	waitUDPEvents(t, log, 3*time.Second, "закрытие после ошибки до evaluate", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }) >= 1
	})
	time.Sleep(400 * time.Millisecond)
	ev := log.all()
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == reqA.FlowID }); n != 1 {
		t.Fatalf("закрытий привязки: %d", n)
	}
	var closeEv Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == reqA.FlowID {
			closeEv = e
		}
	}
	if closeEv.EndReason != "closed" || closeEv.FirstReplyAt == 0 || closeEv.DecisionReason != "err-policy" || closeEv.Epoch != 61 {
		t.Fatalf("FlowClose после ошибки до evaluate: %+v", closeEv)
	}
}

// TestUDPConnectFailedCloseCarriesDecision: если все кандидаты не открылись,
// FlowClose connect_failed несёт снимок решения цели, причину и ошибку, а
// своего FlowOpen у неоткрытой привязки нет.
func TestUDPConnectFailedCloseCarriesDecision(t *testing.T) {
	echo, stopEcho := udpEchoServer(t, "CF|")
	defer stopEcho()
	ap, _ := netip.ParseAddrPort(echo)
	decided := make(chan Request, 4)
	log := &udpEventLog{}
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 10,
		Epoch: func() uint64 { return 71 },
		Upstreams: map[string]UpstreamConfig{
			"dead": {Tag: "dead", Addr: "127.0.0.1:1", Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			decided <- req
			return RouteDecision{Primary: "dead", Allowed: []string{"dead", "missing"}, Reason: "policy_dead", Scope: "scope-dead", PolicyRevision: "rev-dead"}
		},
		OnEvent: log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
	defer ctrl.Close()
	defer uc.Close()
	if _, err := uc.Write(udpDatagramAddr(ap, 0, []byte("cf"))); err != nil {
		t.Fatal(err)
	}
	req := waitDecision(t, decided)
	ev := waitUDPEvents(t, log, 5*time.Second, "connect_failed", func(ev []Event) bool {
		return countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventFlowClose && e.FlowID == req.FlowID && e.EndReason == "connect_failed"
		}) == 1 && countUDPEvents(ev, func(e Event) bool {
			return e.Type == EventConnectError && e.FlowID == req.FlowID
		}) >= 2
	})
	var cf Event
	for _, e := range ev {
		if e.Type == EventFlowClose && e.FlowID == req.FlowID {
			cf = e
		}
	}
	if cf.Target != ap.String() || !cf.UDP || cf.Epoch != 71 || cf.EndReason != "connect_failed" || cf.Reason != "connect_failed" ||
		strings.Join(cf.Allowed, ",") != "dead,missing" || cf.DecisionReason != "policy_dead" || cf.Scope != "scope-dead" ||
		cf.PolicyRevision != "rev-dead" || cf.Err == "" || cf.FirstReplyAt != 0 {
		t.Fatalf("connect_failed FlowClose: %+v", cf)
	}
	if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowOpen && e.FlowID == req.FlowID }); n != 0 {
		t.Fatalf("FlowOpen неоткрытой привязки: %d", n)
	}
}

// TestUDPRetireSerializedWithReplies: множество ответов и закрытие привязки
// одновременно; закрытие ровно одно, не раньше FirstReply, а FirstReplyAt
// совпадает с моментом первого ответа (или 0, если ответа не было).
func TestUDPRetireSerializedWithReplies(t *testing.T) {
	echo, stopEcho := udpEchoServer(t, "S|")
	defer stopEcho()
	ap, _ := netip.ParseAddrPort(echo)
	const rounds = 12
	for round := 0; round < rounds; round++ {
		relay := newFwdRelay(t)
		decided := make(chan Request, 4)
		log := &udpEventLog{}
		epoch := uint64(100 + round)
		srv, err := NewServer(ServerOptions{
			ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 5,
			Epoch:     func() uint64 { return epoch },
			Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
			Decide: func(req Request) RouteDecision {
				decided <- req
				return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "stress", Scope: "scope-stress", PolicyRevision: "rev-stress"}
			},
			OnEvent: log.add,
		})
		if err != nil {
			t.Fatal(err)
		}
		srvAddr, err := srv.Listen()
		if err != nil {
			t.Fatal(err)
		}
		ctrl, uc := openUDPClient(t, srvAddr, "svc", "secret")
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				_, _ = uc.Write(udpDatagramAddr(ap, 0, []byte(fmt.Sprintf("r%d:%d", round, i))))
			}
		}()
		req := waitDecision(t, decided)
		time.Sleep(time.Duration(round%3) * time.Millisecond)
		_ = ctrl.Close()
		wg.Wait()
		_ = uc.Close()
		waitUDPEvents(t, log, 4*time.Second, "закрытие привязки (stress)", func(ev []Event) bool {
			return countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == req.FlowID }) >= 1
		})
		time.Sleep(30 * time.Millisecond)
		ev := log.all()
		if n := countUDPEvents(ev, func(e Event) bool { return e.Type == EventFlowClose && e.FlowID == req.FlowID }); n != 1 {
			t.Fatalf("round %d: закрытий привязки: %d", round, n)
		}
		var first, closeEv Event
		firstIdx, closeIdx := -1, -1
		for i, e := range ev {
			if e.FlowID != req.FlowID {
				continue
			}
			switch e.Type {
			case EventFirstReply:
				if firstIdx != -1 {
					t.Fatalf("round %d: повторный FirstReply привязки", round)
				}
				first, firstIdx = e, i
			case EventFlowClose:
				closeEv, closeIdx = e, i
			}
		}
		if closeIdx == -1 {
			t.Fatalf("round %d: нет FlowClose привязки", round)
		}
		if firstIdx != -1 {
			if closeIdx < firstIdx {
				t.Fatalf("round %d: FlowClose (idx %d) раньше FirstReply (idx %d)", round, closeIdx, firstIdx)
			}
			if first.FirstReplyAt == 0 || closeEv.FirstReplyAt != first.FirstReplyAt {
				t.Fatalf("round %d: FirstReplyAt first=%d close=%d", round, first.FirstReplyAt, closeEv.FirstReplyAt)
			}
		} else if closeEv.FirstReplyAt != 0 {
			t.Fatalf("round %d: FirstReplyAt=%d без FirstReply", round, closeEv.FirstReplyAt)
		}
		if closeEv.EndReason == "" || closeEv.DecisionReason != "stress" || closeEv.Scope != "scope-stress" || closeEv.PolicyRevision != "rev-stress" {
			t.Fatalf("round %d: FlowClose привязки: %+v", round, closeEv)
		}
		if err := srv.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
