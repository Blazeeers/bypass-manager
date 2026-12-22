package flowproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fwdRelay — настоящий UDP SOCKS-релей: пересылает полезную нагрузку к
// реальным UDP-получателям (IPv4, IPv6, домен) и возвращает ответы с
// адресом источника. silent позволяет управлять сетью: ответы от
// указанного получателя перестают доходить.
type fwdRelay struct {
	addr   string
	mu     sync.Mutex
	silent map[string]bool
	// rx — число датаграмм клиента, дошедших до релея, по целям
	// (host:port); delay — задержка ответа цели для проверки порядка событий.
	rx       map[string]int
	payloads map[string][]string
	delay    map[string]time.Duration
	ctrls    map[net.Conn]struct{}
	// tag — метка выхода, добавляемая к ответной полезной нагрузке (пусто для
	// старых тестов).
	tag string
}

func newFwdRelay(t *testing.T) *fwdRelay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &fwdRelay{addr: ln.Addr().String(), silent: map[string]bool{}, rx: map[string]int{}, payloads: map[string][]string{}, delay: map[string]time.Duration{}, ctrls: map[net.Conn]struct{}{}}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go r.serve(c)
		}
	}()
	return r
}

func (r *fwdRelay) setSilent(target string, on bool) {
	r.mu.Lock()
	r.silent[target] = on
	r.mu.Unlock()
}

func (r *fwdRelay) isSilent(target string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.silent[target]
}

func (r *fwdRelay) setDelay(target string, d time.Duration) {
	r.mu.Lock()
	r.delay[target] = d
	r.mu.Unlock()
}

func (r *fwdRelay) responseDelay(target string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.delay[target]
}

func (r *fwdRelay) setTag(tag string) {
	r.mu.Lock()
	r.tag = tag
	r.mu.Unlock()
}

func (r *fwdRelay) responseTag() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tag
}

// count — сколько датаграмм клиента релей получил для цели.
func (r *fwdRelay) count(target string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rx[target]
}

// recvPayloads — копия полезных нагрузок датаграмм, дошедших до релея.
func (r *fwdRelay) recvPayloads(target string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.payloads[target]...)
}

