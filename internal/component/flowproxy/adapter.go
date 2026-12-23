package flowproxy

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Адаптер совместимости: SOCKS5-сервер без аутентификации на 127.0.0.1:0,
// который стоит между мостом sing-box и socks-inbound Xray 26.11.9.
//
// Причина: в TUN-режиме sing-box кладёт в UDP ASSOCIATE адрес назначения
// (например [::1] или [2001:db8::20]:19221), а Xray 26.11.9 такую
// ассоциацию принимает (rep=0), но датаграммы не релеит; с DST 0.0.0.0:0
// всё работает. Адаптер сам открывает ассоциацию к Xray с DST 0.0.0.0:0 и
// пересылает датаграммы клиента дословно, сохраняя их ATYP/адрес/порт.
// Маршрутизация — на стороне Xray; адаптер в неё не вмешивается.

// AdapterOptions — параметры адаптера совместимости.
type AdapterOptions struct {
	Upstream         string // адрес noauth-входа движка (host:port)
	Dialer           Dialer // nil — net.Dialer с таймаутом 5 с
	Idle             time.Duration
	MaxAssociations  int
	HandshakeTimeout time.Duration // 0 — 5 с: приветствие/запрос клиента и CONNECT к движку
	Logf             func(string, ...any)
}

// AdapterStats — снимок счётчиков адаптера.
type AdapterStats struct {
	Associations     int64 // активные ассоциации
	Opened           int64 // всего открыто ассоциаций
	Rejected         int64 // отказов UDP ASSOCIATE (лимит или ошибка входа)
	DatagramsUp      int64 // клиент → Xray
	DatagramsDown    int64 // Xray → клиент
	FragDropped      int64 // FRAG != 0
	MalformedDropped int64 // короткие/битые заголовки и port=0
	OversizeDropped  int64 // больше maxSOCKSUDPDatagram
	QueueDropped     int64 // переполнение очереди читателя (в обе стороны)
	IdleClosed       int64 // закрыто по простою
}

const (
	defaultAdapterIdle      = 120 * time.Second
	defaultAdapterMaxAssoc  = 64
	adapterHandshakeTimeout = 5 * time.Second
	adapterIdleTick         = time.Second
	adapterPacketQueue      = 16
)

type adapterCounters struct {
	associations atomic.Int64
	opened       atomic.Int64
	rejected     atomic.Int64
	up           atomic.Int64
	down         atomic.Int64
	frag         atomic.Int64
	malformed    atomic.Int64
	oversize     atomic.Int64
	queueDropped atomic.Int64
	idleClosed   atomic.Int64
}

// Adapter — запущенный SOCKS5-адаптер совместимости.
type Adapter struct {
	upstream  string
	dialer    Dialer
	idle      time.Duration
	maxAssoc  int
	handshake time.Duration
	logf      func(string, ...any)

	ln         net.Listener
	port       int
	ctx        context.Context
	cancel     context.CancelFunc
	counters   adapterCounters
	closeOnce  sync.Once
	mu         sync.Mutex
	closed     bool
	conns      map[net.Conn]struct{}
	wg         sync.WaitGroup
	closeErrMu sync.Mutex
	closeErr   error
}

