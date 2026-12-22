//go:build lab

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

// ---------- echo helper: TCP/UDP echo-приёмник с локальным лимитером ----------

type echoLimiter struct {
	cfg        echoConfig
	mu         sync.Mutex
	start      time.Time
	last       time.Time
	tokens     float64
	phase      int
	total      int64
	phaseBytes [2]int64
}

// sliceFor — размер порции для темпа rate: при высоком темпе ~5 мс данных,
// при низком (≤4 КиБ/с) — четверть секунды, чтобы поток шёл ровными мелкими
// порциями и не залипал на границе фаз.
func sliceFor(rate float64) float64 {
	if rate <= 4096 {
		s := rate / 4
		if s < 64 {
			s = 64
		}
		return s
	}
	s := rate * 0.005
	if s < 1024 {
		s = 1024
	}
	if s > 64*1024 {
		s = 64 * 1024
	}
	return s
}

func (l *echoLimiter) rateAt(elapsed time.Duration) (float64, int) {
	if elapsed < time.Duration(l.cfg.Phase1Ms)*time.Millisecond {
		return l.cfg.Rate1Bps, 0
	}
	// Recover (только сценарий lowrate): ограничение снимается сервером
	// после Phase2Ms — фаза восстановления снова Rate1Bps.
	if l.cfg.Recover && l.cfg.Phase2Ms > 0 &&
		elapsed >= time.Duration(l.cfg.Phase1Ms+l.cfg.Phase2Ms)*time.Millisecond {
		return l.cfg.Rate1Bps, 0
	}
	return l.cfg.Rate2Bps, 1
}

// acquire ждёт доступную порцию по глобальному token bucket и списывает её.
// Возвращает размер порции и фазу, в которой токены были списаны: байты,
// прочитанные чуть позже границы фаз по «старому» разрешению, учитываются
// фазе-источнику, чтобы медленная фаза не получала всплеск из окна в полёте.
func (l *echoLimiter) acquire() (int, int) {
	for {
		l.mu.Lock()
		now := time.Now()
		if l.start.IsZero() {
			l.start, l.last = now, now
		}
		rate, phase := l.rateAt(now.Sub(l.start))
		slice := sliceFor(rate)
		if phase != l.phase {
			// На границе фаз накопленные токены быстрой фазы сбрасываются,
			// чтобы медленная фаза не начиналась со всплеска.
			l.phase = phase
			l.tokens = 0
		}
		l.tokens += rate * now.Sub(l.last).Seconds()
		if capT := slice * 2; l.tokens > capT {
			l.tokens = capT
		}
		l.last = now
		if l.tokens >= slice {
			l.tokens -= slice
			l.mu.Unlock()
			return int(slice), phase
		}
		need := slice - l.tokens
		wait := time.Duration(need / rate * float64(time.Second))
		l.mu.Unlock()
		if wait > 50*time.Millisecond {
			wait = 50 * time.Millisecond
		}
		if wait < 200*time.Microsecond {
			wait = 200 * time.Microsecond
		}
		time.Sleep(wait)
	}
}

// account учитывает реально возвращённые байты фазе phase (фазе списания
// токенов) и возвращает в корзину неиспользованный остаток порции slice.
func (l *echoLimiter) account(n, slice, phase int) {
	l.mu.Lock()
	l.total += int64(n)
	if phase < 0 || phase > 1 {
		phase = 1
	}
	l.phaseBytes[phase] += int64(n)
	now := time.Now()
	if rem := slice - n; rem > 0 {
		rate, _ := l.rateAt(now.Sub(l.start))
		if capT := sliceFor(rate) * 2; l.tokens+float64(rem) <= capT {
			l.tokens += float64(rem)
		} else {
			l.tokens = capT
		}
	}
	l.mu.Unlock()
}

func (l *echoLimiter) stats() (int64, [2]int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, l.phaseBytes
}

