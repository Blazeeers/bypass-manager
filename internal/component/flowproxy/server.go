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
	EventFlowOpen     EventType = "open"
	EventFlowClose    EventType = "close"
	EventConnectOK    EventType = "connect_ok"
	EventConnectError EventType = "connect_error"
	EventFirstReply   EventType = "first_reply"
	EventAuthRejected EventType = "auth_rejected"
)

// Event — событие пересылки для наблюдателя.
type Event struct {
	Epoch    uint64
	UDP      bool
	Type     EventType
	Target   string // host:port назначения (без секретов)
	Upstream string // тег выбранного входа
	RX, TX   int64
	Err      string
}

// RouteFunc — выбор входа для назначения. Возвращает тег входа из
// Upstreams. Ошибки (нет допустимого пути) означают отказ соединения.
type RouteFunc func(req Request) (string, error)

// ServerOptions — параметры SOCKS5-сервера ядра.
type ServerOptions struct {
	Epoch func() uint64
	// ListenAddr адрес прослушивания (только 127.0.0.1; порт 0 — свободный).
	ListenAddr string
	Username   string
	Password   string
	Route      RouteFunc
	Fallback   bool
	Upstreams  map[string]UpstreamConfig
	Dialer     Dialer
	OnEvent    func(Event)
	// MaxTCP — предел одновременных TCP-соединений (план §5.6: 512).
	MaxTCP int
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
}

// NewServer валидирует параметры и создаёт сервер (без прослушивания).
func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Route == nil {
		return nil, errors.New("flowproxy: Route обязателен")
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
	return &Server{ctx: ctx, cancel: cancel, opts: opts, done: make(chan struct{})}, nil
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
			s.emit(Event{Type: EventConnectError, Err: "limit_exceeded"})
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
	tag, rerr := s.opts.Route(req)
	if rerr != nil {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		s.emit(Event{Type: EventConnectError, Target: reqAddr(req), Err: rerr.Error()})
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

	upstream, err := DialUpstreamEstablished(ctx, s.opts.Dialer, up, req.Addr, req.Domain)
	if err != nil && s.opts.Fallback && ctx.Err() == nil && tag == "direct" {
		if backup, ok := s.opts.Upstreams["proxy"]; ok {
			s.emit(Event{Epoch: epoch, Type: EventConnectError, Target: reqAddr(req), Upstream: tag})
			tag = "proxy"
			upstream, err = DialUpstreamEstablished(ctx, s.opts.Dialer, backup, req.Addr, req.Domain)
		}
	}
	if err != nil {
		_ = WriteResponse(conn, repGeneralFailure, netipAddrPort())
		s.emit(Event{Epoch: epoch, Type: EventConnectError, Target: reqAddr(req), Upstream: tag, Err: err.Error()})
		return
	}
	// Bound-адрес служебного входа — локальный; для ответа используем
	// нулевой адрес (клиент уже получил соединение).
	_ = WriteResponse(conn, repSuccess, netipAddrPort())
	s.emit(Event{Type: EventConnectOK, Target: reqAddr(req), Upstream: tag})
	res, _ := Relay(ctx, conn, upstream, func() { s.emit(Event{Epoch: epoch, Type: EventFirstReply, Target: reqAddr(req), Upstream: tag}) })
	s.emit(Event{Type: EventFlowClose, Target: reqAddr(req), Upstream: tag, RX: res.RX, TX: res.TX})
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
