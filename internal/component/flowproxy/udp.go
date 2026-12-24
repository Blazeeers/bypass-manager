package flowproxy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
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
	udpAvoidTTL        = 60 * time.Second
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

// errUDPCapacity distinguishes local UDP association capacity exhaustion from
// an upstream path failure; it must not be recorded as a failed policy path.
var errUDPCapacity = errors.New("UDP capacity")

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
	endReason, bindings := s.udpAssociateLoop(conn, udpConn, rec, req.Addr.Port(), time.Duration(idle)*time.Second)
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
	// Lease-потоки привязок закрываются после события ассоциации: старые
	// наблюдатели видят первым тот же FlowClose, что и раньше. Каждая привязка
	// закрывается ровно один раз со своим решением и причиной конца ассоциации.
	for _, b := range bindings {
		s.emit(Event{
			FlowID: b.FlowID, Epoch: epoch, UDP: true, Type: EventFlowClose, Target: b.Target, Upstream: b.Upstream,
			EndReason: endReason, Reason: endReason,
			Allowed: b.Allowed, DecisionReason: b.DecisionReason, Scope: b.Scope, PolicyRevision: b.PolicyRevision,
			FirstReplyAt: b.FirstReplyAt,
		})
	}
}

// udpDest — нормализованное назначение UDP-привязки: домен или IP плюс порт.
type udpDest struct {
	host string
	port uint16
}

func (d udpDest) String() string { return net.JoinHostPort(d.host, strconv.Itoa(int(d.port))) }

type udpAvoid struct {
	tag   string
	until time.Time
}

// udpAssociateLoop — цикл ассоциации: читает датграммы от клиента (loopback),
// валидирует источник и FRAG, пересылает на цель, возвращает ответ клиенту.
// Оценка окон вынесена в общий периодический проход: чтение идёт отдельной
// горутиной в канал, поэтому непрерывный трафик соседней цели не подавляет
// оценку молчания. Таблица привязок принадлежит только этому циклу.
type udpBindingRef struct {
	FlowID         uint64
	Target         string
	Upstream       string
	Allowed        []string
	DecisionReason string
	Scope          string
	PolicyRevision string
	FirstReplyAt   int64
}

