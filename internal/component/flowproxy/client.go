package flowproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"
)

// Dialer — функция установки исходящего соединения (шов для тестов).
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// UpstreamConfig — параметры одного служебного входа движка (direct или
// proxy): адрес, тег и случайные реквизиты.
type UpstreamConfig struct {
	Tag      string
	Addr     string // host:port SOCKS5-входа движка
	Username string
	Password string
}

// DialUpstreamEstablished устанавливает соединение через служебный вход
// движка и выполняет аутентификацию и CONNECT к цели. Возвращает
// установленное соединение. Бюджет: 5 с на авторизацию и разбор заголовков
// (план §4), после установки handshake-deadline снят.
func DialUpstreamEstablished(ctx context.Context, d Dialer, up UpstreamConfig, target netip.AddrPort, domain string) (net.Conn, error) {
	conn, err := openControl(ctx, d, up)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetDeadline(time.Time{})
	// CONNECT к цели.
	var req []byte
	if domain != "" {
		req, err = WriteRequestDomainBytes(cmdConnect, domain, target.Port())
		if err != nil {
			conn.Close()
			return nil, err
		}
	} else {
		req = WriteRequestBytes(cmdConnect, target)
	}
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	rep, _, err := ReadResponse(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if rep != repSuccess {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: CONNECT rep=%d", up.Tag, rep)
	}
	return conn, nil
}

func readFull(r net.Conn, b []byte) (int, error) {
	total := 0
	for total < len(b) {
		n, err := r.Read(b[total:])
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func writeUserPass(w net.Conn, user, pass string) error {
	b := make([]byte, 0, 3+len(user)+len(pass))
	b = append(b, 1, byte(len(user)))
	b = append(b, user...)
	b = append(b, byte(len(pass)))
	b = append(b, pass...)
	_, err := w.Write(b)
	return err
}

func openControl(ctx context.Context, d Dialer, up UpstreamConfig) (net.Conn, error) {
	return openControlMethod(ctx, d, up, methodUserPass)
}

// openUpstreamNoAuth открывает служебный вход движка без аутентификации
// (метод 0x00): так подключается адаптер совместимости к socks-inbound Xray.
func openUpstreamNoAuth(ctx context.Context, d Dialer, addr string) (net.Conn, error) {
	return openControlMethod(ctx, d, UpstreamConfig{Tag: addr, Addr: addr}, methodNoAuth)
}

func openControlMethod(ctx context.Context, d Dialer, up UpstreamConfig, method byte) (net.Conn, error) {
	if d == nil {
		d = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	conn, err := d(ctx, "tcp", up.Addr)
	if err != nil {
		return nil, fmt.Errorf("flowproxy: вход %s: %w", up.Tag, err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// Deadline на авторизацию и разбор заголовков.
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetDeadline(time.Time{}) // после установки — снять

	// Приветствие: предлагаем только выбранный метод.
	if _, err := conn.Write([]byte{socksVersion, 1, method}); err != nil {
		conn.Close()
		return nil, err
	}
	var sel [2]byte
	if _, err := readFull(conn, sel[:]); err != nil {
		conn.Close()
		return nil, err
	}
	if sel[0] != socksVersion || sel[1] != method {
		conn.Close()
		return nil, fmt.Errorf("flowproxy: вход %s: метод %02x не принят", up.Tag, sel[1])
	}
	if method == methodNoAuth {
		return conn, nil
	}
	// Аутентификация RFC 1929.
	if err := writeUserPass(conn, up.Username, up.Password); err != nil {
		conn.Close()
		return nil, err
	}
	var authRes [2]byte
	if _, err := readFull(conn, authRes[:]); err != nil {
		conn.Close()
		return nil, err
	}
	if authRes[0] != 1 || authRes[1] != 0 {
		conn.Close()
		return nil, errors.New("flowproxy: вход " + up.Tag + ": отказ аутентификации")
	}

	return conn, nil
}
