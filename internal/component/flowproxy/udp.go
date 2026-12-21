package flowproxy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// UDP-параметры ассоциации (план §4).
const (
	udpRespTimeout     = 2 * time.Second // предел ожидания ответа цели
	udpMaxDatagram     = 65535
	defaultUDPIdleSec  = 120
	udpEpochPollPeriod = 250 * time.Millisecond // проверка смены поколения при простое
	udpSuspectWindows  = 3                      // пустых окон до suspect
	udpMinWindow       = 2 * time.Second
	udpMaxWindow       = 10 * time.Second
	udpRetryCooldown   = time.Second
	udpActionTTL       = 30 * time.Second
)

// Состояния привязки UDP-назначения.
const (
	udpUnknown int32 = iota
	udpHealthy
	udpSuspect
	udpFailed
	udpRecovering
)

// udpFragDropped — счётчик отброшенных фрагментированных датграмм (FRAG != 0).
var udpFragDropped atomic.Int64

// UDPFragDropped — число отброшенных FRAG != 0 (для тестов и метрик).
func UDPFragDropped() int64 { return udpFragDropped.Load() }

// handleUDPAssociate обслуживает UDP ASSOCIATE: создаёт loopback UDP-сокет,
// отвечает адресом, держит ассоциацию до закрытия control-соединения, смены
// поколения или простоя. Блокирует до завершения ассоциации.
func (s *Server) handleUDPAssociate(conn net.Conn, req Request) {
	idle := s.opts.UDPIdleSeconds
	if idle <= 0 {
		idle = defaultUDPIdleSec
	}
	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		return
	}
	defer udpConn.Close()
	udpAddr, ok := udpConn.LocalAddr().(*net.UDPAddr)
	if !ok {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		return
	}
	bound := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(udpAddr.Port))
	if err := WriteResponse(conn, repSuccess, bound); err != nil {
		return
	}

	epoch := s.epoch()
	flowID := s.flowSeq.Add(1)
	target := reqAddr(req)
	rec := s.addFlow(flowID, epoch, true, target, time.Now(), nil, "", "", "")
	s.emit(Event{FlowID: flowID, Epoch: epoch, UDP: true, Type: EventFlowOpen, Target: target})
	endReason := s.udpAssociateLoop(conn, udpConn, rec, req.Addr.Port(), time.Duration(idle)*time.Second)
	_ = udpConn.Close()
	s.removeFlow(flowID)

	stats := rec.stats
	rec.mu.Lock()
	allowed := cloneStrings(rec.allowed)
	upstream := rec.upstream
	targetNow := rec.target
	decisionReason, scope, policyRevision := rec.decisionReason, rec.scope, rec.policyRevision
	rec.mu.Unlock()
	firstReply := rec.firstReply.Load()
	s.emit(Event{
		FlowID: flowID, Epoch: epoch, UDP: true, Type: EventFlowClose,
		Target: targetNow, Upstream: upstream,
		RX: stats.RX.Load(), TX: stats.TX.Load(),
		UDPRX: rec.udpRX.Load(), UDPTX: rec.udpTX.Load(),
		FirstReplyAt: firstReply,
		LastActivity: lastActive(firstReply, stats.LastRX.Load(), stats.LastTX.Load()),
		EndReason:    endReason, Reason: endReason,
		Allowed: allowed, DecisionReason: decisionReason,
		Scope: scope, PolicyRevision: policyRevision,
	})
}