// NewAdapter сразу занимает loopback-порт (127.0.0.1:0) и возвращает
// адаптер; Serve запускает приём соединений в горутине вызывающего.
func NewAdapter(opts AdapterOptions) (*Adapter, error) {
	if opts.Upstream == "" {
		return nil, errors.New("flowproxy: адаптер: пустой upstream")
	}
	if opts.Idle <= 0 {
		opts.Idle = defaultAdapterIdle
	}
	if opts.MaxAssociations <= 0 {
		opts.MaxAssociations = defaultAdapterMaxAssoc
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = adapterHandshakeTimeout
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		ln.Close()
		return nil, errors.New("flowproxy: адаптер: неожиданный адрес прослушивания")
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Adapter{
		upstream:  opts.Upstream,
		dialer:    opts.Dialer,
		idle:      opts.Idle,
		maxAssoc:  opts.MaxAssociations,
		handshake: opts.HandshakeTimeout,
		logf:      opts.Logf,
		ln:        ln,
		port:      tcpAddr.Port,
		ctx:       ctx,
		cancel:    cancel,
		conns:     map[net.Conn]struct{}{},
	}, nil
}

// Port — занятый адаптером TCP-порт на 127.0.0.1.
func (a *Adapter) Port() int { return a.port }

// Serve принимает клиентские SOCKS5-соединения до Close.
func (a *Adapter) Serve() {
	for {
		conn, err := a.ln.Accept()
		if err != nil {
			a.mu.Lock()
			closed := a.closed
			a.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()) {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			a.logf("flowproxy: udp adapter: accept: %v", err)
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.conns[conn] = struct{}{}
		a.wg.Add(1)
		a.mu.Unlock()
		go func() {
			defer a.wg.Done()
			defer func() {
				a.mu.Lock()
				delete(a.conns, conn)
				a.mu.Unlock()
			}()
			a.serveConn(conn)
		}()
	}
}

// Close закрывает слушатель и все соединения/ассоциации, ждёт завершения
// обработчиков. Повторный вызов безопасен.
func (a *Adapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		conns := make([]net.Conn, 0, len(a.conns))
		for c := range a.conns {
			conns = append(conns, c)
		}
		a.mu.Unlock()
		a.cancel()
		a.closeErrMu.Lock()
		a.closeErr = a.ln.Close()
		a.closeErrMu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
		a.wg.Wait()
		if st := a.Stats(); st.FragDropped+st.MalformedDropped+st.OversizeDropped+st.QueueDropped > 0 {
			a.logf("flowproxy: udp adapter: drops frag=%d malformed=%d oversize=%d queue=%d opened=%d rejected=%d idle_closed=%d",
				st.FragDropped, st.MalformedDropped, st.OversizeDropped, st.QueueDropped, st.Opened, st.Rejected, st.IdleClosed)
		}
	})
	a.closeErrMu.Lock()
	defer a.closeErrMu.Unlock()
	return a.closeErr
}

// Stats — снимок счётчиков.
func (a *Adapter) Stats() AdapterStats {
	return AdapterStats{
		Associations:     a.counters.associations.Load(),
		Opened:           a.counters.opened.Load(),
		Rejected:         a.counters.rejected.Load(),
		DatagramsUp:      a.counters.up.Load(),
		DatagramsDown:    a.counters.down.Load(),
		FragDropped:      a.counters.frag.Load(),
		MalformedDropped: a.counters.malformed.Load(),
		OversizeDropped:  a.counters.oversize.Load(),
		QueueDropped:     a.counters.queueDropped.Load(),
		IdleClosed:       a.counters.idleClosed.Load(),
	}
}

func zeroBound() netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 0)
}

// serveConn обслуживает одно клиентское SOCKS5-соединение (control).
func (a *Adapter) serveConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(a.handshake))
	method, err := ReadGreeting(conn, false)
	if err != nil || method != methodNoAuth {
		return
	}
	req, err := ReadRequest(conn)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	switch req.CMD {
	case cmdConnect:
		a.serveConnect(conn, req)
	case cmdUDPAssociate:
		a.serveUDPAssociate(conn, req)
	}
}

