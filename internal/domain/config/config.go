// Package config формирует конфигурацию Xray и нормализует маршруты.
//
// Модуль чистый: без файлов, сети и глобального состояния; окружение не
// читается. Маршрут по умолчанию задаёт первый outbound — catch-all правила
// в routing.rules нет. Предупреждения (неизвестный сервер, конфликт портов)
// возвращаются в BuiltConfig.Warnings, не пишутся в журнал.
//
// Значения по умолчанию и порядок правил:
//   - DroutePort/XrayStatsPort: ноль в Go — это значение по умолчанию
//     (10819/10085).
//   - порядок правил user_routes: Go-карта не имеет порядка вставки,
//     NormaliseRoutes сортирует ключи (см. routes.NormaliseRoutes).
package config

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// Константы конфигурации.

const (
	// DnsRuServer — российский прямой резолвер для direct-доменов.
	DnsRuServer = "77.88.8.8"
	// VerifyHost — эндпоинт проверки живости (ровно 256 КБ у Cloudflare).
	VerifyHost = "speed.cloudflare.com"

	// DefaultDroutePort — порт SOCKS-inbound Droute.
	DefaultDroutePort = 10819
	// DefaultXrayStatsPort — порт API-inbound (StatsService).
	DefaultXrayStatsPort = 10085
)

var (
	// DnsDohServers — DoH по IP не требует системного резолвера.
	DnsDohServers = []string{"https://1.1.1.1/dns-query", "https://dns.google/dns-query"}
	// DohIPs — IP DoH-серверов: их трафик уходит в proxy (DoH внутри туннеля).
	DohIPs = []string{"1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4"}

	ProxyDomains         = catalog["proxy"]
	YoutubeStreamDomains = catalog["youtube"]
	DiscordStreamDomains = catalog["discord"]
	discordGroup         = toSet(CatalogDomains("discord"))
	serviceDomains       = map[string][]string{"youtube": CatalogDomains("youtube"), "discord": CatalogDomains("discord"), "telegram": CatalogDomains("telegram")}
)

// ---- входная модель ----

// Server — данные сервера для генерации конфигурации.
type Server struct {
	Name     string
	Host     string
	Port     int
	Link     string
	Outbound map[string]any
}

// Input — параметры build_config. Zero-значения: RoutingMode → "blocked",
// DiscordVia → "zapret", DroutePort → 10819, XrayStatsPort → 10085.
type Input struct {
	PreferredProxyPort int // Preferred loopback port before the engine binds its actual Port.
	ProfileRoutes      []ProfileRoute
	// ProfileOrdered records that ProfileRoutes already went through the
	// canonical precedence sort in daemon route resolution.
	ProfileOrdered bool
	// ProfilePreserveOrder marks daemon-finalized legacy order that already
	// places promoted raw overrides without reordering unrelated selectors.
	ProfilePreserveOrder bool
	AdaptiveAll          bool
	// FinalBlock routes unmatched captured traffic to block. It is emitted only
	// for eligible full-tunnel policy exhaustion by the daemon compiler.
	FinalBlock bool
	// UnknownPolicyEligible marks eligible unmatched captured traffic that
	// inherits the profile policy under full tunnel. Engine compilation
	// recomputes FinalBlock from UnknownPolicyVPN and the actual main outbound.
	UnknownPolicyEligible bool
	// UnknownPolicyVPN is true when the eligible unknown-destination policy
	// resolves to the VPN/proxy path under the current static policy rules.
	UnknownPolicyVPN bool
	// RawSuffixOrder keeps longest-suffix precedence for explicit raw routes
	// in dynamic/policy-enabled compilation. Legacy static Xray without a
	// profile keeps its historical direct-before-proxy emission order.
	RawSuffixOrder bool
	Server         Server
	Port           int
	ExtraDomains   []string
	StreamViaProxy bool
	DirectDomains  []string
	// AuditTargets are scoped to dedicated probe-source audit proxy checks.
	AuditTargets         []string
	UserRoutes           map[string]any
	BlockedRule          string
	RoutingMode          string
	Servers              []Server
	CurrentServer        *Server
	DnsHosts             map[string][]string
	PriorityProxyDomains []string
	DroutePort           int
	DiscordViaProxy      bool
	DiscordVia           string
	GameViaProxy         bool
	TunEnabled           bool
	TunSplit             bool // захват TUN без запрета direct (единый планировщик)
	XrayStatsPort        int
	// ServiceRoutes — домены групп сервисного каталога с выбранным
	// путём ("proxy"|"direct"); при непустом списке заменяет старые
	// флаги StreamViaProxy/DiscordViaProxy для потоковых доменов.
	CatalogStreams bool
	ServiceRoutes  []ServiceRoute
	// CatalogAuthoritative — потоковые домены задаёт только каталог
	// (ServiceRoutes); резервные списки YoutubeStreamDomains/
	// DiscordStreamDomains не добавляются ни в proxy, ни в direct.
	// false — прежнее поведение для внешних вызовов без каталога.
	CatalogAuthoritative bool
}

