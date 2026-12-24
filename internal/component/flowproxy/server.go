package flowproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// netipAddrPort — нулевой AddrPort для ответа (bound-адрес служебного входа
// клиенту не сообщается).
func netipAddrPort() netip.AddrPort {
	return netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
}

// EventType — тип события пересылки (узкий локальный интерфейс, план §1.3).
type EventType string

const (
	EventFlowOpen       EventType = "open"
	EventFlowClose      EventType = "close"
	EventConnectOK      EventType = "connect_ok"
	EventConnectError   EventType = "connect_error"
	EventConnectSkipped EventType = "connect_skipped"
	EventFirstReply     EventType = "first_reply"
	EventAuthRejected   EventType = "auth_rejected"
	EventActionRequired EventType = "routing.action_required"
)

// Event — событие пересылки для наблюдателя. Времена FirstReplyAt,
// LastActivity — unixnano (0 = не было). Для UDP RX/TX — полезные байты без
// SOCKS-заголовка, UDPRX/UDPTX — число дейтаграмм (RX: клиент→цель,
// TX: цель→клиент). Reason/DecisionReason/Scope/PolicyRevision/Allowed
// перенесены из RouteDecision (план §5.6, §8).
type Event struct {
	FlowID         uint64
	Epoch          uint64
	UDP            bool
	Type           EventType
	Target         string // host:port назначения (без секретов)
	Upstream       string // тег выбранного входа
	RX, TX         int64
	UDPRX, UDPTX   int64
	FirstReplyAt   int64
	LastActivity   int64
	EndReason      string
	Allowed        []string
	Reason         string
	DecisionReason string
	Scope          string
	PolicyRevision string
	Err            string
	RuleID         string
	Actions        []string
	TTLMS          int64
}

// RouteFunc — выбор входа для назначения. Возвращает тег входа из
// Upstreams. Ошибки (нет допустимого пути) означают отказ соединения.
type RouteFunc func(req Request) (string, error)

// RouteDecision — решение о маршруте с разрешённым набором путей (план
// §5.6). Пустой Allowed означает отказ. Primary учитывается только если
// входит в Allowed; иначе порядок попыток — Allowed как есть.
type RouteDecision struct {
	Primary        string
	Allowed        []string
	Reason         string
	Confidence     float64
	ValidUntil     time.Time
	PolicyRevision string
	Generation     uint64
	Scope          string
	// Strict — жёсткий запрет (blocked / VPN-only без исключений): одноразовое
	// разрешение allow_once такому правилу не предлагается.
	Strict bool
}

// DecideFunc — политика маршрута нового вида. Если ServerOptions.Decide
// задан, он полностью заменяет Route и Fallback: движок пробует только
// пути из Allowed (Primary первым), безусловного резерва на proxy нет.
type DecideFunc func(req Request) RouteDecision

// ServerOptions — параметры SOCKS5-сервера ядра.
type ServerOptions struct {
	Epoch func() uint64
	// ListenAddr адрес прослушивания (только 127.0.0.1; порт 0 — свободный).
	ListenAddr string
	Username   string
	Password   string
	Route      RouteFunc
	// Decide — маршрут с разрешённым набором путей (заменяет Route/Fallback).
	Decide   DecideFunc
	Fallback bool
	// AuthorizeTarget revalidates a pending candidate for the destination
	// immediately before each dial (live destination/fallback/node gates).
	// AuthorizeUpstream is the older tag-only form; nil callbacks fall back
	// to re-asking Decide for retry candidates.
	AuthorizeAttempt  func(flowID uint64, target, tag string, udp bool) bool
	AuthorizeTarget   func(target, tag string, udp bool) bool
	AuthorizeUpstream func(tag string, udp bool) bool
	Upstreams         map[string]UpstreamConfig
	Dialer            Dialer
	OnEvent           func(Event)
	// MaxTCP — предел одновременных TCP-соединений (план §5.6: 512).
	MaxTCP int
	// MaxUDP — предел одновременных UDP-привязок (по умолчанию 512).
	MaxUDP int
	// HandshakeTimeout — бюджет авторизации и разбора заголовков (5 с).
	HandshakeTimeout time.Duration
	// UDPIdleSeconds — простой UDP-ассоциации до закрытия (план §4: 120).
	UDPIdleSeconds int
}

// Server — SOCKS5-сервер ядра: принимает соединения от движка, выбирает путь
// и пересылает через выбранный служебный вход.
type Server struct {
	udpCount atomic.Int64
	opts     ServerOptions
	ln       net.Listener
	mu       sync.Mutex
	closed   bool
	ctx      context.Context
	cancel   context.CancelFunc
	active   atomic.Int64
	wg       sync.WaitGroup
	done     chan struct{}

	flowSeq atomic.Uint64
	flowsMu sync.Mutex
	flows   map[uint64]*flowRecord
}