func (s *Server) udpAssociateLoop(conn net.Conn, udpConn net.PacketConn, rec *flowRecord, requestedPort uint16, idle time.Duration) (reason string, refs []udpBindingRef) {
	epoch := rec.Epoch
	var ctrlClosed atomic.Bool
	done := make(chan struct{})
	defer close(done)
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

	type inbound struct {
		pkt []byte
		src net.Addr
	}
	packets := make(chan inbound, 64)
	go func() {
		storage := acquireDatagram()
		defer releaseDatagram(storage)
		b := storage[:]
		for {
			n, src, err := udpConn.ReadFrom(b)
			if err != nil {
				return
			}
			p := append([]byte(nil), b[:n]...)
			select {
			case packets <- inbound{pkt: p, src: src}:
			case <-done:
				return
			}
		}
	}()

	var alive atomic.Bool
	alive.Store(true)
	var client netip.AddrPort
	links := map[udpDest]*udpLink{}
	lastAttempt := map[udpDest]time.Time{}
	actionSent := map[udpDest]time.Time{}
	avoid := map[udpDest]udpAvoid{}
	var linkGen uint64

	var wg sync.WaitGroup
	// Every binding has its own ID, distinct from the association. retire
	// сериализован с горутиной ответов через deliverMu: FlowClose не может
	// обогнать FirstReply или увидеть FirstReplyAt=0, если ответ уже доставлен.
	retire := func(dest udpDest, l *udpLink, why string) {
		l.deliverMu.Lock()
		l.close()
		delete(links, dest)
		if s.opts.Decide != nil {
			s.emit(Event{
				FlowID: l.req.FlowID, Epoch: epoch, UDP: true, Type: EventFlowClose, Target: dest.String(), Upstream: l.upstream,
				EndReason: why, Reason: why,
				Allowed: cloneStrings(l.allowed), DecisionReason: l.decisionReason, Scope: l.scope, PolicyRevision: l.policyRevision,
				FirstReplyAt: l.firstReplyAt.Load(),
			})
		}
		l.deliverMu.Unlock()
	}
	defer func() {
		alive.Store(false)
		for _, l := range links {
			l.deliverMu.Lock()
			l.close()
			l.deliverMu.Unlock()
		}
		wg.Wait()
		for _, l := range links {
			if l.req.FlowID != 0 && s.opts.Decide != nil {
				refs = append(refs, udpBindingRef{
					FlowID: l.req.FlowID, Target: l.dest.String(), Upstream: l.upstream,
					Allowed: cloneStrings(l.allowed), DecisionReason: l.decisionReason, Scope: l.scope, PolicyRevision: l.policyRevision,
					FirstReplyAt: l.firstReplyAt.Load(),
				})
			}
		}
	}()

	deadline := time.Now().Add(idle)
	sweep := time.Now().Add(time.Second)
	// Do not push an overdue window into the future on every packet.
	timer := time.NewTicker(udpEpochPollPeriod)
	defer timer.Stop()
	// evaluate runs one periodic pass over every binding, independent of reads.
	evaluate := func(now time.Time) {
		for dest, l := range links {
			if l.closed.Load() {
				retire(dest, l, "closed")
				continue
			}
			if now.Before(deadline) && now.Sub(time.Unix(0, l.last.Load())) >= idle {
				retire(dest, l, "idle")
				continue
			}
			if l.state.Load() != udpHealthy {
				// One-way / unknown protocols: silence never confirms failure.
				l.sentWin.Store(0)
				l.replyWin.Store(0)
				l.windowEnd.Store(now.Add(l.windowDuration()).UnixNano())
				continue
			}
			end := time.Unix(0, l.windowEnd.Load())
			if now.Before(end) {
				continue
			}
			sent := l.sentWin.Swap(0)
			replied := l.replyWin.Swap(0)
			empty := l.emptyWindows.Load()
			switch {
			case sent == 0:
				empty = 0 // пауза сбрасывает серию
			case replied == 0:
				empty++
			default:
				empty = 0
			}
			l.emptyWindows.Store(empty)
			l.windowEnd.Store(now.Add(l.windowDuration()).UnixNano())
			if empty >= udpSuspectWindows {
				l.state.Store(udpSuspect)
				// Привязка остаётся рабочей до новой попытки приложения:
				// suspect не закрывает её и не отправляет данные по другом
				// выходу.
			}
		}
	}

	for {
		select {
		case <-timer.C:
			now := time.Now()
			if s.epoch() != epoch {
				return "epoch_changed", nil
			}
			if s.ctx.Err() != nil {
				return "server_closed", nil
			}
			if ctrlClosed.Load() {
				return "control_closed", nil
			}
			if !now.Before(sweep) {
				sweep = now.Add(time.Second)
				for k, v := range lastAttempt {
					if now.Sub(v) >= udpRetryCooldown {
						delete(lastAttempt, k)
					}
				}
				for k, v := range actionSent {
					if now.Sub(v) >= udpActionTTL {
						delete(actionSent, k)
					}
				}
				for k, v := range avoid {
					if !now.Before(v.until) {
						delete(avoid, k)
					}
				}
			}
			evaluate(now)
			for _, l := range links {
				if until := time.Unix(0, l.last.Load()).Add(idle); until.After(deadline) {
					deadline = until
				}
			}
			if !now.Before(deadline) {
				return "idle", refs
			}

			continue
		case in := <-packets:
			now := time.Now()
			if s.epoch() != epoch {
				return "epoch_changed", nil
			}
			buf := in.pkt
			n := len(buf)
			peer := in.src.(*net.UDPAddr).AddrPort()
			// Посторонний источник (не loopback, не control-порт или не
			// зарегистрированный клиент) отбрасывается.
			if !isLoopbackAddr(in.src) || requestedPort != 0 && peer.Port() != requestedPort || client.IsValid() && peer != client {

				continue
			}
			packet := buf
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
			if domain != "" && (len(domain) > 253 || strings.ContainsAny(domain, "\x00 \t\r\n")) {

				continue
			}
			host := domain
			if host == "" {
				host = target.Addr().String()
			}
			dest := udpDest{host: host, port: target.Port()}
			payloadLen := rd.Len()
			client = peer
			rec.setTarget(dest.String())
			l := links[dest]
			if l != nil {
				if l.closed.Load() {
					retire(dest, l, "closed")
					l = nil
				} else if now.Sub(time.Unix(0, l.last.Load())) >= idle {
					retire(dest, l, "idle")
					l = nil
				}
			}
			if l != nil && l.state.Load() == udpSuspect {
				// Подтверждённая тишина: при новой попытке приложения
				// отказавший выход исключается на cooldown, решение
				// запрашивается у политики заново.
				avoid[dest] = udpAvoid{tag: l.upstream, until: now.Add(udpAvoidTTL)}
				if s.opts.Decide != nil {
					s.emit(Event{
						FlowID: l.req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: dest.String(),
						Upstream: l.upstream, Reason: "udp_suspect", DecisionReason: l.decisionReason,
						Allowed: cloneStrings(l.allowed), Scope: l.scope, PolicyRevision: l.policyRevision,
						Err: "udp destination stopped replying",
					})
				}
				retire(dest, l, "udp_suspect")
				l = nil
			}
			if l == nil {
				if len(links) >= 128 || len(lastAttempt) >= 1024 || len(avoid) >= 1024 {

					continue
				}
				// Ограничение частоты новых попыток на назначение: пакеты
				// пользователя не повторяются и не дублируются по выходам.
				if prev, ok := lastAttempt[dest]; ok && now.Sub(prev) < udpRetryCooldown {

					continue
				}
				lastAttempt[dest] = now
				av := ""
				if a, ok := avoid[dest]; ok {
					if now.Before(a.until) {
						av = a.tag
					} else {
						delete(avoid, dest)
					}
				}
				linkGen++
				bindingID := rec.FlowID
				if s.opts.Decide != nil {
					bindingID = s.flowSeq.Add(1)
				}
				req := Request{CMD: cmdUDPAssociate, Addr: target, Domain: domain, FlowID: bindingID, Avoid: av}
				opened, tag, capacity := s.openUDPForRequest(req, rec, epoch, actionSent, now)
				if opened == nil {
					if capacity {
						// A local capacity rejection must not poison the per-destination
						// retry cooldown: once capacity is freed the next packet may bind.
						delete(lastAttempt, dest)
					}

					continue
				}
				opened.gen = linkGen
				opened.epoch = epoch
				opened.dest = dest
				opened.upstream = tag
				opened.req = req
				opened.state.Store(udpRecovering)
				opened.windowEnd.Store(now.Add(udpMinWindow).UnixNano())
				opened.last.Store(now.UnixNano())
				l = opened
				links[dest] = l
				rec.setUpstream(tag)
				if s.opts.Decide != nil {
					s.emit(Event{
						FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectOK,
						Target: dest.String(), Upstream: tag,
						Allowed: cloneStrings(opened.allowed), DecisionReason: opened.decisionReason,
						Scope: opened.scope, PolicyRevision: opened.policyRevision,
					})
				}
				tagCopy := tag
				wg.Go(func() {
					defer func() {
						l.deliverMu.Lock()
						l.close()
						l.deliverMu.Unlock()
					}()
					_, _ = io.Copy(io.Discard, l.control)
				})
				wg.Go(func() {
					defer l.close()
					storage := acquireDatagram()
					defer releaseDatagram(storage)
					b := storage[:]
					for {
						count, err := l.data.Read(b)
						if err != nil {
							return
						}
						if !alive.Load() || l.closed.Load() {
							return
						}
						if count < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
							continue
						}
						cr := bytes.NewReader(b[4:count])
						from, name, err := readAddr(cr, b[3])
						if err != nil || from.Port() != target.Port() ||
							(domain == "" && from != target) ||
							(name != "" && !strings.EqualFold(name, domain)) ||
							(name == "" && domain != "" && from.Addr().IsUnspecified()) {
							continue
						}
						// Поздний ответ старой привязки отсекается её closed, а
						// доставка/FirstReply/закрытие сериализуются deliverMu:
						// FlowClose не обгонит уже доставленный ответ.
						l.deliverMu.Lock()
						if !alive.Load() || l.closed.Load() {
							l.deliverMu.Unlock()
							return
						}
						if _, err := udpConn.WriteTo(b[:count], in.src); err != nil {
							l.deliverMu.Unlock()
							return
						}
						nowNs := time.Now().UnixNano()
						// Метка раньше счётчика: увидевший новый счётчик
						// гарантированно видит и время.
						rec.stats.LastTX.Store(nowNs)
						rec.stats.TX.Add(int64(cr.Len()))
						rec.udpTX.Add(1)
						rec.firstReply.CompareAndSwap(0, nowNs)
						l.last.Store(nowNs)
						l.replies.Add(1)
						l.replyWin.Add(1)
						l.lastReply.Store(nowNs)
						l.emptyWindows.Store(0)
						if prev := l.lastOut.Load(); prev > 0 && nowNs > prev {
							d := nowNs - prev
							old := l.srttNs.Load()
							if old == 0 {
								l.srttNs.Store(d)
							} else {
								l.srttNs.Store((7*old + d) / 8)
							}
						}
						if l.state.Swap(udpHealthy) != udpHealthy {
							l.windowEnd.Store(nowNs + l.windowDuration().Nanoseconds())
						}
						if l.first.CompareAndSwap(false, true) {
							l.firstReplyAt.Store(nowNs)
							rec.txMu.Lock()
							// Решение — снимок конкретной привязки, а не последнее
							// решение ассоциации: у целей в одной ассоциации
							// политики разные.
							allowed := cloneStrings(l.allowed)
							decisionReason, scope, policyRevision := l.decisionReason, l.scope, l.policyRevision
							s.emit(Event{
								FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventFirstReply,
								Target: dest.String(), Upstream: tagCopy,
								RX: rec.stats.RX.Load(), TX: rec.stats.TX.Load(),
								UDPRX: rec.udpRX.Load(), UDPTX: rec.udpTX.Load(),
								FirstReplyAt: nowNs, LastActivity: nowNs,
								Allowed: allowed, DecisionReason: decisionReason,
								Scope: scope, PolicyRevision: policyRevision,
							})
							rec.txMu.Unlock()
						}
						l.deliverMu.Unlock()
					}
				})
			}
			rec.txMu.Lock()
			if _, err = l.data.Write(packet); err != nil {
				rec.txMu.Unlock()
				// Транспортный отказ подтверждает недоступность выхода: пакет
				// не переигрывается, следующая новая попытка приложения
				// откроет привязку заново и получит цепочку заново.
				l.state.Store(udpFailed)
				avoid[dest] = udpAvoid{tag: l.upstream, until: now.Add(udpAvoidTTL)}
				retire(dest, l, "transport_error")
				lastAttempt[dest] = now
				s.emit(Event{FlowID: l.req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError,
					Target: dest.String(), Upstream: l.upstream, Reason: "transport_error", Err: "udp write failed"})

				continue
			}
			nowNs := now.UnixNano()
			// Метка раньше счётчика: увидевший новый счётчик
			// гарантированно видит и время.
			rec.stats.LastRX.Store(nowNs)
			rec.stats.RX.Add(int64(payloadLen))
			rec.udpRX.Add(1)
			l.last.Store(nowNs)
			l.sent.Add(1)
			l.sentWin.Add(1)
			l.lastOut.Store(nowNs)
			rec.txMu.Unlock()
			deadline = now.Add(idle)

		}
	}
}