// RawRouteSuffixOrder reports whether explicit raw user routes use
// longest-suffix ordering. Only canonical/dynamic/policy-ordered compilation
// enables it; legacy preserve-order profiles (including promoted raw entries)
// keep their historical emission order.
func RawRouteSuffixOrder(in Input) bool {
	return in.RawSuffixOrder || in.ProfileOrdered || in.AdaptiveAll || in.FinalBlock
}

// tunFull — строгий полный туннель: direct пользователя запрещён.
// В tun_split захват идёт через TUN, но выходы выбирает политика.
func (in Input) tunFull() bool { return in.TunEnabled && !in.TunSplit }

// CaptureMode is the single authoritative capture description derived from
// the split fields: legacy TunEnabled alone means strict full tunnel.
func (in Input) CaptureMode() string {
	if in.TunSplit {
		return "tun_split"
	}
	if in.TunEnabled {
		return "tun_full"
	}
	return "existing_proxy"
}

// FullTunnel is true only for the strict full tunnel. Split capture keeps
// per-rule direct exits and therefore must never be reported as strict.
func (in Input) FullTunnel() bool { return in.tunFull() }

// ServiceRoute — группа каталога сервисов и её путь.
// Domains — legacy-список группы (компилируется как раньше: Xray
// "domain:x", sing-box domain+domain_suffix ".<x>"); остальные поля —
// matcher'ы не-legacy/пользовательских групп.
// hasServiceRoute — есть ли решение каталога для группы (по ID или
// DomainSource). Для неё старый запасной список с geosite не добавляется.
func hasServiceRoute(in Input, ids ...string) bool {
	for _, sr := range in.ServiceRoutes {
		for _, id := range ids {
			if sr.ID == id || sr.DomainSource == id {
				return true
			}
		}
	}
	return false
}

func (sr ServiceRoute) xrayDomains() []string {
	if sr.DomainSource != "" && len(catalog[sr.DomainSource]) != 0 {
		return catalog[sr.DomainSource]
	}
	return sr.Domains
}

type ServiceRoute struct {
	DomainSource string
	ID           string
	Domains      []string
	Path         string // "proxy" | "direct"
	ExactDomains []string
	Suffixes     []string
	IPs          []string
	CIDRs        []string
	Protocols    []string
	Ports        []int
	PortRanges   []string
	Processes    []string
	GamePorts    []int
}

// BuiltConfig — конфигурация Xray и результат сборки.
type BuiltConfig struct {
	Config   map[string]any
	Warnings []string
}

// Функции генерации.

// serverIdentity — чем один сервер отличается от другого: ссылка, иначе адрес
// с портом.
func serverIdentity(s Server) string {
	if link := strings.TrimSpace(s.Link); link != "" {
		return link
	}
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}

var slugRe = regexp.MustCompile(`[^0-9a-zA-Z._-]+`)

func slugify(value string) string {
	s := slugRe.ReplaceAllString(value, "-")
	s = strings.Trim(s, "-.")
	s = strings.ToLower(s)
	if len(s) > 24 {
		s = s[:24]
	}
	return s
}

