// Package routes — доменные правила маршрутизации (карточка E04): direct,
// proxy, block; списки доменов, CIDR, приоритет и дефолтный маршрут.
//
// Нормализация: регистр, Unicode, завершающие точки, границы приватных
// диапазонов. Сабдомен совпадает со своим доменом, но не с соседним.
// Перенос сфокусированный (основная логика routes.py); Xray-префиксы
// (geosite/geoip/regexp) и IDNA/punycode — follow-up.
package routes

import (
	"net"
	"strconv"
	"strings"
)

// Route — режим маршрутизации (взаимно исключительны).
type Route string

const (
	RouteDirect Route = "direct"
	RouteProxy  Route = "proxy"
	RouteBlock  Route = "block"
)

// Valid — допустим ли режим.
func (r Route) Valid() bool {
	return r == RouteDirect || r == RouteProxy || r == RouteBlock
}

// Rule — правило маршрутизации: домен (нормализованный) → режим, приоритет.
type Rule struct {
	Domain   string
	Route    Route
	Priority int
}

// CleanDomain — имя домена: без схемы, пути, порта, ведущего «*.» и
// завершающих точек; регистр нижний. Служебные префиксы Xray и IP/CIDR
// сохраняются как есть (упрощённо: без разбора geosite/geoip).
func CleanDomain(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(text), "domain:") {
		text = strings.TrimSpace(text[len("domain:"):])
	}
	if i := strings.Index(text, "://"); i >= 0 {
		text = text[i+3:]
	}
	for _, sep := range []string{"/", "?", "#"} {
		if j := strings.Index(text, sep); j >= 0 {
			text = text[:j]
		}
	}
	text = strings.ToLower(strings.Trim(strings.TrimSpace(text), "."))
	text = strings.TrimPrefix(text, "*.")
	// Порт (host:port) — отбросить порт.
	if h, p, found := strings.Cut(text, ":"); found && isDigits(p) {
		text = h
	}
	return strings.Trim(strings.TrimSpace(text), ".")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// NormalizeUserDomain — домен пользовательского правила в каноническом виде:
// clean_domain + снятие «www.», нижний регистр. (IDNA/punycode — follow-up.)
func NormalizeUserDomain(value string) string {
	name := CleanDomain(value)
	if name == "" {
		return ""
	}
	name = strings.TrimPrefix(name, "www.")
	return strings.ToLower(strings.Trim(name, "."))
}

// Matches — совпадает ли домен с правилом: точное совпадение или сабдомен
// своего домена. Соседний домен (notexample.com для example.com) — НЕ совпадает.
func (r Rule) Matches(domain string) bool {
	d := NormalizeUserDomain(domain)
	rule := NormalizeUserDomain(r.Domain)
	if rule == "" || d == "" {
		return false
	}
	return d == rule || strings.HasSuffix(d, "."+rule)
}

// Resolve — режим для домена: правило с наивысшим приоритетом; при равенстве
// приоритетов побеждает direct (конфликт); нет совпадений — defaultRoute.
func Resolve(rules []Rule, domain string, defaultRoute Route) Route {
	best := -1
	bestRoute := defaultRoute
	for _, r := range rules {
		if !r.Route.Valid() || !r.Matches(domain) {
			continue
		}
		// При равенстве приоритетов direct сильнее.
		if r.Priority > best || (r.Priority == best && r.Route == RouteDirect && bestRoute != RouteDirect) {
			best = r.Priority
			bestRoute = r.Route
		}
	}
	return bestRoute
}

// privateRanges — явные приватные диапазоны (RFC 1918, loopback, link-local, ULA).
var privateRanges = []struct {
	base string
	bits int
}{
	{"10.0.0.0", 8}, {"172.16.0.0", 12}, {"192.168.0.0", 16},
	{"127.0.0.0", 8}, {"169.254.0.0", 16},
	{"fc00::", 7}, {"fe80::", 10}, {"::1", 128},
}

// IsPrivate — приватный ли IP (явные границы диапазонов).
func IsPrivate(ip string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return false
	}
	for _, pr := range privateRanges {
		if inRange(parsed, pr.base, pr.bits) {
			return true
		}
	}
	return false
}

func inRange(ip net.IP, base string, bits int) bool {
	_, network, err := net.ParseCIDR(base + "/" + strconv.Itoa(bits))
	if err != nil {
		return false
	}
	return network.Contains(ip)
}