// udpAssociateLoop — цикл ассоциации: читает датграммы от клиента (loopback),
// валидирует источник и FRAG, пересылает на цель, возвращает ответ клиенту.
// Завершается при закрытии control-соединения, смене поколения или простое
// idle; возвращает причину завершения.
func (s *Server) udpAssociateLoop(conn net.Conn, udpConn net.PacketConn, rec *flowRecord, requestedPort uint16, idle time.Duration) string {
	epoch := rec.Epoch
	// Control-watcher: закрытие TCP control очищает ассоциацию. Закрытие
	// UDP-сокета разблокирует ReadFrom главного цикла (иначе он висит до
	// истечения idle-deadline).
	var ctrlClosed atomic.Bool
	go func() {
		buf := make([]byte, 1)
		for {
			if _, err := conn.Read(buf); err != nil {
				ctrlClosed.Store(true)
				_ = udpConn.Close()
				return
			}
		}
	}()

	var alive atomic.Bool
	alive.Store(true)

	var client netip.AddrPort
	links := map[Request]*udpLink{}
	gens := map[Request]*atomic.Uint64{}
	lastAttempt := map[Request]time.Time{}
	actionSent := map[Request]time.Time{}
	var linkGen uint64
	var wg sync.WaitGroup
	defer func() {
		alive.Store(false)
		for _, l := range links {
			l.close()
		}
		wg.Wait()
	}()
	buf := make([]byte, udpMaxDatagram)
	deadline := time.Now().Add(idle)
	sweep := deadline
	for {
		now := time.Now()
		readDeadline := deadline
		if poll := now.Add(udpEpochPollPeriod); poll.Before(readDeadline) {
			readDeadline = poll
		}
		_ = udpConn.SetReadDeadline(readDeadline)
		n, src, err := udpConn.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				now = time.Now()
				if s.epoch() != epoch {
					return "epoch_changed"
				}
				if s.ctx.Err() != nil {
					return "server_closed"
				}
				if ctrlClosed.Load() {
					return "control_closed"
				}
				for k, link := range links {
					if until := time.Unix(0, link.last.Load()).Add(idle); until.After(deadline) {
						deadline = until
					}
					// Одиночное молчание не считается отказом: после
					// продолжающегося спроса (исходящие есть, ответов нет)
					// три пустых окна max(2с, 4×RTT) → suspect, и только
					// новая попытка приложения пробует альтернативу.
					if link.state.Load() == udpHealthy && link.sent.Load() > link.replies.Load() {
						lastIn := link.lastReply.Load()
						if lastIn == 0 {
							lastIn = link.lastOut.Load()
						}
						win := link.window
						if win <= 0 {
							win = udpMinWindow
						}
						if lastIn != 0 && now.Sub(time.Unix(0, lastIn)) >= win*time.Duration(link.emptyWindows.Load()+1) {
							if link.emptyWindows.Add(1) >= udpSuspectWindows {
								link.state.Store(udpSuspect)
								link.close()
								delete(links, k)
								s.emit(Event{FlowID: rec.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: reqAddr(k), Reason: "udp_suspect", DecisionReason: "udp_suspect", Err: "no replies after repeated demand"})
								lastAttempt[k] = now
								continue
							}
						}
					}
				}
				if !now.Before(deadline) {
					return "idle"
				}
				continue
			}
			switch {
			case s.ctx.Err() != nil:
				return "server_closed"
			case ctrlClosed.Load():
				return "control_closed"
			case s.epoch() != epoch:
				return "epoch_changed"
			default:
				return "closed"
			}
		}
		now = time.Now()
		if s.epoch() != epoch {
			return "epoch_changed"
		}
		peer := src.(*net.UDPAddr).AddrPort()
		// Посторонний источник (не loopback, не control-порт или не
		// зарегистрированный клиент) отбрасывается.
		if !isLoopbackAddr(src) || requestedPort != 0 && peer.Port() != requestedPort || client.IsValid() && peer != client {
			continue
		}
		packet := buf[:n]
		if n < 4 || packet[0] != 0 || packet[1] != 0 {
			continue
		}
		if packet[2] != 0 {
			udpFragDropped.Add(1)
			continue
		}
		rd := bytes.NewReader(packet[4:])
		target, domain, err := readAddr(rd, packet[3])
		if err != nil || target.Port() == 0 {
			continue
		}
		payloadLen := rd.Len()
		client = peer
		req := Request{CMD: cmdUDPAssociate, Addr: target, Domain: domain}
		rec.setTarget(reqAddr(req))
		if !now.Before(sweep) {
			sweep = now.Add(min(idle, time.Second))
			for k, l := range links {
				if l.closed.Load() || now.Sub(time.Unix(0, l.last.Load())) >= idle {
					l.close()
					delete(links, k)
				}
			}
		}
		l := links[req]
		if l != nil && (l.closed.Load() || now.Sub(time.Unix(0, l.last.Load())) >= idle) {
			l.close()
			delete(links, req)
			l = nil
		}
		if l == nil {
			if len(links) >= 128 {
				continue
			}
			// Ограничение частоты новых попыток на назначение: пакеты
			// пользователя не повторяются и не дублируются по выходам.
			if !lastAttempt[req].IsZero() && now.Sub(lastAttempt[req]) < udpRetryCooldown {
				continue
			}
			lastAttempt[req] = now
			linkGen++
			opened, tag := s.openUDPForRequest(req, rec, epoch, actionSent, now)
			if opened == nil {
				continue
			}
			opened.gen = linkGen
			opened.state.Store(udpRecovering)
			opened.window = udpMinWindow
			genPtr := gens[req]
			if genPtr == nil {
				genPtr = &atomic.Uint64{}
				gens[req] = genPtr
			}
			genPtr.Store(linkGen)
			l = opened
			links[req] = l
			rec.setUpstream(tag)
			tagCopy := tag
			reqCopy := req
			targetCopy, domainCopy := target, domain
			wg.Go(func() { defer l.close(); _, _ = io.Copy(io.Discard, l.control) })
			wg.Go(func() {
				defer l.close()
				b := make([]byte, udpMaxDatagram)
				first := true
				for {
					count, err := l.data.Read(b)
					if err != nil {
						return
					}
					if !alive.Load() || l.closed.Load() || genPtr.Load() != l.gen {
						return
					}
					if count < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
						continue
					}
					cr := bytes.NewReader(b[4:count])
					from, name, err := readAddr(cr, b[3])
					if err != nil || from.Port() != targetCopy.Port() || domainCopy == "" && from != targetCopy || name != "" && name != domainCopy {
						continue
					}
					// Без действующей ассоциации внешние датаграммы не
					// пересылаются клиенту. Поздний ответ старого выхода
					// отсекается по поколению привязки.
					if !alive.Load() || l.closed.Load() || genPtr.Load() != l.gen {
						return
					}
					if _, err := udpConn.WriteTo(b[:count], src); err != nil {
						return
					}
					nowNs := time.Now().UnixNano()
					rec.stats.TX.Add(int64(cr.Len()))
					rec.stats.LastTX.Store(nowNs)
					rec.udpTX.Add(1)
					rec.firstReply.CompareAndSwap(0, nowNs)
					l.last.Store(nowNs)
					// Первый корректный ответ подтверждает двустороннюю
					// связь; успешный WriteTo — только отправку.
					l.replies.Add(1)
					l.lastReply.Store(nowNs)
					l.emptyWindows.Store(0)
					l.state.Store(udpHealthy)
					if first {
						first = false
						rec.txMu.Lock()
						rec.mu.Lock()
						allowed := cloneStrings(rec.allowed)
						decisionReason, scope, policyRevision := rec.decisionReason, rec.scope, rec.policyRevision
						rec.mu.Unlock()
						s.emit(Event{
							FlowID: rec.FlowID, Epoch: epoch, UDP: true, Type: EventFirstReply,
							Target: reqAddr(reqCopy), Upstream: tagCopy,
							RX: rec.stats.RX.Load(), TX: rec.stats.TX.Load(),
							UDPRX: rec.udpRX.Load(), UDPTX: rec.udpTX.Load(),
							FirstReplyAt: nowNs, LastActivity: nowNs,
							Allowed: allowed, DecisionReason: decisionReason,
							Scope: scope, PolicyRevision: policyRevision,
						})
						rec.txMu.Unlock()
					}
				}
			})
		}
		rec.txMu.Lock()
		if _, err = l.data.Write(packet); err != nil {
			rec.txMu.Unlock()
			// Транспортный отказ подтверждает недоступность выхода: пакет
			// не переигрывается, следующая новая попытка приложения откроет
			// привязку заново (и получит разрешённую цепочку заново).
			l.state.Store(udpFailed)
			l.close()
			delete(links, req)
			lastAttempt[req] = now
			continue
		}
		nowNs := now.UnixNano()
		rec.stats.RX.Add(int64(payloadLen))
		rec.stats.LastRX.Store(nowNs)
		rec.udpRX.Add(1)
		l.last.Store(nowNs)
		l.sent.Add(1)
		l.lastOut.Store(nowNs)
		rec.txMu.Unlock()
		deadline = now.Add(idle)
	}
}