// dropAssoc закрывает control-соединения ассоциаций (ошибка входа).
func (r *fwdRelay) dropAssoc() {
	r.mu.Lock()
	conns := make([]net.Conn, 0, len(r.ctrls))
	for c := range r.ctrls {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (r *fwdRelay) serve(c net.Conn) {
	defer c.Close()
	if _, err := ReadGreeting(c, true); err != nil {
		return
	}
	if err := ReadUserPass(c, c, "u", "p"); err != nil {
		return
	}
	req, err := ReadRequest(c)
	if err != nil || req.CMD != cmdUDPAssociate {
		return
	}
	r.mu.Lock()
	r.ctrls[c] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.ctrls, c)
		r.mu.Unlock()
	}()
	clientSide, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return
	}
	defer clientSide.Close()
	if WriteResponse(c, repSuccess, clientSide.LocalAddr().(*net.UDPAddr).AddrPort()) != nil {
		return
	}
	type flow struct {
		target netip.AddrPort
		conn   *net.UDPConn
	}
	var mu sync.Mutex
	flows := map[netip.AddrPort]*flow{}
	done := make(chan struct{})
	defer close(done)
	go func() {
		_, _ = io.Copy(io.Discard, c)
		_ = clientSide.Close()
		mu.Lock()
		for _, f := range flows {
			f.conn.Close()
		}
		mu.Unlock()
	}()
	b := make([]byte, 65535)
	for {
		n, src, err := clientSide.ReadFrom(b)
		if err != nil {
			return
		}
		if n < 10 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
			continue
		}
		var target netip.AddrPort
		var rest int
		atyp := b[3]
		switch atyp {
		case atypIPv4:
			if n < 10 {
				continue
			}
			a, _ := netip.AddrFromSlice(b[4:8])
			target = netip.AddrPortFrom(a, binary.BigEndian.Uint16(b[8:10]))
			rest = 10
		case atypIPv6:
			if n < 22 {
				continue
			}
			a, _ := netip.AddrFromSlice(b[4:20])
			target = netip.AddrPortFrom(a, binary.BigEndian.Uint16(b[20:22]))
			rest = 22
		case atypDomain:
			if n < 5 {
				continue
			}
			l := int(b[4])
			if n < 5+l+2 {
				continue
			}
			host := string(b[5 : 5+l])
			port := binary.BigEndian.Uint16(b[5+l : 5+l+2])
			ap, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, itoa(int(port))))
			if err != nil {
				continue
			}
			target = ap.AddrPort()
			rest = 5 + l + 2
		default:
			continue
		}
		key := target
		mu.Lock()
		f := flows[key]
		if f == nil {
			raddr := net.UDPAddrFromAddrPort(target)
			uc, err := net.DialUDP("udp", nil, raddr)
			if err != nil {
				mu.Unlock()
				continue
			}
			f = &flow{target: target, conn: uc}
			flows[key] = f
			clientAddr := src
			go func(f *flow) {
				rb := make([]byte, 65535)
				for {
					m, err := f.conn.Read(rb)
					if err != nil {
						return
					}
					if d := r.responseDelay(f.target.String()); d > 0 {
						time.Sleep(d)
					}
					if r.isSilent(f.target.String()) {
						continue
					}
					// Ответ может прийти от того же адреса/порта, что и цель.
					hdr := buildUDPResponseHeader(f.target)
					body := rb[:m]
					if tag := r.responseTag(); tag != "" {
						body = append([]byte(tag+"|"), body...)
					}
					_, _ = clientSide.WriteTo(append(hdr, body...), clientAddr)
				}
			}(f)
		}
		mu.Unlock()
		r.mu.Lock()
		r.rx[target.String()]++
		r.payloads[target.String()] = append(r.payloads[target.String()], string(b[rest:n]))
		r.mu.Unlock()
		_, _ = f.conn.Write(b[rest:n])
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d [8]byte
	i := len(d)
	for n > 0 {
		i--
		d[i] = byte('0' + n%10)
		n /= 10
	}
	return string(d[i:])
}

func udpDomainDatagram(host string, port uint16, data []byte) []byte {
	b := []byte{0, 0, 0, atypDomain, byte(len(host))}
	b = append(b, host...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], port)
	b = append(b, pb[:]...)
	return append(b, data...)
}

// U1: непрерывный трафик к двум целям. Вторая цель перестаёт отвечать —
// оценка всё равно выполняется (не зависит от ветки ReadFrom timeout),
// первая цель сохраняет свой выход, вторая после трёх пустых окон получает
// новое решение политики на новой попытке приложения.
func TestU1ContinuousTrafficSuspectAndRecovery(t *testing.T) {
	echo1, close1 := udpEchoServer(t, "A|")
	defer close1()
	echo2, close2 := udpEchoServer(t, "B|")
	defer close2()
	ap1, _ := netip.ParseAddrPort(echo1)
	ap2, _ := netip.ParseAddrPort(echo2)
	direct := newFwdRelay(t)
	vpn := newFwdRelay(t)

	var mu sync.Mutex
	calls1, calls2 := 0, 0
	var decisions2 []string
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 30,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: direct.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: vpn.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			mu.Lock()
			defer mu.Unlock()
			if reqAddr(req) == ap2.String() {
				calls2++
				tag := "direct"
				if calls2 > 1 {
					tag = "vpn-a"
				}
				decisions2 = append(decisions2, tag)
				return RouteDecision{Primary: tag, Allowed: []string{tag}, Reason: "test"}
			}
			calls1++
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
		},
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
	uc, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	var gotA, gotB atomic.Int64
	consumed := make(chan struct{})
	go func() {
		buf := make([]byte, 65535)
		for {
			n, _, err := uc.ReadFrom(buf)
			if err != nil {
				close(consumed)
				return
			}
			if bytes.Contains(buf[:n], []byte("A|")) {
				gotA.Add(1)
			}
			if bytes.Contains(buf[:n], []byte("B|")) {
				gotB.Add(1)
			}
		}
	}()

	// 10+ секунд непрерывного трафика к обеим целям каждые 20 мс.
	start := time.Now()
	stop := time.After(15 * time.Second)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	silenced := false
