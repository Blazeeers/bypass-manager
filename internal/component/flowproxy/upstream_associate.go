package flowproxy

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"
)

// upstreamAssociate — открытая UDP-ассоциация через noauth-вход движка:
// control-соединение SOCKS5 (живёт, пока открыта ассоциация) и data-сокет
// к объявленному релею. Write/Read — сырые датаграммы с SOCKS5-заголовком
// без разбора: адаптер гоняет заголовки клиента дословно.
type upstreamAssociate struct {
	control   net.Conn
	data      *net.UDPConn
	closeOnce sync.Once
	closeErr  error
}

// openUpstreamAssociate открывает UDP ASSOCIATE к служебному noauth-входу
// движка. DST запроса — 0.0.0.0:0, как в upstream_udp.go и в рабочем
// socks→socks пути sing-box: Xray 26.11.9 не релеит датаграммы ассоциации,
// открытой с конкретным адресом назначения в запросе. Цели передаются в
// заголовке каждой датаграммы отдельно.
func openUpstreamAssociate(ctx context.Context, d Dialer, addr string) (*upstreamAssociate, error) {
	conn, err := openUpstreamNoAuth(ctx, d, addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	data, err := openAssociateData(conn, addr)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &upstreamAssociate{control: conn, data: data}, nil
}

// openAssociateData выполняет UDP ASSOCIATE через уже установленный и
// аутентифицированный control-вход движка (общий шаг DialUpstreamUDP и
// адаптера): DST 0.0.0.0:0, rep==0, bound.Port()!=0, unspecified→127.0.0.1,
// только loopback; после снятия handshake-deadline открывает UDP-сокет к
// релею. Ошибки оборачиваются тегом входа; control закрывает вызывающий.
func openAssociateData(conn net.Conn, tag string) (*net.UDPConn, error) {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := WriteRequestBytes(cmdUDPAssociate, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
	if _, err := conn.Write(req); err != nil {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE: %w", tag, err)
	}
	rep, bound, err := ReadResponse(conn)
	if err != nil {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE: %w", tag, err)
	}
	if rep != repSuccess {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE rep=%d", tag, rep)
	}
	if bound.Port() == 0 {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP ASSOCIATE вернул порт 0", tag)
	}
	bound = normalizeUDPAddrPort(bound)
	if bound.Addr().IsUnspecified() {
		bound = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), bound.Port())
	}
	if !bound.Addr().IsLoopback() {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP-релей не на loopback: %s", tag, bound)
	}
	_ = conn.SetDeadline(time.Time{})
	data, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		return nil, fmt.Errorf("flowproxy: вход %s: UDP-сокет к %s: %w", tag, bound, err)
	}
	return data, nil
}

func (a *upstreamAssociate) Write(p []byte) (int, error) { return a.data.Write(p) }
func (a *upstreamAssociate) Read(p []byte) (int, error)  { return a.data.Read(p) }

// Close закрывает data-сокет и control-соединение (ассоциация на сервере
// живёт, пока открыт control); повторный вызов возвращает тот же результат.
func (a *upstreamAssociate) Close() error {
	a.closeOnce.Do(func() {
		udpErr := a.data.Close()
		ctrlErr := a.control.Close()
		if udpErr != nil {
			a.closeErr = udpErr
		} else {
			a.closeErr = ctrlErr
		}
	})
	return a.closeErr
}