// cloneForProbe — отдельная корзина для пробы на том же расписании фаз, что
// и общий лимитер выхода: общий лимитер занят сотнями потоков нагрузки, и
// новая проба иначе не получила бы ни одного токена до таймаута.
func (l *echoLimiter) cloneForProbe() *echoLimiter {
	l.mu.Lock()
	cfg := l.cfg
	st := l.start
	l.mu.Unlock()
	now := time.Now()
	if st.IsZero() {
		st = now
	}
	return &echoLimiter{cfg: cfg, start: st, last: now}
}

type echoServer struct {
	lim          *echoLimiter
	mu           sync.Mutex
	conns        map[net.Conn]struct{}
	wg           sync.WaitGroup
	connsAccept  atomic.Int64
	udpPackets   atomic.Int64
	errs         atomic.Int64
	closed       atomic.Bool
	stopOnce     sync.Once
	stopCh       chan struct{}
	udpConn      *net.UDPConn
	tcpListeners []net.Listener
}

func runEchoHelper(b64 string) int {
	log.SetPrefix("echo: ")
	var cfg echoConfig
	if err := decodeCfg(b64, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if cfg.TCPListeners <= 0 {
		cfg.TCPListeners = 1
	}
	es := &echoServer{conns: map[net.Conn]struct{}{}, stopCh: make(chan struct{})}
	if cfg.Throttle {
		es.lim = &echoLimiter{cfg: cfg}
	}
	var ready echoReady
	for i := 0; i < cfg.TCPListeners; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			ready.Error = err.Error()
			b, _ := json.Marshal(ready)
			fmt.Println(string(b))
			return 1
		}
		es.tcpListeners = append(es.tcpListeners, ln)
		ready.TCP = append(ready.TCP, ln.Addr().String())
	}
	udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		ready.Error = err.Error()
		b, _ := json.Marshal(ready)
		fmt.Println(string(b))
		return 1
	}
	es.udpConn = udpConn
	ready.UDP = udpConn.LocalAddr().String()
	ready.Ready = true
	b, _ := json.Marshal(ready)
	fmt.Println(string(b))

	for _, ln := range es.tcpListeners {
		es.wg.Add(1)
		go es.acceptLoop(ln)
	}
	es.wg.Add(1)
	go es.udpLoop()

	// stdin: закрытие = сигнал остановки.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		es.stop()
	}()
	<-es.stopCh
	es.wg.Wait()

	st := echoStats{ConnsAccepted: es.connsAccept.Load(), UDPPackets: es.udpPackets.Load(), Errors: es.errs.Load()}
	if es.lim != nil {
		st.TotalBytes, st.PhaseBytes = es.lim.stats()
	}
	out, _ := json.Marshal(map[string]any{"stats": st})
	fmt.Println(string(out))
	return 0
}

func (es *echoServer) stop() {
	es.stopOnce.Do(func() {
		es.closed.Store(true)
		for _, ln := range es.tcpListeners {
			_ = ln.Close()
		}
		es.mu.Lock()
		for c := range es.conns {
			_ = c.Close()
		}
		es.mu.Unlock()
		if es.udpConn != nil {
			_ = es.udpConn.Close()
		}
		close(es.stopCh)
	})
}

func (es *echoServer) acceptLoop(ln net.Listener) {
	defer es.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if es.closed.Load() {
				return
			}
			continue
		}
		es.connsAccept.Add(1)
		es.mu.Lock()
		es.conns[conn] = struct{}{}
		es.mu.Unlock()
		es.wg.Add(1)
		go func() {
			defer es.wg.Done()
			defer func() {
				_ = conn.Close()
				es.mu.Lock()
				delete(es.conns, conn)
				es.mu.Unlock()
			}()
			if es.lim == nil {
				es.echoPlain(conn)
			} else {
				es.echoThrottled(conn, es.lim)
			}
		}()
	}
}

