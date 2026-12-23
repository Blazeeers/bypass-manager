// Package flowproxy — встроенный локальный SOCKS5-маршрутизатор ядра:
// сервер (вход от движка) и клиент (исходящий ASSOCIATE/CONNECT к одному из
// двух служебных входов движка), пересылка, ассоциации и события через узкий
// локальный интерфейс. Зависит от internal/domain/reachability; daemon не
// импортируется (границы internal/component, план §1.3).
package flowproxy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
)

// SOCKS5 версии протокола.
const socksVersion = 5

// Методы аутентификации (RFC 1928).
const (
	methodNoAuth   byte = 0x00
	methodUserPass byte = 0x02
	methodNoAccept byte = 0xFF
)

// Команды (RFC 1928).
const (
	cmdConnect      byte = 0x01
	cmdBind         byte = 0x02
	cmdUDPAssociate byte = 0x03
)

// Типы адреса (ATYP).
const (
	atypIPv4   byte = 0x01
	atypDomain byte = 0x03
	atypIPv6   byte = 0x04
)

// Коды ответа (REP).
const (
	repSuccess              byte = 0x00
	repGeneralFailure       byte = 0x01
	repNotAllowed           byte = 0x02
	repNetworkUnreachable   byte = 0x03
	repHostUnreachable      byte = 0x04
	repConnectionRefused    byte = 0x05
	repTTLExpired           byte = 0x06
	repCommandNotSupported  byte = 0x07
	repAddrTypeNotSupported byte = 0x08
)

// ErrShortRead — короткое чтение протокола.
var ErrShortRead = errors.New("socks: короткое чтение")

// Request — разобранный SOCKS5-запрос.
type Request struct {
	CMD  byte
	Addr netip.AddrPort
	// Domain — исходное доменное имя (при atypDomain), иначе пустое.
	Domain string
	// FlowID — идентификатор потока relay, назначенный сервером; Decide
	// получает его для закрепления потокового lease (PlanFlow/ReleaseFlow).
	FlowID uint64
	// Avoid — тег выхода, подтверждённо отказавшего для этого назначения;
	// на время cooldown политика получает его как исключённый кандидат.
	Avoid string
}

// ReadGreeting читает приветствие и выбирает метод. Возвращает выбранный
// метод; при отсутствии запрошенного метода — methodNoAccept.
func ReadGreeting(r io.ReadWriter, wantUserPass bool) (byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, err
	}
	if hdr[0] != socksVersion {
		return 0, fmt.Errorf("socks: версия %d", hdr[0])
	}
	nmethods := int(hdr[1])
	if nmethods == 0 || nmethods > 255 {
		return 0, errors.New("socks: недопустимое число методов")
	}
	methods := make([]byte, nmethods)
	if _, err := io.ReadFull(r, methods); err != nil {
		return 0, ErrShortRead
	}
	chosen := byte(methodNoAccept)
	if wantUserPass {
		for _, m := range methods {
			if m == methodUserPass {
				chosen = methodUserPass
				break
			}
		}
	} else {
		for _, m := range methods {
			if m == methodNoAuth {
				chosen = methodNoAuth
				break
			}
		}
	}
	if _, err := r.Write([]byte{socksVersion, chosen}); err != nil {
		return 0, err
	}
	return chosen, nil
}

// ReadUserPass читает аутентификацию RFC 1929 и сверяет реквизиты в
// постоянное время. Возвращает ошибку при несовпадении.
func ReadUserPass(r io.Reader, w io.Writer, wantUser, wantPass string) error {
	var ver [1]byte
	if _, err := io.ReadFull(r, ver[:]); err != nil {
		return err
	}
	if ver[0] != 1 {
		return fmt.Errorf("socks: версия auth %d", ver[0])
	}
	var ulen [1]byte
	if _, err := io.ReadFull(r, ulen[:]); err != nil {
		return ErrShortRead
	}
	user := make([]byte, ulen[0])
	if _, err := io.ReadFull(r, user); err != nil {
		return ErrShortRead
	}
	var plen [1]byte
	if _, err := io.ReadFull(r, plen[:]); err != nil {
		return ErrShortRead
	}
	pass := make([]byte, plen[0])
	if _, err := io.ReadFull(r, pass); err != nil {
		return ErrShortRead
	}
	ok := subtleEqual(string(user), wantUser) && subtleEqual(string(pass), wantPass)
	status := byte(1)
	if ok {
		status = 0
	}
	if _, err := w.Write([]byte{1, status}); err != nil {
		return err
	}
	if !ok {
		return errors.New("socks: отказ аутентификации")
	}
	return nil
}

// subtleEqual — сравнение в постоянное время (crypto/subtle без импорта
// секретов; длина раскрывается намеренно, значение — нет).
func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		// Сравнение всё равно выполняется, чтобы не раскрывать длину раньше
		// времени: хэш-заглушка.
		var x byte
		for i := 0; i < len(a); i++ {
			x ^= a[i]
		}
		for i := 0; i < len(b); i++ {
			x ^= b[i]
		}
		_ = x
		return false
	}
	var x byte
	for i := 0; i < len(a); i++ {
		x |= a[i] ^ b[i]
	}
	return x == 0
}

