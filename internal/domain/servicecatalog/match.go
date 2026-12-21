package servicecatalog

import (
	"net/netip"
	"strconv"
	"strings"
)

// Destination — назначение для проверки matchers каталога в решающей
// логике (DNS-имя, IP, порт назначения, протокол, процесс, локальный
// игровой порт). Поля необязательны: matcher группы совпадает, если
// совпадает хотя бы одно заданное измерение назначения.
type Destination struct {
	Host     string
	IP       string
	Port     int
	Protocol string
	Process  string
	GamePort int
}

// Matches — совпадает ли назначение хотя бы с одним matcher'ом группы.
// Домен/суффикс проверяются по Host, IP/CIDR — по IP (или Host, если это
// литеральный адрес), порты/диапазоны — по Port, протокол — по Protocol
// ("any" совпадает с любым непустым протоколом), процесс — без учёта
// регистра, игровой порт — по GamePort.
func (m Matchers) Matches(dest Destination) bool {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(dest.Host), "."))
	for _, d := range m.Domains {
		if host != "" && host == strings.ToLower(d) {
			return true
		}
	}
	for _, s := range m.Suffixes {
		suffix := strings.ToLower(s)
		if host != "" && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
			return true
		}
	}
	addr, _ := netip.ParseAddr(strings.TrimSpace(dest.IP))
	if !addr.IsValid() && host != "" {
		addr, _ = netip.ParseAddr(host)
	}
	if addr.IsValid() {
		for _, raw := range m.IPs {
			if ip, err := netip.ParseAddr(raw); err == nil && ip == addr {
				return true
			}
		}
		for _, raw := range m.CIDRs {
			if prefix, err := netip.ParsePrefix(raw); err == nil && prefix.Contains(addr) {
				return true
			}
		}
	}
	if dest.Port > 0 {
		for _, p := range m.Ports {
			if p == dest.Port {
				return true
			}
		}
		for _, raw := range m.PortRanges {
			if portInRange(dest.Port, raw) {
				return true
			}
		}
	}
	if dest.GamePort > 0 {
		for _, p := range m.GamePorts {
			if p == dest.GamePort {
				return true
			}
		}
	}
	if proto := strings.ToLower(strings.TrimSpace(dest.Protocol)); proto != "" {
		for _, p := range m.Protocols {
			if p == "any" || strings.EqualFold(p, proto) {
				return true
			}
		}
	}
	if dest.Process != "" {
		for _, p := range m.Processes {
			if strings.EqualFold(p, dest.Process) {
				return true
			}
		}
	}
	return false
}

func portInRange(port int, raw string) bool {
	fromS, toS, ok := strings.Cut(raw, "-")
	if !ok {
		return false
	}
	from, err1 := strconv.Atoi(fromS)
	to, err2 := strconv.Atoi(toS)
	if err1 != nil || err2 != nil {
		return false
	}
	return port >= from && port <= to
}

// Matches — совпадает ли группа с назначением.
func (g Group) Matches(dest Destination) bool {
	return g.Matchers.Matches(dest)
}

// Match — первая группа каталога (в порядке объявления), совпавшая с
// назначением. Пустой каталог/нет совпадения — false.
func (c Catalog) Match(dest Destination) (Group, bool) {
	for _, g := range c.Groups {
		if g.Matches(dest) {
			return g, true
		}
	}
	return Group{}, false
}

// Targets — адресные цели группы для профилей маршрутизации и решающей
// логики: домены, суффиксы, IP и CIDR без повторов. Процессы, порты и
// протоколы в строковые цели не переносятся (для них — Matches).
func (c Catalog) Targets(id string) []string {
	g, ok := c.Group(id)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(g.Matchers.Domains)+len(g.Matchers.Suffixes)+len(g.Matchers.IPs)+len(g.Matchers.CIDRs))
	seen := map[string]bool{}
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, v := range g.Matchers.Domains {
		add(v)
	}
	for _, v := range g.Matchers.Suffixes {
		add(v)
	}
	for _, v := range g.Matchers.IPs {
		add(v)
	}
	for _, v := range g.Matchers.CIDRs {
		add(v)
	}
	return out
}