func (es *echoServer) echoPlain(conn net.Conn) {
	buf := make([]byte, 32*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if werr := writeAll(conn, buf[:n]); werr != nil {
				es.errs.Add(1)
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (es *echoServer) echoThrottled(conn net.Conn, lim *echoLimiter) {
	buf := make([]byte, 64*1024)
	for {
		if es.closed.Load() {
			return
		}
		n, ph := lim.acquire()
		if es.closed.Load() {
			return
		}
		if n > len(buf) {
			n = len(buf)
		}
		k, err := conn.Read(buf[:n])
		if k > 0 {
			if werr := writeAll(conn, buf[:k]); werr != nil {
				es.errs.Add(1)
				return
			}
			lim.account(k, n, ph)
		}
		if err != nil {
			return
		}
	}
}

func (es *echoServer) udpLoop() {
	defer es.wg.Done()
	buf := make([]byte, 4096)
	for {
		n, src, err := es.udpConn.ReadFromUDP(buf)
		if err != nil {
			if es.closed.Load() {
				return
			}
			es.errs.Add(1)
			continue
		}
		if _, err := es.udpConn.WriteToUDP(buf[:n], src); err != nil {
			es.errs.Add(1)
			continue
		}
		es.udpPackets.Add(1)
	}
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// ---------- upstream helper: локальная заглушка служебного SOCKS5-входа ----------

func runUpstreamHelper(b64 string) int {
	log.SetPrefix("upstream: ")
	var cfg upstreamConfig
	if err := decodeCfg(b64, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b, _ := json.Marshal(upstreamReady{Error: err.Error()})
		fmt.Println(string(b))
		return 1
	}
	b, _ := json.Marshal(upstreamReady{Ready: true, Addr: ln.Addr().String()})
	fmt.Println(string(b))
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = ln.Close()
	}()
	var lim *echoLimiter
	if cfg.Throttle {
		// Лимитер выхода: замедляет только поток target→client; upload идёт
		// без ограничения, как и в сценарии throttle приёмника.
		lim = &echoLimiter{cfg: echoConfig{
			Throttle: true,
			Phase1Ms: cfg.Phase1Ms, Phase2Ms: cfg.Phase2Ms,
			Rate1Bps: cfg.Rate1Bps, Rate2Bps: cfg.Rate2Bps,
			Recover: cfg.Recover,
		}}
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return 0
		}
		go handleUpstreamConn(conn, cfg, lim)
	}
}

func handleUpstreamConn(conn net.Conn, cfg upstreamConfig, lim *echoLimiter) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	method, err := flowproxy.ReadGreeting(conn, true)
	if err != nil || method != 0x02 {
		return
	}
	if err := flowproxy.ReadUserPass(conn, conn, cfg.User, cfg.Pass); err != nil {
		return
	}
	req, err := flowproxy.ReadRequest(conn)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	zero := netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
	switch req.CMD {
	case 1: // CONNECT
		original := req.Addr.String()
		addr := original
		if rw := cfg.RewriteTCP[addr]; rw != "" {
			addr = rw
		}
		target, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			_ = flowproxy.WriteResponse(conn, 0x01, zero)
			return
		}
		if cfg.ConnectDelayMs > 0 {
			// Эмуляция большего RTT выхода: пауза до ответа CONNECT (серверная
			// сторона, не клиентская задержка).
			time.Sleep(time.Duration(cfg.ConnectDelayMs) * time.Millisecond)
		}
		if err := flowproxy.WriteResponse(conn, 0x00, zero); err != nil {
			target.Close()
			return
		}
		if lim != nil {
			useLim := lim
			for _, p := range cfg.ProbeTCP {
				if p == original {
					useLim = lim.cloneForProbe()
					break
				}
			}
			relayUpstreamThrottled(conn, target, useLim)
		} else {
			_, _ = flowproxy.Relay(context.Background(), conn, target)
		}
	case 3: // UDP ASSOCIATE
		serveUpstreamUDPAssociate(conn, cfg)
	default:
		_ = flowproxy.WriteResponse(conn, 0x07, zero)
	}
}

