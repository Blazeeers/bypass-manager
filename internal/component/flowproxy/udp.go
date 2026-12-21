package flowproxy

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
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
	s.udpAssociateLoop(conn, udpConn, time.Duration(idle)*time.Second)
	s.emit(Event{Type: EventFlowClose, Target: reqAddr(req)})
}

// udpAssociateLoop — цикл ассоциации: читает датграммы от клиента (loopback),
// валидирует источник и FRAG, пересылает на цель, возвращает ответ клиенту.
// Завершается при закрытии control-соединения или простое idle.
func (s *Server) udpAssociateLoop(conn net.Conn, udpConn net.PacketConn, idle time.Duration) {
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

	var clientAddr *net.UDPAddr
	deadline := time.Now().Add(idle)
	buf := make([]byte, udpMaxDatagram)
	for {
		select {
		case <-ctrlDone:
			return
		default:
		}
		if err := udpConn.SetReadDeadline(deadline); err != nil {
			return
		}
		n, src, err := udpConn.ReadFrom(buf)
		if err != nil {
			return // тайм-аут простоя или закрытие сокета
		}
		// Источник — только loopback (внешний UDP не принимается).
		if !isLoopbackAddr(src) {
			continue
		}
		target, data, frag, perr := parseUDPDatagram(buf[:n])
		if perr != nil {
			continue
		}
		if frag != 0 {
			udpFragDropped.Add(1)
			continue
		}
		clientAddr = src.(*net.UDPAddr) // закрепляем исходный порт
		s.forwardUDP(udpConn, clientAddr, target, data)
		deadline = time.Now().Add(idle)
	}
}

// forwardUDP пересылает DATA на цель и возвращает ответ клиенту (прямой путь;
// proxy-путь для UDP требует исходящего ASSOCIATE движка — не реализован).
func (s *Server) forwardUDP(udpConn net.PacketConn, clientAddr *net.UDPAddr, target netip.AddrPort, data []byte) {
	respConn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: target.Addr().AsSlice(), Port: int(target.Port())})
	if err != nil {
		return
	}
	defer respConn.Close()
	_ = respConn.SetDeadline(time.Now().Add(udpRespTimeout))
	if _, err := respConn.Write(data); err != nil {
		return
	}
	respBuf := make([]byte, udpMaxDatagram)
	rn, _, err := respConn.ReadFrom(respBuf)
	if err != nil || rn == 0 {
		return // молчание цели: ответ не возвращаем, ассоциация живёт
	}
	header := buildUDPResponseHeader(target)
	_, _ = udpConn.WriteTo(append(header, respBuf[:rn]...), clientAddr)
}

// parseUDPDatagram разбирает заголовок SOCKS UDP-датграммы (RSV, FRAG, ATYP,
// ADDR, PORT) и возвращает цель, данные и признак фрагментации.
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