func hasAlpha(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// serverTag — устойчивый тег outbound: имя слагами плюс хеш опознания
// сервера. Хеш берётся от ссылки (или адреса), а не от порядка правил.
func serverTag(s Server) string {
	slug := slugify(s.Name)
	if !hasAlpha(slug) {
		// Кириллическое имя схлопывается в цифры/дефисы: берём хост, он ASCII.
		if hostSlug := slugify(s.Host); hostSlug != "" {
			slug = hostSlug
		}
	}
	sum := sha1.Sum([]byte(serverIdentity(s)))
	digest := hex.EncodeToString(sum[:])[:6]
	name := slug
	if name == "" {
		name = "server"
	}
	return "proxy-" + name + "-" + digest
}

// findServer — сервер из списка по имени: точное совпадение, затем без регистра.
func findServer(name string, servers []Server) *Server {
	wanted := strings.TrimSpace(name)
	if wanted == "" {
		return nil
	}
	for i := range servers {
		if strings.TrimSpace(servers[i].Name) == wanted {
			return &servers[i]
		}
	}
	lowered := strings.ToLower(wanted)
	for i := range servers {
		if strings.ToLower(strings.TrimSpace(servers[i].Name)) == lowered {
			return &servers[i]
		}
	}
	return nil
}

func copyMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// serverOutbound — outbound сервера из строки списка: готовый или разобранный
// из ссылки. Битая ссылка — не повод не поднять прокси (nil, false).
func serverOutbound(row Server) (map[string]any, bool) {
	if len(row.Outbound) > 0 {
		return copyMap(row.Outbound), true
	}
	if link := strings.TrimSpace(row.Link); link != "" {
		parsed, err := links.ParseLink(link)
		if err != nil {
			return nil, false
		}
		if len(parsed.Outbound) > 0 {
			return copyMap(parsed.Outbound), true
		}
	}
	return nil, false
}

// isIPLike — адрес или его маска (“127.*“, “::1“), а не домен.
var ipLikeRe = regexp.MustCompile(`^[\d.*]+$`)

func isIPLike(name string) bool {
	if strings.Contains(name, ":") || strings.Contains(name, "/") {
		return true
	}
	return ipLikeRe.MatchString(name)
}

// normaliseDomains — чистые домены без повторов; служебные префиксы Xray
// сохраняются.
func normaliseDomains(values []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, value := range values {
		key := routes.CleanDomain(value)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, key)
	}
	return result
}

var rulePrefixes = map[string]bool{
	"domain": true, "geosite": true, "geoip": true, "full": true,
	"regexp": true, "keyword": true, "ext": true,
}

// domainRule — правило Xray для домена: голое имя получает префикс “domain:“.
func domainRule(domain string) string {
	text := strings.TrimSpace(domain)
	if text == "" {
		return ""
	}
	if i := strings.Index(text, ":"); i >= 0 && rulePrefixes[text[:i]] {
		return text
	}
	return "domain:" + text
}

var domainRoutePrefixes = []string{"domain:", "geosite:", "full:", "regexp:", "keyword:", "ext:"}

// isIPRoute — запись пользовательского правила — IP-условие (поле “ip“),
// не домен.
func isIPRoute(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if strings.HasPrefix(low, "geoip:") {
		return true
	}
	for _, p := range domainRoutePrefixes {
		if strings.HasPrefix(low, p) {
			return false
		}
	}
	return isIPLike(low)
}

// appendRouteRules — правило(а) пользовательского маршрута: домен и IP —
// РАЗНЫЕ правила (Xray сопоставляет “domain“ только с доменами).
func appendRouteRules(rules *[]map[string]any, entries []string, outboundTag string) {
	var domains, ips []string
	for _, name := range entries {
		text := strings.TrimSpace(name)
		if text == "" {
			continue
		}
		if isIPRoute(text) {
			ips = append(ips, text)
		} else {
			domains = append(domains, domainRule(text))
		}
	}
	if len(domains) > 0 {
		*rules = append(*rules, map[string]any{
			"type": "field", "outboundTag": outboundTag, "domain": domains})
	}
	if len(ips) > 0 {
		*rules = append(*rules, map[string]any{
			"type": "field", "outboundTag": outboundTag, "ip": ips})
	}
}

type proxyTargetsResult struct {
	tags      map[string]string
	outbounds map[string]map[string]any
	warnings  []string
}

// proxyTargets — куда вести proxy-правила с указанным сервером. Правила без
// сервера и правила с текущим сервером сюда не попадают: их ведёт обычный
// тег “proxy“. Один сервер на несколько правил даёт один outbound.
func proxyTargets(entries []routes.RouteEntry, current Server, servers []Server) proxyTargetsResult {
	res := proxyTargetsResult{
		tags:      map[string]string{},
		outbounds: map[string]map[string]any{},
	}
	wanted := 0
	for _, e := range entries {
		if e.Route == "proxy" && e.Server != "" {
			wanted++
		}
	}
	if wanted == 0 {
		return res
	}
	rows := servers
	currentIdentity := serverIdentity(current)
	resolved := map[string]*Server{}
	for _, e := range entries {
		if e.Route != "proxy" || e.Server == "" {
			continue
		}
		name := e.Server
		row, ok := resolved[name]
		if !ok {
			row = findServer(name, rows)
			resolved[name] = row
		}
		var outbound map[string]any
		if row != nil {
			outbound, _ = serverOutbound(*row)
		}
		if row == nil || outbound == nil {
			res.warnings = append(res.warnings,
				fmt.Sprintf("правило %s: сервер «%s» не найден — веду через текущий", e.Domain, name))
			continue
		}
		if serverIdentity(*row) == currentIdentity {
			continue
		}
		tag := serverTag(*row)
		res.tags[e.Domain] = tag
		if _, exists := res.outbounds[tag]; !exists {
			ob := copyMap(outbound)
			ob["tag"] = tag
			res.outbounds[tag] = ob
		}
	}
	return res
}