// relayUpstreamThrottled — двусторонняя пересылка выхода с лимитером на
// ответах цели (target→client); запросы клиента (client→target) без лимита.
func relayUpstreamThrottled(client, target net.Conn, lim *echoLimiter) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(target, client)
		if cw, ok := target.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		copyUpstreamLimited(client, target, lim)
		if cw, ok := client.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	_ = client.Close()
	_ = target.Close()
}

func copyUpstreamLimited(dst, src net.Conn, lim *echoLimiter) {
	buf := make([]byte, 64*1024)
	for {
		n, ph := lim.acquire()
		if n > len(buf) {
			n = len(buf)
		}
		k, err := src.Read(buf[:n])
		if k > 0 {
			werr := writeAll(dst, buf[:k])
			lim.account(k, n, ph)
			if werr != nil {
				return
			}
		} else {
			lim.account(0, n, ph)
		}
		if err != nil {
			return
		}
	}
}

func serveUpstreamUDPAssociate(conn net.Conn, cfg upstreamConfig) {
	udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_ = flowproxy.WriteResponse(conn, 0x01, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
		return
	}
	defer udpConn.Close()
	local, ok := udpConn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return
	}
	bound := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(local.Port))
	if err := flowproxy.WriteResponse(conn, 0x00, bound); err != nil {
		return
	}
	go func() {
		// Закрытие control-соединения завершает ассоциацию.
		_, _ = io.Copy(io.Discard, conn)
		_ = udpConn.Close()
	}()

	type targetState struct {
		mu     sync.Mutex
		conn   *net.UDPConn
		client *net.UDPAddr
		addr   netip.AddrPort
	}
	targets := map[netip.AddrPort]*targetState{}
	var tmu sync.Mutex
	buf := make([]byte, 65535)
	for {
		n, src, err := udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		packet := buf[:n]
		if n < 10 || packet[0] != 0 || packet[1] != 0 || packet[2] != 0 || packet[3] != 0x01 {
			continue
		}
		ip := netip.AddrFrom4([4]byte{packet[4], packet[5], packet[6], packet[7]})
		port := binary.BigEndian.Uint16(packet[8:10])
		target := netip.AddrPortFrom(ip, port)
		payload := packet[10:]

		tmu.Lock()
		ts := targets[target]
		if ts == nil && len(targets) < 128 {
			// Переписывание меняет только фактический адрес цели; заголовок
			// ответа клиенту строится по исходному target.
			actual := target
			if rw := cfg.RewriteUDP[target.String()]; rw != "" {
				if ap, perr := netip.ParseAddrPort(rw); perr == nil {
					actual = ap
				}
			}
			tc, derr := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(actual))
			if derr != nil {
				tmu.Unlock()
				continue
			}
			ts = &targetState{conn: tc, addr: target}
			targets[target] = ts
			go func(ts *targetState) {
				rb := make([]byte, 65535)
				for {
					k, rerr := ts.conn.Read(rb)
					if rerr != nil {
						return
					}
					out := make([]byte, 0, 10+k)
					out = append(out, 0, 0, 0, 0x01)
					a4 := ts.addr.Addr().As4()
					out = append(out, a4[:]...)
					var pb [2]byte
					binary.BigEndian.PutUint16(pb[:], ts.addr.Port())
					out = append(out, pb[:]...)
					out = append(out, rb[:k]...)
					ts.mu.Lock()
					cl := ts.client
					ts.mu.Unlock()
					if cl != nil {
						_, _ = udpConn.WriteToUDP(out, cl)
					}
				}
			}(ts)
		}
		tmu.Unlock()
		if ts == nil {
			continue
		}
		ts.mu.Lock()
		ts.client = src
		ts.mu.Unlock()
		if _, err := ts.conn.Write(payload); err != nil {
			continue
		}
	}
}