// openUDPForRequest выбирает вход для UDP-назначения: при Decide — только
// разрешённые пути (Primary затем Allowed), без безусловного резерва; при
// старом Route — один тег. Отказы Decide сопровождаются EventConnectError.
func (s *Server) openUDPForRequest(req Request, rec *flowRecord, epoch uint64, actionSent map[Request]time.Time, now time.Time) (*udpLink, string) {
	target := reqAddr(req)
	if s.opts.Decide != nil {
		req.FlowID = rec.FlowID
		decision := s.opts.Decide(req)
		allowed := decisionAllowed(decision)
		attempts := decisionAttempts(decision)
		rec.setDecision(decision, allowed)
		if len(allowed) == 0 || len(attempts) == 0 {
			reason := decision.Reason
			if reason == "" {
				reason = "no allowed paths"
			}
			s.emit(Event{
				FlowID: rec.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: target,
				Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: reason,
			})
			// Запрещённый переход: одно уведомление на назначение за TTL.
			if prev, ok := actionSent[req]; !ok || now.Sub(prev) >= udpActionTTL {
				if actionSent != nil {
					actionSent[req] = now
				}
				s.emit(Event{
					FlowID: rec.FlowID, Epoch: epoch, UDP: true, Type: EventActionRequired, Target: target,
					Allowed: allowed, Reason: reason, DecisionReason: decision.Reason, RuleID: decision.Scope,
					Actions: []string{"allow_once", "keep_blocked"}, TTLMS: udpActionTTL.Milliseconds(),
					Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: reason,
				})
			}
			return nil, ""
		}
		var lastErr error
		for _, cand := range attempts {
			up, ok := s.opts.Upstreams[cand]
			if !ok {
				lastErr = fmt.Errorf("flowproxy: неизвестный вход %s", cand)
			} else {
				l, err := s.openUDP(up)
				if err == nil {
					return l, cand
				}
				lastErr = err
			}
			reason := decision.Reason
			if reason == "" {
				reason = "connect_failed"
			}
			s.emit(Event{
				FlowID: rec.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: target, Upstream: cand,
				Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
			})
		}
		return nil, ""
	}
	tag, err := s.opts.Route(req)
	if err != nil {
		return nil, ""
	}
	up, ok := s.opts.Upstreams[tag]
	if !ok {
		return nil, ""
	}
	l, err := s.openUDP(up)
	if err != nil {
		return nil, ""
	}
	rec.setAllowed([]string{tag})
	return l, tag
}