loop:
	for {
		select {
		case <-stop:
			break loop
		case <-tick.C:
			_, _ = uc.Write(udpDatagramBytes(ap1, 0, []byte("a")))
			_, _ = uc.Write(udpDatagramBytes(ap2, 0, []byte("b")))
			if !silenced && time.Since(start) > 400*time.Millisecond {
				direct.setSilent(ap2.String(), true)
				silenced = true
			}
		}
	}
	// Ещё немного, чтобы новая привязка для второй цели успела получить ответ.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(decisions2)
		mu.Unlock()
		if n >= 2 && gotB.Load() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = uc.Close()
	<-consumed
	if gotA.Load() < 200 {
		t.Fatalf("первая цель почти не получала ответов: %d", gotA.Load())
	}
	if gotB.Load() == 0 {
		t.Fatal("вторая цель не восстановилась после смены политикой")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls1 != 1 {
		t.Fatalf("первая цель переспрашивала политику %d раз (ожидалось 1)", calls1)
	}
	if len(decisions2) < 2 || decisions2[0] != "direct" || decisions2[1] != "vpn-a" {
		t.Fatalf("решения второй цели: %v", decisions2)
	}
}

// U3: доменная цель передаётся по выбранному пути без локального DNS в
// flowproxy; ответ приходит от реального получателя (IP в заголовке) и
// доставляется клиенту.
func TestU3DomainTargetViaRemoteDNS(t *testing.T) {
	echo, closeEcho := udpEchoServer(t, "D|")
	defer closeEcho()
	ap, _ := netip.ParseAddrPort(echo)
	relay := newFwdRelay(t)
	srv, err := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 5,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			if req.Domain != "localhost" {
				t.Errorf("домен не передан по пути: %+v", req)
			}
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
		},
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
	uc, _ := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	defer uc.Close()
	_ = uc.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := uc.Write(udpDomainDatagram("localhost", ap.Port(), []byte("dping"))); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65535)
	n, _, err := uc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ответ для доменной цели: %v", err)
	}
	if !bytes.Contains(buf[:n], []byte("D|dping")) {
		t.Fatalf("ответ: %q", buf[:n])
	}
}

// U2: пауза после двустороннего обмена и однонаправленная телеметрия не
// приводят к ложной смене: молчание без нового спроса сбрасывает серию,
// а неизвестный однонаправленный протокол не подтверждает отказ.
func TestU2PauseAndUnidirectionalNoFalseSwitch(t *testing.T) {
	echo, closeEcho := udpEchoServer(t, "P|")
	defer closeEcho()
	ap, _ := netip.ParseAddrPort(echo)
	silentSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer silentSink.Close()
	sinkAP := silentSink.LocalAddr().(*net.UDPAddr).AddrPort()
	relay := newFwdRelay(t)
	var mu sync.Mutex
	calls := map[string]int{}
	srv, _ := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 40,
		Upstreams: map[string]UpstreamConfig{
			"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"},
			"vpn-a":  {Tag: "vpn-a", Addr: relay.addr, Username: "u", Password: "p"},
		},
		Decide: func(req Request) RouteDecision {
			mu.Lock()
			calls[reqAddr(req)]++
			mu.Unlock()
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
		},
	})
	srvAddr, _ := srv.Listen()
	defer srv.Close()
	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	uc, _ := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	defer uc.Close()
	buf := make([]byte, 65535)
	_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _ = uc.Write(udpDatagramBytes(ap, 0, []byte("x")))
	if _, _, err := uc.ReadFrom(buf); err != nil {
		t.Fatal(err)
	}
	// Пауза 6.5 c (больше трёх минимальных окон) — спроса нет.
	time.Sleep(6500 * time.Millisecond)
	_, _ = uc.Write(udpDatagramBytes(ap, 0, []byte("y")))
	_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := uc.ReadFrom(buf); err != nil {
		t.Fatalf("после паузы нет ответа: %v", err)
	}
	// Однонаправленная телеметрия 6.5 c без ответов.
	for i := 0; i < 30; i++ {
		_, _ = uc.Write(udpDatagramBytes(sinkAP, 0, []byte("t")))
		time.Sleep(220 * time.Millisecond)
	}
	_, _ = uc.Write(udpDatagramBytes(ap, 0, []byte("z")))
	_ = uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := uc.ReadFrom(buf); err != nil {
		t.Fatalf("после однонаправленного потока нет ответа: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls[ap.String()] != 1 {
		t.Fatalf("пауза вызвала ложную смену: решений %d", calls[ap.String()])
	}
	if calls[sinkAP.String()] != 1 {
		t.Fatalf("однонаправленный поток вызвал смену: решений %d", calls[sinkAP.String()])
	}
}

