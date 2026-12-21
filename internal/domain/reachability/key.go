// Package reachability — чистая доменная логика адаптивной маршрутизации:
// ключи назначений и путей, доказательства, детерминированный выбор пути
// (Decide), таблица переходов состояний, TTL и закрепление (pin), качество
// путей. Пакет не читает файлы, сеть и часы ОС: время и входные данные
// передаются явно (граница internal/domain, docs/GO-PLAN.md §2).
package reachability

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// Transport — транспорт назначения.
type Transport string

const (
	TransportTCP Transport = "tcp"
	TransportUDP Transport = "udp"
)

// Family — семейство адреса назначения.
type Family string

const (
	FamilyV4   Family = "v4"
	FamilyV6   Family = "v6"
	FamilyName Family = "name"
)

// Path — путь маршрутизации.
type Path string

const (
	PathDirect Path = "direct"
	PathProxy  Path = "proxy"
)

// Valid — транспорт допустим.
func (t Transport) Valid() bool { return t == TransportTCP || t == TransportUDP }

// Valid — семейство допустимо.
func (f Family) Valid() bool { return f == FamilyV4 || f == FamilyV6 || f == FamilyName }

// Valid — путь допустим.
func (p Path) Valid() bool { return p == PathDirect || p == PathProxy }

// ErrBadKey — некорректный ключ назначения (пустой, управляющие символы,
// невалидный адрес/имя, порт вне диапазона, двусмысленный литерал).
var ErrBadKey = errors.New("некорректный ключ назначения")

// EndpointKey — ключ назначения: контекст (сеть, политика, scope) и
// идентичность цели (транспорт, семейство, хост, порт). Результат не
// переносится между разными транспортами, портами, именами и между доменом
// и IP: все эти поля входят в ключ.
type EndpointKey struct {
	NetworkID string    // идентификатор сети (HMAC-даст); пуст — случайный ID сессии
	PolicyID  string    // канонический digest влияющих на разрешения параметров
	ScopeID   string    // scope правила SOCKS (непрозрачный)
	Transport Transport // tcp/udp
	Family    Family    // v4/v6/name
	Host      string    // канонический хост (нижний регистр, без конечной точки)
	Port      int       // 1..65535
}

// PathKey — ключ пути: ключ назначения плюс путь, узел, поколение маршрута
// и признак Zapret. Счётчики успеха/отказа и EWMA ведутся на PathKey.
type PathKey struct {
	EndpointKey
	Path       Path
	NodeID     string
	Generation int64
	Zapret     bool
}

// NormalizeHost нормализует хост назначения и определяет семейство.
// IP проходит netip.ParseAddr после Unmap (отбрасываются двусмысленные
// литералы с ведущими нулями); имя — нижний регистр без конечной точки,
// ASCII A-label. Пустое значение, управляющие символы и невалидный адрес —
// ошибка ErrBadKey. Обратный DNS не используется.
func NormalizeHost(raw string) (host string, family Family, err error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", "", fmt.Errorf("%w: пустой хост", ErrBadKey)
	}
	if hasControl(h) {
		return "", "", fmt.Errorf("%w: управляющие символы в хосте", ErrBadKey)
	}
	// IP-литерал: netip rejects leading zeros and other ambiguous forms.
	if addr, perr := netip.ParseAddr(h); perr == nil {
		addr = addr.Unmap()
		if addr.Is4() {
			return addr.String(), FamilyV4, nil
		}
		return addr.String(), FamilyV6, nil
	}
	// Двусмысленный IP-литерал (ведущие нули, hex, неполный) — отклонить,
	// не принимая за доменное имя.
	if looksLikeIPLiteral(h) {
		return "", "", fmt.Errorf("%w: двусмысленный IP-литерал %q", ErrBadKey, raw)
	}
	// Доменное имя.
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "" {
		return "", "", fmt.Errorf("%w: пустое имя", ErrBadKey)
	}
	if !validDomain(h) {
		return "", "", fmt.Errorf("%w: невалидное имя %q", ErrBadKey, raw)
	}
	return h, FamilyName, nil
}

// NewEndpointKey строит и валидирует ключ назначения. rawHost — адрес как
// пришёл (IP или домен); порт проверяется на 1..65535.
func NewEndpointKey(networkID, policyID, scopeID string, transport Transport, rawHost string, port int) (EndpointKey, error) {
	if !transport.Valid() {
		return EndpointKey{}, fmt.Errorf("%w: транспорт %q", ErrBadKey, transport)
	}
	if port < 1 || port > 65535 {
		return EndpointKey{}, fmt.Errorf("%w: порт %d вне 1..65535", ErrBadKey, port)
	}
	host, family, err := NormalizeHost(rawHost)
	if err != nil {
		return EndpointKey{}, err
	}
	return EndpointKey{
		NetworkID: networkID,
		PolicyID:  policyID,
		ScopeID:   scopeID,
		Transport: transport,
		Family:    family,
		Host:      host,
		Port:      port,
	}, nil
}

// PathKeyOf выводит ключ пути из ключа назначения.
func (e EndpointKey) PathKeyOf(p Path, nodeID string, generation int64, zapret bool) PathKey {
	return PathKey{EndpointKey: e, Path: p, NodeID: nodeID, Generation: generation, Zapret: zapret}
}

// String — каноническое строковое представление ключа (для хеширования и
// отладки; секреты не содержит).
func (e EndpointKey) String() string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s:%d", e.NetworkID, e.PolicyID, e.ScopeID, e.Transport, e.Family, e.Host, e.Port)
}

// String — каноническое строковое представление ключа пути.
func (p PathKey) String() string {
	return fmt.Sprintf("%s|%s|%s|%d|%v", p.EndpointKey.String(), p.Path, p.NodeID, p.Generation, p.Zapret)
}

// looksLikeIPLiteral — строка похожа на IP-литерал (двоично-точечная
// запись IPv4 или запись с двоеточием), но netip её не принял: ведущие
// нули, hex, неполные группы. Такие литералы двусмысленны и отклоняются.
func looksLikeIPLiteral(s string) bool {
	dots := 0
	colons := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case c == '.':
			dots++
		case c == ':':
			colons = true
		default:
			// Буквы (включая a-f) — это доменное имя, не IP-литерал.
			return false
		}
	}
	if colons {
		return true
	}
	// Двоично-точечная запись IPv4: ровно 3 точки.
	return dots == 3
}

// hasControl — управляющие символы (C0 и DEL) в строке.
func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// validDomain — проверка имени хоста: длина, метки, допустимые символы.
// Принимается только ASCII (A-label); не-ASCII отклоняется.
func validDomain(name string) bool {
	if len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 {
			return false
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}