type udpLink struct {
	control net.Conn
	data    *net.UDPConn
	last    atomic.Int64
	closed  atomic.Bool
	owner   *Server
	// Состояние достижимости назначения: unknown → healthy по первому
	// корректному ответу; suspect/failed после подтверждённого отказа.
	state        atomic.Int32
	sent         atomic.Int64
	replies      atomic.Int64
	lastReply    atomic.Int64
	lastOut      atomic.Int64
	emptyWindows atomic.Int32
	window       time.Duration
	gen          uint64
}

func (l *udpLink) close() {
	if l.closed.CompareAndSwap(false, true) {
		l.control.Close()
		l.data.Close()
		l.owner.udpCount.Add(-1)
	}
}
func (s *Server) openUDP(up UpstreamConfig) (*udpLink, error) {
	if s.udpCount.Add(1) > 512 {
		s.udpCount.Add(-1)
		return nil, errors.New("UDP capacity")
	}
	ok := false
	defer func() {
		if !ok {
			s.udpCount.Add(-1)
		}
	}()
	c, err := openControl(s.ctx, s.opts.Dialer, up)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err = c.Write(WriteRequestBytes(cmdUDPAssociate, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))); err != nil {
		return nil, err
	}
	rep, bound, err := ReadResponse(c)
	if err != nil || rep != repSuccess || bound.Port() == 0 {
		return nil, errors.New("UDP association refused")
	}
	if bound.Addr().IsUnspecified() {
		bound = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), bound.Port())
	}
	if !bound.Addr().IsLoopback() {
		return nil, errors.New("nonlocal UDP relay")
	}
	_ = c.SetDeadline(time.Time{})
	data, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		return nil, err
	}
	ok = true
	return &udpLink{control: c, data: data, owner: s}, nil
}

