package flowproxy

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// maxSOCKSUDPDatagram — максимальный размер UDP-полезной нагрузки IPv4
// (65535 - 20 IP - 8 UDP); заголовок SOCKS5 входит в неё же.
const maxSOCKSUDPDatagram = 65507

// DialUpstreamUDP открывает UDP-ассоциацию через служебный SOCKS5-вход
// движка (UDP ASSOCIATE, RFC 1928) к фиксированной цели. Возвращённое
// соединение: один Write — одна датаграмма с заголовком SOCKS5 к target,
// Read возвращает только полезную нагрузку датаграмм от target (чужие
// источники и FRAG != 0 отбрасываются). Ассоциация живёт, пока открыто
// соединение: Close закрывает data- и control-сокет.
func DialUpstreamUDP(ctx context.Context, d Dialer, up UpstreamConfig, target netip.AddrPort) (net.Conn, error) {
	if !target.IsValid() || target.Port() == 0 {
		return nil, fmt.Errorf("flowproxy: вход %s: недопустимая UDP-цель %s", up.Tag, target)
	}
	target = normalizeUDPAddrPort(target)
	conn, err := openControl(ctx, d, up)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := WriteRequestBytes(cmdUDPAssociate, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE: %w", up.Tag, err)
	}
	rep, bound, err := ReadResponse(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE: %w", up.Tag, err)
	}
	if rep != repSuccess {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE rep=%d", up.Tag, rep)
	}
	if bound.Port() == 0 {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE вернул порт 0", up.Tag)
	}
	bound = normalizeUDPAddrPort(bound)
	if bound.Addr().IsUnspecified() {
		bound = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), bound.Port())
	}
	if !bound.Addr().IsLoopback() {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP-релей не на loopback: %s", up.Tag, bound)
	}
	_ = conn.SetDeadline(time.Time{})
	data, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: UDP-сокет к %s: %w", up.Tag, bound, err)
	}
	return &upstreamUDPConn{
		control: conn,
		data:    data,
		target:  target,
		header:  buildUDPResponseHeader(target),
	}, nil
}

// normalizeUDPAddrPort снимает IPv4-mapped IPv6 и зону: заголовок SOCKS5 и
// сравнение источника работают с каноническими адресами.
func normalizeUDPAddrPort(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port())
}

// upstreamUDPConn — клиентская UDP-ассоциация через SOCKS5-вход движка.
type upstreamUDPConn struct {
	control   net.Conn
	data      *net.UDPConn
	target    netip.AddrPort // нормализованная фиксированная цель
	header    []byte         // заголовок SOCKS5 для target
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// Write отправляет p одной датаграммой с заголовком SOCKS5 к target.
// Датаграмма сверх предела не режется молча — это ошибка.
func (c *upstreamUDPConn) Write(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	limit := maxSOCKSUDPDatagram - len(c.header)
	if len(p) > limit {
		return 0, fmt.Errorf("flowproxy: UDP-датаграмма %d байт превышает предел %d", len(p), limit)
	}
	dg := make([]byte, 0, len(c.header)+len(p))
	dg = append(dg, c.header...)
	dg = append(dg, p...)
	if _, err := c.data.Write(dg); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Read читает датаграммы до первой от target с FRAG == 0 и возвращает её
// полезную нагрузку. Чужие источники, фрагменты и невалидные заголовки
// отбрасываются; дедлайн чтения при этом сохраняется. Если payload не
// помещается в p — усечение, как у UDP.
func (c *upstreamUDPConn) Read(p []byte) (int, error) {
	storage := acquireDatagram()
	defer releaseDatagram(storage)
	buf := storage[:]
	for {
		if c.closed.Load() {
			return 0, net.ErrClosed
		}
		n, err := c.data.Read(buf)
		if err != nil {
			return 0, err
		}
		src, payload, frag, perr := parseUDPDatagram(buf[:n])
		if perr != nil || frag != 0 {
			continue
		}
		if normalizeUDPAddrPort(src) != c.target {
			continue
		}
		return copy(p, payload), nil
	}
}

func (c *upstreamUDPConn) LocalAddr() net.Addr  { return c.data.LocalAddr() }
func (c *upstreamUDPConn) RemoteAddr() net.Addr { return c.data.RemoteAddr() }

func (c *upstreamUDPConn) SetDeadline(t time.Time) error      { return c.data.SetDeadline(t) }
func (c *upstreamUDPConn) SetReadDeadline(t time.Time) error  { return c.data.SetReadDeadline(t) }
func (c *upstreamUDPConn) SetWriteDeadline(t time.Time) error { return c.data.SetWriteDeadline(t) }

// Close закрывает data-сокет и control-соединение (ассоциация на сервере
// живёт, пока открыт control); повторный вызов возвращает тот же результат.
func (c *upstreamUDPConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		udpErr := c.data.Close()
		ctrlErr := c.control.Close()
		if udpErr != nil {
			c.closeErr = udpErr
		} else {
			c.closeErr = ctrlErr
		}
	})
	return c.closeErr
}

var _ net.Conn = (*upstreamUDPConn)(nil)