func (l *udpLink) windowDuration() time.Duration {
	srtt := time.Duration(l.srttNs.Load())
	if srtt <= 0 {
		return udpMinWindow
	}
	w := 4 * srtt
	if w < udpMinWindow {
		w = udpMinWindow
	}
	if w > udpMaxWindow {
		w = udpMaxWindow
	}

	return w
}

// openUDPForRequest выбирает вход для UDP-назначения: при Decide — только
// разрешённые пути (Primary затем Allowed), без безусловного резерва; при
// старом Route — один тег. Отказы Decide сопровождаются EventConnectError и
// routing.action_required (для жёсткого запрета — без allow_once).
func (s *Server) openUDPForRequest(req Request, rec *flowRecord, epoch uint64, actionSent map[udpDest]time.Time, now time.Time) (*udpLink, string, bool) {
	target := reqAddr(req)
	host, _, _ := net.SplitHostPort(target)
	dest := udpDest{host: host, port: req.Addr.Port()}
	if req.Domain != "" {
		dest.port = req.Addr.Port()
	}
	if s.opts.Decide != nil {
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
				FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: target,
				Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: reason,
			})
			// Запрещённый переход: одно уведомление на назначение за TTL.
			if prev, ok := actionSent[dest]; !ok || now.Sub(prev) >= udpActionTTL {
				if len(actionSent) >= 1024 && !ok {
					return nil, "", false
				}
				actionSent[dest] = now
				actions := []string{"allow_once", "keep_blocked"}
				if decision.Strict || decision.Reason == "blocked" || decision.Reason == "strict_block" {
					actions = []string{"keep_blocked"}
				}
				s.emit(Event{
					FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventActionRequired, Target: target,
					Allowed: allowed, Reason: reason, DecisionReason: decision.Reason, RuleID: decision.Scope,
					Actions: actions, TTLMS: udpActionTTL.Milliseconds(),
					Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: reason,
				})
			}
			return nil, "", false
		}
		var lastErr error
		capacityBlocked := false
		for i, cand := range attempts {
			if !s.candidateAllowed(req, cand, true, i > 0) {
				lastErr = fmt.Errorf("flowproxy: вход %s недоступен", cand)
				s.emit(Event{
					FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectSkipped, Target: target, Upstream: cand,
					Allowed: allowed, Reason: "upstream_unauthorized", DecisionReason: decision.Reason,
					Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
				})
				continue
			}
			up, ok := s.opts.Upstreams[cand]
			if !ok {
				lastErr = fmt.Errorf("flowproxy: неизвестный вход %s", cand)
			} else {
				l, err := s.openUDP(up)
				if err == nil {
					l.allowed = cloneStrings(allowed)
					l.decisionReason = decision.Reason
					l.scope = decision.Scope
					l.policyRevision = decision.PolicyRevision
					return l, cand, false
				}
				lastErr = err
				if errors.Is(err, errUDPCapacity) {
					capacityBlocked = true
					break
				}
			}
			reason := decision.Reason
			if reason == "" {
				reason = "connect_failed"
			}
			s.emit(Event{
				FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectError, Target: target, Upstream: cand,
				Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
			})
		}
		curErr := ""
		if lastErr != nil {
			curErr = lastErr.Error()
		}
		if capacityBlocked {
			// Local capacity rejection is neither a failed candidate nor a
			// destination-path failure: emit an untagged skip and close the
			// binding reservation cleanly so no tagged failure observation or
			// policy penalty is recorded.
			s.emit(Event{
				FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventConnectSkipped, Target: target,
				Allowed: allowed, Reason: "udp_capacity", DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: curErr,
			})
			s.emit(Event{
				FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventFlowClose, Target: target,
				EndReason: "udp_capacity", Reason: "udp_capacity",
				Allowed: allowed, DecisionReason: decision.Reason, Scope: decision.Scope, PolicyRevision: decision.PolicyRevision,
				Err: curErr,
			})
			return nil, "", true
		}
		s.emit(Event{
			FlowID: req.FlowID, Epoch: epoch, UDP: true, Type: EventFlowClose, Target: target,
			EndReason: "connect_failed", Reason: "connect_failed",
			Allowed: allowed, DecisionReason: decision.Reason, Scope: decision.Scope, PolicyRevision: decision.PolicyRevision,
			Err: curErr,
		})
		return nil, "", false
	}
	tag, err := s.opts.Route(req)
	if err != nil {
		return nil, "", false
	}
	up, ok := s.opts.Upstreams[tag]
	if !ok {
		return nil, "", false
	}
	l, err := s.openUDP(up)
	if err != nil {
		return nil, "", false
	}
	rec.setAllowed([]string{tag})
	l.allowed = []string{tag}
	return l, tag, false
}