// NewServer валидирует параметры и создаёт сервер (без прослушивания).
func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Route == nil && opts.Decide == nil {
		return nil, errors.New("flowproxy: Route или Decide обязателен")
	}
	if len(opts.Upstreams) == 0 {
		return nil, errors.New("flowproxy: нужны хотя бы одни входы")
	}
	if opts.Username == "" || opts.Password == "" {
		return nil, errors.New("flowproxy: нужны реквизиты аутентификации")
	}
	if opts.MaxTCP <= 0 {
		opts.MaxTCP = 512
	}
	if opts.MaxUDP <= 0 {
		opts.MaxUDP = 512
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 5 * time.Second
	}
	for tag, up := range opts.Upstreams {
		if tag == "" {
			return nil, errors.New("flowproxy: пустой тег входа")
		}
		if up.Addr == "" {
			return nil, fmt.Errorf("flowproxy: вход %s без адреса", tag)
		}
	}
	host, _, err := net.SplitHostPort(opts.ListenAddr)
	if err != nil || host != "127.0.0.1" {
		return nil, errors.New("flowproxy: loopback required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{ctx: ctx, cancel: cancel, opts: opts, done: make(chan struct{}), flows: make(map[uint64]*flowRecord)}, nil
}

// Listen начинает прослушивание. Возвращает фактический адрес.
func (s *Server) Listen() (string, error) {
	ln, err := net.Listen("tcp", s.opts.ListenAddr)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.closed || s.ln != nil {
		s.mu.Unlock()
		ln.Close()
		return "", net.ErrClosed
	}
	s.wg.Add(1)
	s.ln = ln
	s.mu.Unlock()
	go s.acceptLoop()
	return ln.Addr().String(), nil
}

// Addr — фактический адрес прослушивания (пуст — не слушает).
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Active — число активных TCP-соединений.
func (s *Server) Active() int64 { return s.active.Load() }

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if s.active.Load() >= int64(s.opts.MaxTCP) {
			// Превышение лимита: отказ без скрытого direct (план §5.6).
			conn.Close()
			s.emit(Event{Type: EventConnectError, Err: "limit_exceeded", Reason: "limit_exceeded"})
			continue
		}
		s.active.Add(1)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(conn)
		}()
	}
}

func (s *Server) handle(conn net.Conn) {
	stop := context.AfterFunc(s.ctx, func() { conn.Close() })
	defer stop()
	defer func() {
		s.active.Add(-1)
		conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(s.opts.HandshakeTimeout))
	defer conn.SetDeadline(time.Time{})

	method, err := ReadGreeting(conn, true)
	if err != nil {
		return
	}
	if method != methodUserPass {
		return
	}
	if err := ReadUserPass(conn, conn, s.opts.Username, s.opts.Password); err != nil {
		s.emit(Event{Type: EventAuthRejected, Err: "auth"})
		return
	}
	req, err := ReadRequest(conn)
	if err != nil {
		return
	}
	if req.CMD == cmdUDPAssociate {
		// UDP ASSOCIATE: loopback UDP-сокет, жизненный цикл по control.
		_ = conn.SetDeadline(time.Time{})
		s.handleUDPAssociate(conn, req)
		return
	}
	if req.CMD != cmdConnect {
		_ = WriteResponse(conn, repCommandNotSupported, netipAddrPort())
		return
	}

	epoch := s.epoch()
	flowID := s.flowSeq.Add(1)
	req.FlowID = flowID
	if s.opts.Decide != nil {
		s.handleDecideConnect(conn, req, epoch, flowID)
		return
	}
	s.handleLegacyConnect(conn, req, epoch, flowID)
}