// ReadRequest читает SOCKS5-запрос после установки соединения. Ограничивает
// длины до выделения памяти; проверяет VER, CMD, RSV, ATYP.
func ReadRequest(r io.Reader) (Request, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Request{}, err
	}
	if hdr[0] != socksVersion {
		return Request{}, fmt.Errorf("socks: версия запроса %d", hdr[0])
	}
	if hdr[2] != 0 {
		return Request{}, fmt.Errorf("socks: RSV=%d", hdr[2])
	}
	cmd := hdr[1]
	if cmd != cmdConnect && cmd != cmdUDPAssociate {
		return Request{}, fmt.Errorf("socks: команда %d не поддерживается", cmd)
	}
	addr, domain, err := readAddr(r, hdr[3])
	if err != nil {
		return Request{}, err
	}
	return Request{CMD: cmd, Addr: addr, Domain: domain}, nil
}

func readAddr(r io.Reader, atyp byte) (netip.AddrPort, string, error) {
	switch atyp {
	case atypIPv4:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		addr, ok := netip.AddrFromSlice(b[:])
		if !ok {
			return netip.AddrPort{}, "", errors.New("socks: невалидный IPv4-адрес")
		}
		var pb [2]byte
		if _, err := io.ReadFull(r, pb[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		return netip.AddrPortFrom(addr.Unmap(), binary.BigEndian.Uint16(pb[:])), "", nil
	case atypIPv6:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		addr, ok := netip.AddrFromSlice(b[:])
		if !ok {
			return netip.AddrPort{}, "", errors.New("socks: невалидный IPv6-адрес")
		}
		var pb [2]byte
		if _, err := io.ReadFull(r, pb[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		return netip.AddrPortFrom(addr, binary.BigEndian.Uint16(pb[:])), "", nil
	case atypDomain:
		var lb [1]byte
		if _, err := io.ReadFull(r, lb[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		name := make([]byte, lb[0])
		if _, err := io.ReadFull(r, name); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		var pb [2]byte
		if _, err := io.ReadFull(r, pb[:]); err != nil {
			return netip.AddrPort{}, "", ErrShortRead
		}
		domain := string(name)
		// Для доменной цели адрес — unspecified; порт сохраняется в AddrPort.
		return netip.AddrPortFrom(netip.IPv4Unspecified(), binary.BigEndian.Uint16(pb[:])), domain, nil
	}
	return netip.AddrPort{}, "", fmt.Errorf("socks: ATYP=%d не поддерживается", atyp)
}

// WriteResponse пишет ответ SOCKS5 (REP + bound address). Поддерживается
// IPv4 и IPv6 (ATYP выбирается по семейству адреса).
func WriteResponse(w io.Writer, rep byte, bound netip.AddrPort) error {
	addr := bound.Addr()
	var b []byte
	if addr.Is4() {
		b = append(b, socksVersion, rep, 0, atypIPv4)
	} else {
		b = append(b, socksVersion, rep, 0, atypIPv6)
	}
	b = append(b, addr.AsSlice()...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], bound.Port())
	b = append(b, pb[:]...)
	_, err := w.Write(b)
	return err
}

// WriteRequestBytes сериализует запрос CONNECT для исходящего SOCKS5-клиента.
// ATYP выбирается по семейству адреса: IPv4 — ATYP=1, IPv6 — ATYP=4.
func WriteRequestBytes(cmd byte, target netip.AddrPort) []byte {
	atyp := atypIPv4
	if target.Addr().Is6() {
		atyp = atypIPv6
	}
	b := []byte{socksVersion, cmd, 0, atyp}
	b = append(b, target.Addr().AsSlice()...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], target.Port())
	b = append(b, pb[:]...)
	return b
}

// WriteRequestDomainBytes сериализует запрос CONNECT с доменной целью.
func WriteRequestDomainBytes(cmd byte, domain string, port uint16) ([]byte, error) {
	if len(domain) == 0 || len(domain) > 255 {
		return nil, errors.New("socks: недопустимая длина домена")
	}
	b := []byte{socksVersion, cmd, 0, atypDomain, byte(len(domain))}
	b = append(b, domain...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], port)
	b = append(b, pb[:]...)
	return b, nil
}

// ReadResponse читает ответ SOCKS5 после запроса.
func ReadResponse(r io.Reader) (byte, netip.AddrPort, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, netip.AddrPort{}, err
	}
	if hdr[0] != socksVersion {
		return 0, netip.AddrPort{}, fmt.Errorf("socks: версия ответа %d", hdr[0])
	}
	rep := hdr[1]
	addr, _, err := readAddr(r, hdr[3])
	if err != nil {
		return rep, netip.AddrPort{}, err
	}
	return rep, addr, nil
}