type udpLink struct {
	control net.Conn
	data    *net.UDPConn
	last    atomic.Int64
	closed  atomic.Bool
	owner   *Server
	// Состояние достижимости назначения: unknown → healthy по первому
	// корректному ответу; suspect после трёх пустых окон с новым спросом;
	// failed только при транспортной ошибке. suspect не закрывает привязку.
	state        atomic.Int32
	sent         atomic.Int64
	replies      atomic.Int64
	lastReply    atomic.Int64
	lastOut      atomic.Int64
	emptyWindows atomic.Int32
	// windowEnd/sentWin/replyWin/srttNs — окно измерения; пишет
	// только владелец таблицы (кроме replyWin/srttNs из горутины ответов).
	windowEnd atomic.Int64
	sentWin   atomic.Int64
	replyWin  atomic.Int64
	srttNs    atomic.Int64
	gen       uint64
	epoch     uint64
	dest      udpDest
	upstream  string
	req       Request
	first     atomic.Bool
	// deliverMu сериализует доставку ответа клиенту/FirstReply с закрытием и
	// FlowClose привязки (retire).
	deliverMu sync.Mutex
	// Снимок решения политики конкретной привязки (пишется при открытии до
	// запуска горутин, далее только читается).
	allowed        []string
	decisionReason string
	scope          string
	policyRevision string
	firstReplyAt   atomic.Int64
}

func (l *udpLink) close() {
	if l.closed.CompareAndSwap(false, true) {
		l.control.Close()
		l.data.Close()
		l.owner.udpCount.Add(-1)
	}
}
func (s *Server) openUDP(up UpstreamConfig) (*udpLink, error) {
	limit := int64(s.opts.MaxUDP)
	if limit <= 0 {
		limit = 512
	}
	if s.udpCount.Add(1) > limit {
		s.udpCount.Add(-1)
		return nil, errUDPCapacity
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