// decisionAllowed — Allowed без пустых и повторяющихся тегов.
func decisionAllowed(d RouteDecision) []string {
	out := make([]string, 0, len(d.Allowed))
	seen := make(map[string]struct{}, len(d.Allowed))
	for _, tag := range d.Allowed {
		if tag == "" {
			continue
		}
		if _, dup := seen[tag]; dup {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	return out
}

// decisionAttempts — порядок попыток: Primary (только если он в Allowed),
// затем остальные Allowed в исходном порядке.
func decisionAttempts(d RouteDecision) []string {
	allowed := decisionAllowed(d)
	if len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(allowed))
	if d.Primary != "" {
		for _, tag := range allowed {
			if tag == d.Primary {
				out = append(out, tag)
				break
			}
		}
	}
	for _, tag := range allowed {
		if tag == d.Primary {
			continue
		}
		out = append(out, tag)
	}
	return out
}

func (s *Server) handleDecideConnect(conn net.Conn, req Request, epoch, flowID uint64) {
	target := reqAddr(req)
	decision := s.opts.Decide(req)
	allowed := decisionAllowed(decision)
	attempts := decisionAttempts(decision)
	if len(allowed) == 0 || len(attempts) == 0 {
		reason := decision.Reason
		if reason == "" {
			reason = "no allowed paths"
		}
		_ = WriteResponse(conn, repNotAllowed, netipAddrPort())
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target,
			Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
			Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: reason,
		})
		return
	}

	// Deadline снят после разбора заголовков: пересылка без общего idle.
	_ = conn.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	rec := s.addFlow(flowID, epoch, false, target, time.Now(), allowed, decision.Reason, decision.Scope, decision.PolicyRevision)
	defer s.removeFlow(flowID)

	var upstream net.Conn
	var tag string
	var lastErr error
	for i, cand := range attempts {
		if ctx.Err() != nil {
			break
		}
		if !s.candidateAllowed(req, cand, false, i > 0) {
			lastErr = fmt.Errorf("flowproxy: вход %s недоступен", cand)
			s.emit(Event{
				FlowID: flowID, Epoch: epoch, Type: EventConnectSkipped, Target: target, Upstream: cand,
				Allowed: allowed, Reason: "upstream_unauthorized", DecisionReason: decision.Reason,
				Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
			})
			continue
		}
		up, ok := s.opts.Upstreams[cand]
		if !ok {
			lastErr = fmt.Errorf("flowproxy: неизвестный вход %s", cand)
		} else {
			var derr error
			upstream, derr = DialUpstreamEstablished(ctx, s.opts.Dialer, up, req.Addr, req.Domain)
			if derr == nil {
				tag = cand
				break
			}
			lastErr = derr
		}
		reason := decision.Reason
		if reason == "" {
			reason = "connect_failed"
		}
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Upstream: cand,
			Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
			Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
		})
	}
	if upstream == nil {
		if lastErr == nil {
			lastErr = errors.New("flowproxy: нет разрешённых входов")
		}
		reason := decision.Reason
		if reason == "" {
			reason = "connect_failed"
		}
		// Always emit the final untagged failure so the owner can release any
		// remaining flow reservation even after tagged candidate errors.
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target,
			Allowed: allowed, Reason: reason, DecisionReason: decision.Reason,
			Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: lastErr.Error(),
		})
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		return
	}
	rec.setUpstream(tag)

	// Bound-адрес служебного входа — локальный; для ответа используем
	// нулевой адрес (клиент уже получил соединение).
	_ = WriteResponse(conn, repSuccess, netipAddrPort())
	s.emit(Event{
		FlowID: flowID, Epoch: epoch, Type: EventConnectOK, Target: target, Upstream: tag,
		Allowed: allowed, DecisionReason: decision.Reason,
		Scope: decision.Scope, PolicyRevision: decision.PolicyRevision,
	})
	stats := rec.stats
	relayRes := relayAdvanced(ctx, conn, upstream, stats, func() {
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventFirstReply, Target: target, Upstream: tag,
			Allowed: allowed, DecisionReason: decision.Reason,
			Scope: decision.Scope, PolicyRevision: decision.PolicyRevision,
			FirstReplyAt: stats.FirstByte.Load(),
			LastActivity: lastActive(stats.FirstByte.Load(), stats.LastRX.Load(), stats.LastTX.Load()),
		})
	})
	if relayRes.upstreamError != nil && ctx.Err() == nil {
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Upstream: tag,
			Allowed: allowed, Reason: "upstream_reset_before_reply", DecisionReason: decision.Reason,
			Scope: decision.Scope, PolicyRevision: decision.PolicyRevision, Err: relayRes.upstreamError.Error(),
		})
	}
	s.removeFlow(flowID)
	s.emit(Event{
		FlowID: flowID, Epoch: epoch, Type: EventFlowClose, Target: target, Upstream: tag,
		RX: stats.RX.Load(), TX: stats.TX.Load(),
		FirstReplyAt: stats.FirstByte.Load(),
		LastActivity: lastActive(stats.FirstByte.Load(), stats.LastRX.Load(), stats.LastTX.Load()),
		Allowed:      allowed, DecisionReason: decision.Reason,
		Scope: decision.Scope, PolicyRevision: decision.PolicyRevision,
	})
}