// dnsSection — DNS-секция Xray: DoH для внешнего мира, direct — через
// 77.88.8.8. hosts — bootstrap-IP сервера; directDomains — домены, которые
// маршрутизируются напрямую (их DNS тоже прямой).
func dnsSection(serverHost string, hosts map[string][]string, directDomains []string) map[string]any {
	hostsMap := map[string][]string{}
	hasHosts := false
	for host, values := range hosts {
		name := strings.TrimSpace(host)
		var ips []string
		for _, ip := range values {
			if t := strings.TrimSpace(ip); t != "" {
				ips = append(ips, t)
			}
		}
		if name != "" && len(ips) > 0 {
			hostsMap[name] = ips
			hasHosts = true
		}
	}
	ruDomains := []string{"geosite:category-ru", "geosite:private"}
	for _, domain := range normaliseDomains(directDomains) {
		// DNS-секция понимает domain/full/geosite; ext/regexp — нет.
		// geoip-категории — IP-условия, в доменный список DNS их не несём.
		if strings.HasPrefix(domain, "ext:") || strings.HasPrefix(domain, "regexp:") ||
			strings.HasPrefix(domain, "keyword:") || strings.HasPrefix(domain, "geoip:") {
			continue
		}
		rule := domainRule(domain)
		if rule != "" && !containsString(ruDomains, rule) {
			ruDomains = append(ruDomains, rule)
		}
	}
	serverHost = strings.TrimSpace(serverHost)
	if serverHost != "" && !isIPLike(serverHost) {
		if _, ok := hostsMap[serverHost]; !ok {
			ruDomains = append(ruDomains, "domain:"+serverHost)
		}
	}
	servers := []map[string]any{{"address": DnsRuServer, "domains": ruDomains}}
	for _, address := range DnsDohServers {
		servers = append(servers, map[string]any{"address": address})
	}
	section := map[string]any{"servers": servers, "queryStrategy": "UseIPv4"}
	if hasHosts {
		section["hosts"] = hostsMap
	}
	return section
}

func containsString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

// orderedOutbounds — outbounds с маршрутом по умолчанию первым (catch-all
// правила нет). extra — серверы из правил «домен → свой сервер».
func orderedOutbounds(server Server, mode string, extra []map[string]any) ([]map[string]any, error) {
	if len(server.Outbound) == 0 {
		return nil, fmt.Errorf("сервер без outbound: нет protocol/proxy-данных")
	}
	direct := map[string]any{"tag": "direct", "protocol": "freedom"}
	proxy := copyMap(server.Outbound)
	var order []map[string]any
	if mode == "all" {
		order = []map[string]any{proxy, direct}
	} else {
		order = []map[string]any{direct, proxy}
	}
	order = append(order, extra...)
	order = append(order, map[string]any{"tag": "block", "protocol": "blackhole"})
	return order, nil
}

// Нормализация режимов.

// NormaliseRoutingMode — значение “routing_mode“ из конфига; неизвестное —
// “blocked“.
func NormaliseRoutingMode(value string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	if mode == "blocked" || mode == "all" {
		return mode
	}
	return "blocked"
}

// NormaliseDiscordVia — маршрут Discord; без ключа и при мусоре — “zapret“.
func NormaliseDiscordVia(value string) string {
	mode := strings.ToLower(strings.TrimSpace(value))
	if mode == "zapret" || mode == "vpn" {
		return mode
	}
	return "zapret"
}

// ---- генерация ----

func toSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

func domainList(domains []string) []string {
	result := make([]string, 0, len(domains))
	for _, d := range domains {
		result = append(result, domainRule(d))
	}
	return result
}

func insertAt(rules []map[string]any, i int, rule map[string]any) []map[string]any {
	rules = append(rules, nil)
	copy(rules[i+1:], rules[i:])
	rules[i] = rule
	return rules
}

