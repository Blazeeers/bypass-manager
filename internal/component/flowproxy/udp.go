package flowproxy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// UDP-параметры ассоциации (план §4).
const (
	udpRespTimeout    = 2 * time.Second // предел ожидания ответа цели
	udpMaxDatagram    = 65535
	defaultUDPIdleSec = 120
)

// udpFragDropped — счётчик отброшенных фрагментированных датграмм (FRAG != 0).
var udpFragDropped atomic.Int64

// UDPFragDropped — число отброшенных FRAG != 0 (для тестов и метрик).
func UDPFragDropped() int64 { return udpFragDropped.Load() }

// handleUDPAssociate обслуживает UDP ASSOCIATE: создаёт loopback UDP-сокет,
// отвечает адресом, держит ассоциацию до закрытия control-соединения или
// простоя. Блокирует до завершения ассоциации (control закрывается клиентом).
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
	s.emit(Event{Type: EventFlowOpen, Target: reqAddr(req)})
	s.udpAssociateLoop(conn, udpConn, req.Addr.Port(), time.Duration(idle)*time.Second)
	s.emit(Event{Type: EventFlowClose, Target: reqAddr(req)})
}

// udpAssociateLoop — цикл ассоциации: читает датграммы от клиента (loopback),
// валидирует источник и FRAG, пересылает на цель, возвращает ответ клиенту.
// Завершается при закрытии control-соединения или простое idle.
func (s *Server) udpAssociateLoop(conn net.Conn, udpConn net.PacketConn, requestedPort uint16, idle time.Duration) {
	// Control-watcher: закрытие TCP control очищает ассоциацию. Закрытие
	// UDP-сокета разблокирует ReadFrom главного цикла (иначе он висит до
	// истечения idle-deadline).
	ctrlDone := make(chan struct{})
	go func() {
		buf := make([]byte, 1)
		for {
			if _, err := conn.Read(buf); err != nil {
				close(ctrlDone)
				udpConn.Close()
				return
			}
		}
	}()

	var client netip.AddrPort
	links := map[Request]*udpLink{}
	var wg sync.WaitGroup
	defer func() {
		for _, l := range links {
			l.close()
		}
		wg.Wait()
	}()
	buf := make([]byte, udpMaxDatagram)
	deadline := time.Now().Add(idle)
	sweep := deadline
	for {
		_ = udpConn.SetReadDeadline(deadline)
		n, src, err := udpConn.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				for _, link := range links {
					if until := time.Unix(0, link.last.Load()).Add(idle); until.After(deadline) {
						deadline = until
					}
				}
				if time.Now().Before(deadline) {
					continue
				}
			}
			return
		}
		peer := src.(*net.UDPAddr).AddrPort()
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
		target, domain, err := readAddr(bytes.NewReader(packet[4:]), packet[3])
		if err != nil || target.Port() == 0 {
			continue
		}
		client = peer
		req := Request{CMD: cmdUDPAssociate, Addr: target, Domain: domain}
		now := time.Now()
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
			epoch := s.epoch()
			if len(links) >= 128 {
				continue
			}
			tag, err := s.opts.Route(req)
			up, ok := s.opts.Upstreams[tag]
			if err != nil || !ok {
				continue
			}
			l, err = s.openUDP(up)
			if err != nil {
				continue
			}
			links[req] = l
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
					if count < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
						continue
					}
					from, name, err := readAddr(bytes.NewReader(b[4:count]), b[3])
					if err != nil || from.Port() != target.Port() || domain == "" && from != target || name != "" && name != domain {
						continue
					}
					if _, err := udpConn.WriteTo(b[:count], src); err != nil {
						return
					}
					l.last.Store(time.Now().UnixNano())
					if first {
						first = false
						s.emit(Event{Epoch: epoch, Type: EventFirstReply, Target: reqAddr(req), Upstream: tag, UDP: true})
					}
				}
			})
		}
		l.last.Store(now.UnixNano())
		if _, err = l.data.Write(packet); err != nil {
			l.close()
			continue
		}
		deadline = now.Add(idle)
	}
}

type udpLink struct {
	control net.Conn
	data    *net.UDPConn
	last    atomic.Int64
	closed  atomic.Bool
	owner   *Server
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