// candidateAllowed revalidates a pending candidate immediately before dial.
func (s *Server) candidateAllowed(req Request, cand string, udp, allowRedecide bool) bool {
	if s.opts.AuthorizeAttempt != nil {
		return s.opts.AuthorizeAttempt(req.FlowID, reqAddr(req), cand, udp)
	}
	if s.opts.AuthorizeTarget != nil {
		return s.opts.AuthorizeTarget(reqAddr(req), cand, udp)
	}
	if s.opts.AuthorizeUpstream != nil {
		return s.opts.AuthorizeUpstream(cand, udp)
	}
	if !allowRedecide || s.opts.Decide == nil {
		return true
	}
	decision := s.opts.Decide(req)
	for _, tag := range decisionAllowed(decision) {
		if tag == cand {
			return true
		}
	}
	return false
}

// handleLegacyConnect — старый путь Route + безусловный резерв direct→proxy
// при Fallback=true. Применяется только без Decide.
func (s *Server) handleLegacyConnect(conn net.Conn, req Request, epoch, flowID uint64) {
	target := reqAddr(req)
	tag, rerr := s.opts.Route(req)
	if rerr != nil {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		s.emit(Event{FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Err: rerr.Error(), Reason: rerr.Error()})
		return
	}
	up, ok := s.opts.Upstreams[tag]
	if !ok {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		return
	}

	// Deadline снят после разбора заголовков: пересылка без общего idle.
	_ = conn.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	allowed := []string{tag}
	rec := s.addFlow(flowID, epoch, false, target, time.Now(), allowed, "", "", "")
	defer s.removeFlow(flowID)

	upstream, err := DialUpstreamEstablished(ctx, s.opts.Dialer, up, req.Addr, req.Domain)
	if err != nil && s.opts.Fallback && ctx.Err() == nil && tag == "direct" {
		if backup, ok := s.opts.Upstreams["proxy"]; ok {
			s.emit(Event{FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Upstream: tag, Allowed: allowed, Err: err.Error(), Reason: err.Error()})
			tag = "proxy"
			allowed = append(allowed, "proxy")
			rec.setAllowed(allowed)
			upstream, err = DialUpstreamEstablished(ctx, s.opts.Dialer, backup, req.Addr, req.Domain)
		}
	}
	if err != nil {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		s.emit(Event{FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Upstream: tag, Allowed: allowed, Err: err.Error(), Reason: err.Error()})
		return
	}
	rec.setUpstream(tag)
	// Bound-адрес служебного входа — локальный; для ответа используем
	// нулевой адрес (клиент уже получил соединение).
	_ = WriteResponse(conn, repSuccess, netipAddrPort())
	s.emit(Event{FlowID: flowID, Epoch: epoch, Type: EventConnectOK, Target: target, Upstream: tag, Allowed: allowed})
	stats := rec.stats
	relayRes := relayAdvanced(ctx, conn, upstream, stats, func() {
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventFirstReply, Target: target, Upstream: tag,
			Allowed: allowed, FirstReplyAt: stats.FirstByte.Load(),
			LastActivity: lastActive(stats.FirstByte.Load(), stats.LastRX.Load(), stats.LastTX.Load()),
		})
	})
	if relayRes.upstreamError != nil && ctx.Err() == nil {
		s.emit(Event{
			FlowID: flowID, Epoch: epoch, Type: EventConnectError, Target: target, Upstream: tag,
			Allowed: allowed, Reason: "upstream_reset_before_reply", Err: relayRes.upstreamError.Error(),
		})
	}
	s.removeFlow(flowID)
	s.emit(Event{
		FlowID: flowID, Epoch: epoch, Type: EventFlowClose, Target: target, Upstream: tag,
		RX: stats.RX.Load(), TX: stats.TX.Load(), Allowed: allowed,
		FirstReplyAt: stats.FirstByte.Load(),
		LastActivity: lastActive(stats.FirstByte.Load(), stats.LastRX.Load(), stats.LastTX.Load()),
	})
}

func (s *Server) epoch() uint64 {
	if s.opts.Epoch != nil {
		return s.opts.Epoch()
	}
	return 0
}
func (s *Server) emit(e Event) {
	if s.opts.OnEvent != nil {
		s.opts.OnEvent(e)
	}
}

// Close останавливает сервер и ждёт завершения обработок.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.ln
	s.mu.Unlock()
	s.cancel()
	close(s.done)
	if ln != nil {
		ln.Close()
	}
	s.wg.Wait()
	return nil
}

func reqAddr(req Request) string {
	if req.Domain != "" {
		return fmt.Sprintf("%s:%d", req.Domain, req.Addr.Port())
	}
	return req.Addr.String()
}

func (r Request) Target() string   { return reqAddr(r) }
func (r Request) IsUDP() bool      { return r.CMD == cmdUDPAssociate }
func (s *Server) ActiveUDP() int64 { return s.udpCount.Load() }