func sortedExtraOutbounds(outbounds map[string]map[string]any) []map[string]any {
	tags := make([]string, 0, len(outbounds))
	for tag := range outbounds {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	result := make([]map[string]any, 0, len(tags))
	for _, tag := range tags {
		result = append(result, outbounds[tag])
	}
	return result
}

// BuildConfig настраивает локальный прокси и маршрутизацию.
// В режиме blocked первым идёт direct
// outbound; “all“ — сервер первым. TUN принудительно даёт режим “all“.
func BuildConfig(in Input) (BuiltConfig, error) {
	warnings := []string{}
	mode := NormaliseRoutingMode(in.RoutingMode)
	if in.tunFull() {
		// Полный туннель: маршрут по умолчанию обязан быть proxy — иначе
		// direct-выход Xray снова попадает в перехват и зацикливается.
		mode = "all"
	}

	rulesMap := routes.NormaliseRoutes(in.UserRoutes)
	var userDirect, userProxy []string
	for _, e := range rulesMap {
		if e.Route == "direct" {
			userDirect = append(userDirect, e.Domain)
		} else {
			userProxy = append(userProxy, e.Domain)
		}
	}
	if in.tunFull() {
		// Пользовательские direct-правила под TUN тоже зациклились бы.
		userDirect = nil
	}
	current := in.Server
	if in.CurrentServer != nil {
		current = *in.CurrentServer
	}
	targets := proxyTargets(append(rulesMap, profileEntries(in.ProfileRoutes)...), current, in.Servers)
	warnings = append(warnings, targets.warnings...)

	proxyDomains := append([]string{}, ProxyDomains...)
	// YouTube и Discord решаются своими флагами: включённый YouTube не должен
	// утягивать за собой Discord. Резервный режим отправляет в прокси обе
	// группы. discord_via="zapret" сильнее эскалации.
	discordZapret := NormaliseDiscordVia(in.DiscordVia) == "zapret"
	extraDomains := in.ExtraDomains
	priorityProxyDomains := in.PriorityProxyDomains
	if discordZapret && !in.CatalogAuthoritative && !in.CatalogStreams && !hasServiceRoute(in, "discord") {
		notDiscord := func(entry string) bool {
			name := normaliseDomains([]string{entry})
			return len(name) == 0 || !discordGroup[name[0]]
		}
		var filteredExtra, filteredPriority []string
		for _, d := range extraDomains {
			if notDiscord(d) {
				filteredExtra = append(filteredExtra, d)
			}
		}
		for _, d := range priorityProxyDomains {
			if notDiscord(d) {
				filteredPriority = append(filteredPriority, d)
			}
		}
		extraDomains, priorityProxyDomains = filteredExtra, filteredPriority
	}
	youtubeProxied := in.StreamViaProxy
	discordProxied := in.DiscordViaProxy || !discordZapret
	if youtubeProxied && !in.CatalogAuthoritative && !in.CatalogStreams && !hasServiceRoute(in, "youtube") {
		proxyDomains = append(proxyDomains, YoutubeStreamDomains...)
	}
	if discordProxied && !in.CatalogAuthoritative && !in.CatalogStreams && !hasServiceRoute(in, "discord") {
		proxyDomains = append(proxyDomains, DiscordStreamDomains...)
	}
	// Доменные группы каталога (не-legacy: demo_media, пользовательские).
	// Группы с matcher'ами нового образца компилируются ниже полным
	// набором (домены — точные/суффиксы отдельно), legacy Domains не дублируем.
	for _, sr := range in.ServiceRoutes {
		if sr.Path == "proxy" && !serviceRouteHasMatchers(sr) {
			proxyDomains = append(proxyDomains, sr.xrayDomains()...)
		}
	}
	for _, d := range extraDomains {
		if d != "" {
			proxyDomains = append(proxyDomains, d)
		}
	}
	userDirectSet := toSet(userDirect)
	userProxySet := toSet(userProxy)
	var auditDirect []string
	for _, d := range normaliseDomains(in.DirectDomains) {
		if !userDirectSet[d] && !userProxySet[d] {
			auditDirect = append(auditDirect, d)
		}
	}
	if mode == "all" {
		// В режиме "all" прямой маршрут аудита уводит трафик мимо VPN.
		auditDirect = nil
	}
	auditDirectSet := toSet(auditDirect)
	var streamDirect []string
	if mode != "all" {
		// В режиме "all" потоковые группы не исключение: иначе «всё,
		// кроме РФ» оставляло бы их на прямом канале мимо VPN.
		var directStream []string
		if !in.CatalogAuthoritative && !in.CatalogStreams && !youtubeProxied && !hasServiceRoute(in, "youtube") {
			directStream = append(directStream, YoutubeStreamDomains...)
		}
		if !in.CatalogAuthoritative && !in.CatalogStreams && !discordProxied && !hasServiceRoute(in, "discord") {
			directStream = append(directStream, DiscordStreamDomains...)
		}
		for _, sr := range in.ServiceRoutes {
			if sr.Path != "proxy" && !serviceRouteHasMatchers(sr) {
				directStream = append(directStream, sr.xrayDomains()...)
			}
		}
		for _, d := range normaliseDomains(directStream) {
			if !userDirectSet[d] && !userProxySet[d] && !auditDirectSet[d] {
				streamDirect = append(streamDirect, d)
			}
		}
	}
	proxyKeys := []string{}
	for _, d := range normaliseDomains(proxyDomains) {
		if !userDirectSet[d] && !userProxySet[d] && !auditDirectSet[d] {
			proxyKeys = append(proxyKeys, d)
		}
	}
	priorityKeys := []string{}
	for _, d := range normaliseDomains(priorityProxyDomains) {
		if !userDirectSet[d] && !userProxySet[d] && !auditDirectSet[d] {
			priorityKeys = append(priorityKeys, d)
		}
	}
	prioritySet := toSet(priorityKeys)
	if len(prioritySet) > 0 {
		var filtered []string
		for _, d := range proxyKeys {
			if !prioritySet[d] {
				filtered = append(filtered, d)
			}
		}
		proxyKeys = filtered
	}

	drouteTag := "direct"
	if in.GameViaProxy {
		drouteTag = "proxy"
	}
	rules := []map[string]any{
		{
			"type": "field", "inboundTag": []string{"droute"},
			"outboundTag": drouteTag,
		},
	}
	var deferredBuiltins []map[string]any
	verifyRule := map[string]any{
		"type": "field", "outboundTag": "proxy",
		"domain": []string{domainRule(VerifyHost)},
	}
	if in.FinalBlock {
		// Exhausted unmatched policy traffic must reach the terminal block
		// before built-in proxy/direct exceptions; explicit profile and user
		// routes plus internal API/DNS/droute handling stay ahead of it.
		deferredBuiltins = append(deferredBuiltins, verifyRule)
		if !in.tunFull() {
			deferredBuiltins = append(deferredBuiltins, map[string]any{
				"type": "field", "outboundTag": "proxy",
				"domain": []string{"domain:api.telegram.org"},
			})
		}
	} else {
		rules = append(rules, verifyRule)
		if !in.tunFull() {
			// Bot API Telegram не должен уходить напрямую даже если попал в
			// direct-списки: health и бот получают TimeoutError.
			rules = append(rules, map[string]any{
				"type": "field", "outboundTag": "proxy",
				"domain": []string{"domain:api.telegram.org"},
			})
		}
	}
	if in.tunFull() {
		// В TUN отвечаем на любые запросы :53 внутри Xray его DoH-апстримами.
		rules = insertAt(rules, 0, map[string]any{
			"type": "field", "port": "53", "outboundTag": "dns",
		})
	}
	// Explicit raw user routes stay below the protected engine rules above.
	// Policy/profile-enabled and dynamic captured modes keep longest-suffix
	// precedence; legacy static Xray without a profile preserves the historical
	// emission order (all direct raw rules before proxy raw rules).
	rawSuffixOrder := RawRouteSuffixOrder(in)
	rawUserRoutes := make([]ProfileRoute, 0, len(rulesMap))
	for _, e := range rulesMap {
		if e.Route == "direct" && in.tunFull() {
			continue
		}
		rawUserRoutes = append(rawUserRoutes, ProfileRoute{Target: e.Domain, Path: e.Route, Server: e.Server, Raw: true})
	}
	if rawSuffixOrder {
		OrderProfile(rawUserRoutes)
		for _, route := range rawUserRoutes {
			tag := route.Path
			if route.Path == "proxy" && route.Server != "" {
				if named := targets.tags[route.Target]; named != "" {
					tag = named
				}
			}
			appendRouteRules(&rules, []string{route.Target}, tag)
		}
	} else {
		var userDirect []string
		proxyGroups := map[string][]string{}
		var tagOrder []string
		for _, route := range rawUserRoutes {
			if route.Path == "direct" {
				userDirect = append(userDirect, route.Target)
				continue
			}
			tag := route.Path
			if route.Server != "" {
				if named := targets.tags[route.Target]; named != "" {
					tag = named
				}
			}
			if _, ok := proxyGroups[tag]; !ok {
				tagOrder = append(tagOrder, tag)
			}
			proxyGroups[tag] = append(proxyGroups[tag], route.Target)
		}
		if len(userDirect) > 0 {
			appendRouteRules(&rules, userDirect, "direct")
		}
		// "proxy" first as before schema v2; named tags follow sorted.
		sort.Slice(tagOrder, func(i, j int) bool {
			pi, pj := tagOrder[i] != "proxy", tagOrder[j] != "proxy"
			if pi != pj {
				return !pi
			}
			return tagOrder[i] < tagOrder[j]
		})
		for _, tag := range tagOrder {
			appendRouteRules(&rules, proxyGroups[tag], tag)
		}
	}
	if in.FinalBlock {
		// Eligible unmatched captured traffic is exhausted by the profile
		// policy; block it before observation layers and built-in fallback
		// routes while keeping explicit user/profile rules above. Xray rejects
		// empty field rules, so match both captured transports explicitly.
		rules = append(rules, map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": "block"})
		rules = append(rules, deferredBuiltins...)
	}
	if len(auditDirect) > 0 {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "direct",
			"domain": domainList(auditDirect),
		})
	}
	if len(priorityKeys) > 0 {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "proxy",
			"domain": domainList(priorityKeys),
		})
	}
	if len(streamDirect) > 0 {
		// YouTube и Discord закрывает zapret — мимо VPN.
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "direct",
			"domain": domainList(streamDirect),
		})
	}
	// Не-доменные matchers каталога (IP/CIDR/порт/протокол/процесс/игровой
	// порт): после строгих пользовательских/приоритетных правил и direct
	// stream-правил, но до общих geo-правил direct — строгий VPN/block не
	// маскируется общим правилом процесса/порта.
	if mode != "all" {
		for _, sr := range in.ServiceRoutes {
			if sr.Path != "proxy" {
				rules = append(rules, XrayServiceRules(sr, "direct")...)
			}
		}
	}
	for _, sr := range in.ServiceRoutes {
		if sr.Path == "proxy" {
			rules = append(rules, XrayServiceRules(sr, "proxy")...)
		}
	}
	if in.BlockedRule != "" {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "proxy",
			"domain": []string{in.BlockedRule},
		})
	}
	rules = append(rules, map[string]any{
		// Telegram Desktop в MTProto ходит на IP без домена: правило по IP
		// обязано стоять выше geoip:ru (часть подсетей Telegram — российские).
		"type": "field", "outboundTag": "proxy",
		"ip": []string{"geoip:telegram"},
	})
	privateOnlyGeo := in.tunFull() || in.UnknownPolicyEligible && in.UnknownPolicyVPN
	if privateOnlyGeo {
		// Полный туннель or managed VPN-only unknown policy: публичные
		// geo-исключения (RU) не должны уводить трафик напрямую.
		rules = append(rules,
			map[string]any{"type": "field", "outboundTag": "direct",
				"domain": []string{"geosite:private"}},
			map[string]any{"type": "field", "outboundTag": "direct",
				"ip": []string{"geoip:private"}})
	} else {
		rules = append(rules,
			map[string]any{"type": "field", "outboundTag": "direct",
				"domain": []string{"geosite:category-ru", "geosite:private"}},
			map[string]any{"type": "field", "outboundTag": "direct",
				"ip": []string{"geoip:ru", "geoip:private"}})
	}
	if len(proxyKeys) > 0 {
		// Пустой список — не правило: Xray отвергает правило без действующих
		// полей и валил бы весь конфиг.
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "proxy",
			"domain": domainList(proxyKeys),
		})
	}
	if len(DohIPs) > 0 {
		// DoH-серверы по IP — в туннель. Правило последнее.
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "proxy",
			"ip": append([]string{}, DohIPs...),
		})
	}
	dnsExcluded := map[string]bool{}
	for d := range prioritySet {
		dnsExcluded[d] = true
	}
	for service := range serviceDomains {
		for _, d := range serviceDomains[service] {
			if prioritySet[d] {
				dnsExcluded["geosite:"+service] = true
				break
			}
		}
	}
	var dnsDirect []string
	for _, d := range append(append([]string{}, userDirect...), auditDirect...) {
		if !dnsExcluded[d] {
			dnsDirect = append(dnsDirect, d)
		}
	}
	for _, d := range streamDirect {
		if !dnsExcluded[d] {
			dnsDirect = append(dnsDirect, d)
		}
	}

	// Контракт портов: локальные порты инбаундов — конечные целые 1..65535.
	if in.Port < 1 || in.Port > 65535 {
		return BuiltConfig{}, fmt.Errorf("port: порт %d вне диапазона 1..65535", in.Port)
	}
	droutePort := in.DroutePort
	if droutePort == 0 {
		droutePort = DefaultDroutePort
	}
	if droutePort < 1 || droutePort > 65535 {
		return BuiltConfig{}, fmt.Errorf("droute_port: порт %d вне диапазона 1..65535", droutePort)
	}
	statsPort := in.XrayStatsPort
	if statsPort == 0 {
		statsPort = DefaultXrayStatsPort
	}

	// Три инбаунда обязаны иметь РАЗНЫЕ порты: конфликт снимается сдвигом на
	// свободный порт с явным предупреждением.
	portsUsed := map[int]bool{statsPort: true}
	uniquePort := func(value int) int {
		port := value
		if port < 1 || port > 65535 {
			port = 0
		}
		for ; portsUsed[port] && port <= 65535; port++ {
		}
		if port > 65535 {
			if value >= 1 && value <= 65535 {
				// Потолок достигнут и занят — поиск по всему диапазону.
				port = 1
				for ; portsUsed[port] && port <= 65535; port++ {
				}
			} else {
				port = value // за границей — оставляем как есть
			}
		}
		portsUsed[port] = true
		return port
	}
	inPort := uniquePort(in.Port)
	drouteFinal := uniquePort(droutePort)
	if inPort != in.Port || drouteFinal != droutePort {
		warnings = append(warnings, fmt.Sprintf(
			"конфликт портов инбаундов — сдвинуты: in=%d, droute=%d", inPort, drouteFinal))
	}
	rules = insertAt(rules, 0, map[string]any{
		"type": "field", "inboundTag": []string{"api"}, "outboundTag": "api",
	})

	extraList := sortedExtraOutbounds(targets.outbounds)
	outbounds, err := orderedOutbounds(in.Server, mode, extraList)
	if err != nil {
		return BuiltConfig{}, err
	}
	if in.tunFull() {
		outbounds = append(outbounds, map[string]any{
			"tag": "dns", "protocol": "dns",
			"settings": map[string]any{"nonIPQuery": "drop"},
		})
	}
	domainStrategy := "IPIfNonMatch"
	if in.tunFull() {
		domainStrategy = "AsIs"
	}

	built := map[string]any{
		"log":   map[string]any{"loglevel": "warning", "access": "none"},
		"stats": map[string]any{},
		"policy": map[string]any{
			"levels": map[string]any{"0": map[string]any{
				"statsUserUplink": true, "statsUserDownlink": true}},
			"system": map[string]any{
				"statsInboundUplink": true, "statsInboundDownlink": true},
		},
		"api": map[string]any{"tag": "api", "services": []string{"StatsService"}},
		"dns": dnsSection(in.Server.Host, in.DnsHosts, dnsDirect),
		"inbounds": []map[string]any{
			{
				"tag": "api", "listen": "127.0.0.1", "port": statsPort,
				"protocol": "dokodemo-door",
				"settings": map[string]any{"address": "127.0.0.1"},
			},
			{
				"tag": "in", "listen": "127.0.0.1", "port": inPort,
				"protocol": "mixed", // SOCKS и HTTP на одном порту
				"settings": map[string]any{"udp": true, "auth": "noauth"},
				"sniffing": map[string]any{"enabled": true, "destOverride": []string{"http", "tls"}},
			},
			{
				"tag": "droute", "listen": "127.0.0.1", "port": drouteFinal,
				"protocol": "socks",
				"settings": map[string]any{"auth": "noauth", "udp": true},
			},
		},
		// ВАЖНО: первый outbound — маршрут по умолчанию.
		"outbounds": outbounds,
		"routing": map[string]any{
			// В TUN — AsIs: Xray не резолвит сам по IP, DNS приложений
			// перехватывает правило :53 → dns.
			"domainStrategy": domainStrategy,
			"rules":          rules,
		},
	}
	if err := addProfileRoutes(in, built, targets); err != nil {
		return BuiltConfig{}, err
	}
	return BuiltConfig{Config: built, Warnings: warnings}, nil
}