func parseUDPDatagram(b []byte) (netip.AddrPort, []byte, byte, error) {
	if len(b) < 4 {
		return netip.AddrPort{}, nil, 0, errors.New("короткий UDP-заголовок")
	}
	// RSV (2 байта) = 0, FRAG (1 байт).
	if b[0] != 0 || b[1] != 0 {
		return netip.AddrPort{}, nil, 0, errors.New("неверный RSV")
	}
	frag := b[2]
	atyp := b[3]
	rest := b[4:]
	var addr netip.Addr
	switch atyp {
	case atypIPv4:
		if len(rest) < 4+2 {
			return netip.AddrPort{}, nil, frag, errors.New("короткий IPv4")
		}
		a, ok := netip.AddrFromSlice(rest[:4])
		if !ok {
			return netip.AddrPort{}, nil, frag, errors.New("неверный IPv4")
		}
		addr = a.Unmap()
		port := binary.BigEndian.Uint16(rest[4:6])
		return netip.AddrPortFrom(addr, port), rest[6:], frag, nil
	case atypIPv6:
		if len(rest) < 16+2 {
			return netip.AddrPort{}, nil, frag, errors.New("короткий IPv6")
		}
		a, ok := netip.AddrFromSlice(rest[:16])
		if !ok {
			return netip.AddrPort{}, nil, frag, errors.New("неверный IPv6")
		}
		port := binary.BigEndian.Uint16(rest[16:18])
		return netip.AddrPortFrom(a, port), rest[18:], frag, nil
	case atypDomain:
		// Доменная цель: пересылка не реализована (обратный DNS запрещён,
		// резолвер — на уровне движка). Отклоняем с ошибкой.
		return netip.AddrPort{}, nil, frag, errors.New("доменная цель: пересылка не реализована")
	}
	return netip.AddrPort{}, nil, frag, errors.New("неизвестный ATYP")
}

// buildUDPResponseHeader формирует заголовок SOCKS UDP-ответа (RSV, FRAG=0,
// ATYP, ADDR, PORT) для возврата клиенту.
func buildUDPResponseHeader(target netip.AddrPort) []byte {
	addr := target.Addr()
	var b []byte
	if addr.Is4() {
		b = append(b, 0, 0, 0, atypIPv4)
	} else {
		b = append(b, 0, 0, 0, atypIPv6)
	}
	b = append(b, addr.AsSlice()...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], target.Port())
	b = append(b, pb[:]...)
	return b
}

// isLoopbackAddr — источник из loopback-диапазона.
func isLoopbackAddr(addr net.Addr) bool {
	udpAddr, ok := addr.(*net.UDPAddr)
	if !ok {
		return false
	}
	return udpAddr.IP.IsLoopback()
}