// serveConnect проксирует TCP CONNECT через noauth-вход движка.
func (a *Adapter) serveConnect(conn net.Conn, req Request) {
	ctx := a.ctx
	up, err := openUpstreamNoAuth(ctx, a.dialer, a.upstream)
	if err != nil {
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	defer up.Close()
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = up.Close()
	})
	defer stop()
	// Deadline на ответ входа движка: у up после openUpstreamNoAuth дедлайн
	// снят, а зависший outbound Xray не должен держать CONNECT бесконечно.
	_ = up.SetDeadline(time.Now().Add(a.handshake))
	var wire []byte
	if req.Domain != "" {
		wire, err = WriteRequestDomainBytes(cmdConnect, req.Domain, req.Addr.Port())
		if err != nil {
			_ = WriteResponse(conn, repGeneralFailure, zeroBound())
			return
		}
	} else {
		wire = WriteRequestBytes(cmdConnect, req.Addr)
	}
	if _, err := up.Write(wire); err != nil {
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	rep, bound, err := ReadResponse(up)
	_ = up.SetDeadline(time.Time{})
	if err != nil {
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	if err := WriteResponse(conn, rep, bound); err != nil || rep != repSuccess {
		return
	}
	_, _ = Relay(ctx, conn, up)
}

// reserveAssociation атомарно занимает слот активной ассоциации.
func (a *Adapter) reserveAssociation() bool {
	for {
		cur := a.counters.associations.Load()
		if cur >= int64(a.maxAssoc) {
			return false
		}
		if a.counters.associations.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// serveUDPAssociate открывает UDP ASSOCIATE к движку с DST 0.0.0.0:0 и
// обслуживает обмен датаграммами до закрытия control, простоя или Close.
func (a *Adapter) serveUDPAssociate(conn net.Conn, req Request) {
	ctx := a.ctx
	if !a.reserveAssociation() {
		a.counters.rejected.Add(1)
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { a.counters.associations.Add(-1) }) }
	defer release()

	assoc, err := openUpstreamAssociate(ctx, a.dialer, a.upstream)
	if err != nil {
		a.counters.rejected.Add(1)
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	defer assoc.Close()

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		a.counters.rejected.Add(1)
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	defer pc.Close()
	udpAddr, ok := pc.LocalAddr().(*net.UDPAddr)
	if !ok {
		a.counters.rejected.Add(1)
		_ = WriteResponse(conn, repGeneralFailure, zeroBound())
		return
	}
	bound := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(udpAddr.Port))
	if err := WriteResponse(conn, repSuccess, bound); err != nil {
		a.counters.rejected.Add(1)
		return
	}
	a.counters.opened.Add(1)
	a.associationLoop(ctx, conn, assoc, pc, req)
}

type clientPacket struct {
	buf *[udpMaxDatagram]byte
	n   int
	src net.Addr
}

type upstreamPacket struct {
	buf *[udpMaxDatagram]byte
	n   int
}

// classifySOCKS5UDP проверяет заголовок SOCKS5 UDP-датаграммы (RFC 1928 §7:
// RSV=0, FRAG=0, ATYP 1/3/4, порт != 0), не меняя адрес и не разбирая
// полезную нагрузку. Возвращает длину заголовка либо причину отбрасывания.
func classifySOCKS5UDP(p []byte) (int, udpDrop) {
	if len(p) > maxSOCKSUDPDatagram {
		return 0, udpDropOversize
	}
	if len(p) < 4 || p[0] != 0 || p[1] != 0 {
		return 0, udpDropMalformed
	}
	if p[2] != 0 {
		return 0, udpDropFrag
	}
	switch p[3] {
	case atypIPv4:
		if len(p) < 4+4+2 || binary.BigEndian.Uint16(p[8:10]) == 0 {
			return 0, udpDropMalformed
		}
		return 10, udpDropOK
	case atypIPv6:
		if len(p) < 4+16+2 || binary.BigEndian.Uint16(p[20:22]) == 0 {
			return 0, udpDropMalformed
		}
		return 22, udpDropOK
	case atypDomain:
		if len(p) < 5 {
			return 0, udpDropMalformed
		}
		l := int(p[4])
		if l == 0 || len(p) < 5+l+2 || binary.BigEndian.Uint16(p[5+l:5+l+2]) == 0 {
			return 0, udpDropMalformed
		}
		return 5 + l + 2, udpDropOK
	}
	return 0, udpDropMalformed
}

type udpDrop int

const (
	udpDropOK udpDrop = iota
	udpDropMalformed
	udpDropFrag
	udpDropOversize
)

func (a *Adapter) countDrop(reason udpDrop) {
	switch reason {
	case udpDropFrag:
		a.counters.frag.Add(1)
	case udpDropMalformed:
		a.counters.malformed.Add(1)
	case udpDropOversize:
		a.counters.oversize.Add(1)
	}
}

// associationLoop — событийный цикл ассоциации: читатели клиентского и
// апстримного UDP-сокетов и контрольного TCP-соединения шлют события в
// каналы, буферы датаграмм возвращаются в пул ровно один раз (после записи
// или при отбрасывании / переполнении канала / завершении цикла).
func (a *Adapter) associationLoop(ctx context.Context, control net.Conn, assoc *upstreamAssociate, pc net.PacketConn, _ Request) {
	clientPkts := make(chan clientPacket, adapterPacketQueue)
	upPkts := make(chan upstreamPacket, adapterPacketQueue)
	stop := make(chan struct{})
	signal := make(chan struct{})
	var signalOnce sync.Once
	// signalDone — единый сигнал выхода: контроль клиента закрыт или любой
	// из UDP-читателей умер (направление мертво — ассоциация завершается).
	signalDone := func() { signalOnce.Do(func() { close(signal) }) }

	var readers sync.WaitGroup
	readers.Add(3)
	// Читатель клиентского UDP-сокета.
	go func() {
		defer readers.Done()
		for {
			storage := acquireDatagram()
			n, src, err := pc.ReadFrom(storage[:])
			if err != nil {
				releaseDatagram(storage)
				signalDone()
				return
			}
			pkt := clientPacket{buf: storage, n: n, src: src}
			select {
			case clientPkts <- pkt:
			case <-stop:
				releaseDatagram(storage)
				return
			default:
				a.counters.queueDropped.Add(1)
				releaseDatagram(storage)
			}
		}
	}()
	// Читатель UDP-сокета ассоциации (ответы Xray).
	go func() {
		defer readers.Done()
		for {
			storage := acquireDatagram()
			n, err := assoc.Read(storage[:])
			if err != nil {
				releaseDatagram(storage)
				signalDone()
				return
			}
			pkt := upstreamPacket{buf: storage, n: n}
			select {
			case upPkts <- pkt:
			case <-stop:
				releaseDatagram(storage)
				return
			default:
				a.counters.queueDropped.Add(1)
				releaseDatagram(storage)
			}
		}
	}()
	// Контрольное TCP-соединение клиента: EOF/ошибка → закрыть клиентский
	// UDP-сокет и завершить ассоциацию.
	go func() {
		defer readers.Done()
		var b [1]byte
		for {
			if _, err := control.Read(b[:]); err != nil {
				signalDone()
				_ = pc.Close()
				return
			}
		}
	}()

	defer func() {
		close(stop)
		_ = pc.Close()
		_ = assoc.Close()
		_ = control.Close()
		readers.Wait()
		for {
			select {
			case p := <-clientPkts:
				releaseDatagram(p.buf)
				continue
			default:
			}
			break
		}
		for {
			select {
			case p := <-upPkts:
				releaseDatagram(p.buf)
				continue
			default:
			}
			break
		}
	}()

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	var client netip.AddrPort
	ticker := time.NewTicker(adapterIdleTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-signal:
			return
		case <-ticker.C:
			if time.Now().UnixNano()-lastActivity.Load() >= int64(a.idle) {
				a.counters.idleClosed.Add(1)
				return
			}
		case pkt := <-clientPkts:
			udpAddr, ok := pkt.src.(*net.UDPAddr)
			if !ok || !isLoopbackAddr(pkt.src) {
				releaseDatagram(pkt.buf)
				continue
			}
			peer := normalizeUDPAddrPort(udpAddr.AddrPort())
			if client.IsValid() && peer != client {
				releaseDatagram(pkt.buf)
				continue
			}
			p := pkt.buf[:pkt.n]
			if _, reason := classifySOCKS5UDP(p); reason != udpDropOK {
				a.countDrop(reason)
				releaseDatagram(pkt.buf)
				continue
			}
			client = peer
			_, err := assoc.Write(p)
			releaseDatagram(pkt.buf)
			if err != nil {
				return
			}
			a.counters.up.Add(1)
			lastActivity.Store(time.Now().UnixNano())
		case pkt := <-upPkts:
			p := pkt.buf[:pkt.n]
			if _, reason := classifySOCKS5UDP(p); reason != udpDropOK {
				a.countDrop(reason)
				releaseDatagram(pkt.buf)
				continue
			}
			if !client.IsValid() {
				releaseDatagram(pkt.buf)
				continue
			}
			_, err := pc.WriteTo(p, net.UDPAddrFromAddrPort(client))
			releaseDatagram(pkt.buf)
			if err != nil {
				return
			}
			a.counters.down.Add(1)
			lastActivity.Store(time.Now().UnixNano())
		}
	}
}