// U4 (жёсткий запрет): пакеты не уходят ни на один вход, действие не
// предлагает allow_once.
func TestU4StrictBlockNoPacketsAndNoAllowOnce(t *testing.T) {
	echo, closeEcho := udpEchoServer(t, "S|")
	defer closeEcho()
	ap, _ := netip.ParseAddrPort(echo)
	relay := newFwdRelay(t)
	var mu sync.Mutex
	var actions []Event
	srv, _ := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 5,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay.addr, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Reason: "blocked", Scope: "rule-block-7", Strict: true}
		},
		OnEvent: func(e Event) {
			if e.Type == EventActionRequired {
				mu.Lock()
				actions = append(actions, e)
				mu.Unlock()
			}
		},
	})
	srvAddr, _ := srv.Listen()
	defer srv.Close()
	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	uc, _ := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	defer uc.Close()
	for i := 0; i < 5; i++ {
		_, _ = uc.Write(udpDatagramBytes(ap, 0, []byte("s")))
		time.Sleep(10 * time.Millisecond)
	}
	_ = uc.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	buf := make([]byte, 100)
	if n, _, err := uc.ReadFrom(buf); err == nil || n > 0 {
		t.Fatalf("запрещённый пакет получил ответ: %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(actions) != 1 {
		t.Fatalf("action_required: %d", len(actions))
	}
	a := actions[0]
	if a.RuleID != "rule-block-7" || len(a.Actions) != 1 || a.Actions[0] != "keep_blocked" || a.TTLMS != udpActionTTL.Milliseconds() {
		t.Fatalf("жёсткий запрет: %+v", a)
	}
}

// U5: тысячи разных целей при лимите привязок не текут: после закрытия
// control и TTL активных UDP-сокетов ноль.
func TestU5ManyDestinationsBoundedAndReleased(t *testing.T) {
	relay := newFwdRelay(t).addr
	srv, _ := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0", Username: "svc", Password: "secret", UDPIdleSeconds: 2,
		Upstreams: map[string]UpstreamConfig{"direct": {Tag: "direct", Addr: relay, Username: "u", Password: "p"}},
		Decide: func(req Request) RouteDecision {
			return RouteDecision{Primary: "direct", Allowed: []string{"direct"}, Reason: "test"}
		},
	})
	srvAddr, _ := srv.Listen()
	ctrl, bound, err := udpAssociateClient(t, srvAddr, "svc", "secret")
	if err != nil {
		t.Fatal(err)
	}
	uc, _ := net.DialUDP("udp", nil, &net.UDPAddr{IP: bound.Addr().AsSlice(), Port: int(bound.Port())})
	for i := 0; i < 600; i++ {
		ap := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(20000+i))
		_, _ = uc.Write(udpDatagramBytes(ap, 0, []byte("m")))
		if i%50 == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if n := srv.ActiveUDP(); n > 129 {
		t.Fatalf("привязок сверх лимита: %d", n)
	}
	_ = uc.Close()
	_ = ctrl.Close()
	time.Sleep(500 * time.Millisecond)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && srv.ActiveUDP() != 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if n := srv.ActiveUDP(); n != 0 {
		time.Sleep(500 * time.Millisecond)
		if m := srv.ActiveUDP(); m != 0 {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			t.Fatalf("после закрытия осталось UDP-сокетов: %d flows=%d\n%s", m, len(srv.Flows()), buf[:n])
		}
	}
	srv.Close()
}
