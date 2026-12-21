// Package servicecatalog — версионируемый каталог групп сервисов
// (v1): встроенные группы + пользовательский слой из настроек
// service_catalog. Чистая доменная логика: без ОС, сети и диска.
//
// В каталоге нет команд и путей к исполняемым файлам: только данные
// сопоставления (домены/IP/порты/процессы) и идентификаторы механизмов
// из явного allow-list. Неизвестный механизм, пустой id/упорядоченная
// цепочка или мусорный matcher — ошибка компиляции.
package servicecatalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// Version — версия формата каталога сервисов (v1).
const Version = 1

// LegacyKind — привязка группы к устаревшей настройке-намерению
// (youtube_via_vpn / discord_via / telegram_mode). Не задаётся
// пользователем: выставляется только встроенным группам.
type LegacyKind string

const (
	LegacyNone      LegacyKind = ""
	LegacyStreamA   LegacyKind = "stream_a"  // youtube_via_vpn
	LegacyStreamB   LegacyKind = "stream_b"  // discord_via
	LegacyMessenger LegacyKind = "messenger" // telegram_mode
)

// AllowedMechanisms — доверенные идентификаторы механизмов/путей.
var AllowedMechanisms = []string{"direct", "proxy", "vpn", "zapret", "tgws", "xray"}

// AllowedClasses — классы трафика групп.
var AllowedClasses = []string{"stream", "messenger", "proxy", "audit", "custom"}

// AllowedProtocols — допустимые протоколы matchers.
var AllowedProtocols = []string{"tcp", "udp", "any", "https", "http", "tls", "mtproto"}

// AllowedRequires — допустимые требуемые возможности.
var AllowedRequires = []string{"vpn", "zapret", "tgws", "xray", "droute", "tun"}

const (
	maxCatalogBytes = 256 * 1024
	maxGroups       = 64
	maxMatcherItems = 256
	maxPaths        = 8
	maxKeywords     = 32
	maxNameLen      = 128
	maxIDLen        = 64
	maxProcessLen   = 128
)

// Matchers — условия сопоставления группы. Все поля необязательны
// по отдельности, но группа обязана иметь хотя бы один matcher.
type Matchers struct {
	Domains    []string `json:"domains,omitempty"`
	Suffixes   []string `json:"suffixes,omitempty"`
	IPs        []string `json:"ips,omitempty"`
	CIDRs      []string `json:"cidrs,omitempty"`
	Protocols  []string `json:"protocols,omitempty"`
	Ports      []int    `json:"ports,omitempty"`
	PortRanges []string `json:"port_ranges,omitempty"`
	Processes  []string `json:"processes,omitempty"`
	GamePorts  []int    `json:"game_ports,omitempty"`
}

// ProbePolicy — минимальная политика проб группы.
type ProbePolicy struct {
	Paths []string `json:"paths,omitempty"`
}

// Group — группа сервисов каталога.
type Group struct {
	ID           string      `json:"id"`
	Name         string      `json:"name,omitempty"`
	Keywords     []string    `json:"keywords,omitempty"`
	Matchers     Matchers    `json:"matchers"`
	Class        string      `json:"class"`
	Mechanisms   []string    `json:"mechanisms,omitempty"`
	OrderedPaths []string    `json:"ordered_paths"`
	Fallback     string      `json:"fallback,omitempty"`
	ProbePolicy  ProbePolicy `json:"probe_policy"`
	Requires     []string    `json:"requires,omitempty"`
	// Legacy и Removable — внутренние метаданные встроенных групп,
	// в пользовательский JSON не входят и не могут быть заданы.
	Legacy    LegacyKind `json:"-"`
	Removable bool       `json:"-"`
}

// Catalog — эффективный каталог (встроенный + пользовательский слой).
type Catalog struct {
	Version  int     `json:"version"`
	Revision string  `json:"revision,omitempty"`
	Groups   []Group `json:"groups"`
}

// userCatalog — строгий разбор пользовательского слоя. Указатели
// отличают «поле не передано» (для переопределения существующей
// группы) от пустого значения.
type userCatalog struct {
	Version *int        `json:"version,omitempty"`
	Groups  []userGroup `json:"groups,omitempty"`
	Remove  []string    `json:"remove,omitempty"`
}

type userGroup struct {
	ID           string       `json:"id"`
	Name         *string      `json:"name,omitempty"`
	Keywords     *[]string    `json:"keywords,omitempty"`
	Matchers     *Matchers    `json:"matchers,omitempty"`
	Class        *string      `json:"class,omitempty"`
	Mechanisms   *[]string    `json:"mechanisms,omitempty"`
	OrderedPaths *[]string    `json:"ordered_paths,omitempty"`
	Fallback     *string      `json:"fallback,omitempty"`
	ProbePolicy  *ProbePolicy `json:"probe_policy,omitempty"`
	Requires     *[]string    `json:"requires,omitempty"`
}

// Builtin — встроенный каталог (аварийный запас и данные по умолчанию)
// из текущего поведения: домены берутся из domain/config/catalog.json.
func Builtin() Catalog {
	cat := Catalog{
		Version: Version,
		Groups: []Group{
			{
				ID:           "youtube",
				Name:         "YouTube",
				Keywords:     []string{"youtube", "video"},
				Matchers:     Matchers{Domains: config.CatalogDomains("youtube")},
				Class:        "stream",
				Mechanisms:   []string{"zapret", "vpn"},
				OrderedPaths: []string{"zapret", "vpn"},
				Fallback:     "vpn",
				ProbePolicy:  ProbePolicy{Paths: []string{"direct", "zapret", "vpn"}},
				Legacy:       LegacyStreamA,
			},
			{
				ID:           "discord",
				Name:         "Discord",
				Keywords:     []string{"discord", "voice"},
				Matchers:     Matchers{Domains: config.CatalogDomains("discord")},
				Class:        "stream",
				Mechanisms:   []string{"zapret", "vpn"},
				OrderedPaths: []string{"zapret", "vpn"},
				Fallback:     "vpn",
				ProbePolicy:  ProbePolicy{Paths: []string{"direct", "zapret", "vpn"}},
				Legacy:       LegacyStreamB,
			},
			{
				ID:           "telegram",
				Name:         "Telegram",
				Keywords:     []string{"telegram", "messenger"},
				Matchers:     Matchers{Domains: config.CatalogDomains("telegram")},
				Class:        "messenger",
				Mechanisms:   []string{"tgws", "xray"},
				OrderedPaths: []string{"tgws", "xray"},
				Fallback:     "xray",
				ProbePolicy:  ProbePolicy{Paths: []string{"direct", "vpn", "tgws"}},
				Legacy:       LegacyMessenger,
			},
			{
				ID:           "proxy",
				Name:         "Proxy domains",
				Keywords:     []string{"proxy"},
				Matchers:     Matchers{Domains: config.CatalogDomains("proxy")},
				Class:        "proxy",
				Mechanisms:   []string{"proxy"},
				OrderedPaths: []string{"proxy"},
				Fallback:     "proxy",
			},
			{
				ID:           "audit",
				Name:         "Audit",
				Keywords:     []string{"audit"},
				Matchers:     Matchers{Domains: config.CatalogDomains("audit")},
				Class:        "audit",
				Mechanisms:   []string{"direct"},
				OrderedPaths: []string{"direct"},
				Fallback:     "direct",
			},
			{
				ID:           "demo_media",
				Name:         "Демо-медиа",
				Keywords:     []string{"demo", "media"},
				Matchers:     Matchers{Domains: []string{"demo.invalid"}},
				Class:        "stream",
				Mechanisms:   []string{"zapret", "vpn"},
				OrderedPaths: []string{"zapret", "vpn"},
				Fallback:     "vpn",
				ProbePolicy:  ProbePolicy{Paths: []string{"direct", "zapret", "vpn"}},
				Removable:    true,
			},
		},
	}
	cat.Revision = revision(cat)
	return cat
}

// Compile собирает эффективный каталог: встроенный + пользовательский
// слой (groups: новый id — добавить, существующий — переопределить
// переданные поля; remove: удалить removable-группу). Строгая проверка:
// любая ошибка валидации — ошибка компиляции, каталог не меняется.
func Compile(raw any) (Catalog, error) {
	cat := Builtin()
	if raw == nil {
		return cat, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return Catalog{}, errors.New("service_catalog: требуется объект")
	}
	if len(obj) == 0 {
		return cat, nil
	}
	u, err := decodeUser(obj)
	if err != nil {
		return Catalog{}, err
	}
	if u.Version != nil && *u.Version != Version {
		return Catalog{}, fmt.Errorf("service_catalog: неподдерживаемая версия %d (ожидается %d)", *u.Version, Version)
	}
	seenUser := map[string]bool{}
	for _, ug := range u.Groups {
		if !validID(ug.ID) {
			return Catalog{}, fmt.Errorf("service_catalog: некорректный id группы %q", ug.ID)
		}
		if seenUser[ug.ID] {
			return Catalog{}, fmt.Errorf("service_catalog: дубликат группы %q", ug.ID)
		}
		seenUser[ug.ID] = true
		idx := indexOf(cat.Groups, ug.ID)
		if idx >= 0 {
			g, err := mergeGroup(cat.Groups[idx], ug)
			if err != nil {
				return Catalog{}, err
			}
			cat.Groups[idx] = g
			continue
		}
		g, err := newGroup(ug)
		if err != nil {
			return Catalog{}, err
		}
		cat.Groups = append(cat.Groups, g)
		if len(cat.Groups) > maxGroups {
			return Catalog{}, fmt.Errorf("service_catalog: слишком много групп (лимит %d)", maxGroups)
		}
	}
	for _, id := range u.Remove {
		if !validID(id) {
			return Catalog{}, fmt.Errorf("service_catalog: некорректный id для удаления %q", id)
		}
		idx := indexOf(cat.Groups, id)
		if idx < 0 {
			return Catalog{}, fmt.Errorf("service_catalog: неизвестная группа для удаления %q", id)
		}
		if !cat.Groups[idx].Removable {
			return Catalog{}, fmt.Errorf("service_catalog: группа %q не может быть удалена", id)
		}
		cat.Groups = append(cat.Groups[:idx], cat.Groups[idx+1:]...)
	}
	ids := map[string]bool{}
	for i := range cat.Groups {
		if err := validateGroup(&cat.Groups[i]); err != nil {
			return Catalog{}, err
		}
		if ids[cat.Groups[i].ID] {
			return Catalog{}, fmt.Errorf("service_catalog: дубликат группы %q", cat.Groups[i].ID)
		}
		ids[cat.Groups[i].ID] = true
	}
	if len(cat.Groups) == 0 {
		return Catalog{}, errors.New("service_catalog: пустой каталог")
	}
	cat.Version = Version
	cat.Revision = revision(cat)
	return cat, nil
}

// ValidateUser — проверка пользовательского слоя без сохранения.
func ValidateUser(raw any) error {
	_, err := Compile(raw)
	return err
}

func decodeUser(raw any) (userCatalog, error) {
	data, err := json.Marshal(raw)
	if err != nil {
		return userCatalog{}, errors.New("service_catalog: некорректный объект")
	}
	if len(data) > maxCatalogBytes {
		return userCatalog{}, fmt.Errorf("service_catalog: больше лимита %d байт", maxCatalogBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var u userCatalog
	if err := dec.Decode(&u); err != nil {
		return userCatalog{}, fmt.Errorf("service_catalog: %v", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return userCatalog{}, errors.New("service_catalog: лишние данные")
	}
	return u, nil
}

func mergeGroup(base Group, ug userGroup) (Group, error) {
	if base.Legacy != LegacyNone && (ug.OrderedPaths != nil || ug.Fallback != nil || ug.Mechanisms != nil) {
		return Group{}, fmt.Errorf("service_catalog: группа %q управляется устаревшими настройками; меняйте её цепочку через них", base.ID)
	}
	g := cloneGroup(base)
	if ug.Name != nil {
		g.Name = *ug.Name
	}
	if ug.Keywords != nil {
		g.Keywords = append([]string(nil), (*ug.Keywords)...)
	}
	if ug.Matchers != nil {
		g.Matchers = cloneMatchers(*ug.Matchers)
	}
	if ug.Class != nil {
		g.Class = *ug.Class
	}
	if ug.Mechanisms != nil {
		g.Mechanisms = append([]string(nil), (*ug.Mechanisms)...)
	}
	if ug.OrderedPaths != nil {
		g.OrderedPaths = append([]string(nil), (*ug.OrderedPaths)...)
		if ug.Mechanisms == nil {
			// Новые пути из allow-list расширяют объявленные механизмы.
			g.Mechanisms = unionStrings(g.Mechanisms, g.OrderedPaths)
		}
		if ug.Fallback == nil && !containsString(g.OrderedPaths, g.Fallback) && len(g.OrderedPaths) > 0 {
			g.Fallback = g.OrderedPaths[len(g.OrderedPaths)-1]
		}
	}
	if ug.Fallback != nil {
		g.Fallback = *ug.Fallback
	}
	if ug.ProbePolicy != nil {
		g.ProbePolicy = ProbePolicy{Paths: append([]string(nil), ug.ProbePolicy.Paths...)}
	}
	if ug.Requires != nil {
		g.Requires = append([]string(nil), (*ug.Requires)...)
	}
	if err := validateGroup(&g); err != nil {
		return Group{}, err
	}
	return g, nil
}

func newGroup(ug userGroup) (Group, error) {
	g := Group{ID: ug.ID, Class: "stream", Removable: true}
	if ug.Class != nil {
		g.Class = *ug.Class
	}
	if ug.Name != nil {
		g.Name = *ug.Name
	}
	if ug.Keywords != nil {
		g.Keywords = append([]string(nil), (*ug.Keywords)...)
	}
	if ug.Matchers == nil {
		return Group{}, fmt.Errorf("service_catalog: группа %q: нужны matchers", ug.ID)
	}
	g.Matchers = cloneMatchers(*ug.Matchers)
	if ug.OrderedPaths == nil {
		return Group{}, fmt.Errorf("service_catalog: группа %q: нужна ordered_paths", ug.ID)
	}
	g.OrderedPaths = append([]string(nil), (*ug.OrderedPaths)...)
	if ug.Mechanisms != nil {
		g.Mechanisms = append([]string(nil), (*ug.Mechanisms)...)
	} else {
		g.Mechanisms = unionStrings(nil, g.OrderedPaths)
	}
	if ug.Fallback != nil {
		g.Fallback = *ug.Fallback
	} else if len(g.OrderedPaths) > 0 {
		g.Fallback = g.OrderedPaths[len(g.OrderedPaths)-1]
	}
	if ug.ProbePolicy != nil {
		g.ProbePolicy = ProbePolicy{Paths: append([]string(nil), ug.ProbePolicy.Paths...)}
	}
	if ug.Requires != nil {
		g.Requires = append([]string(nil), (*ug.Requires)...)
	}
	if err := validateGroup(&g); err != nil {
		return Group{}, err
	}
	return g, nil
}

// validateGroup — строгая проверка группы каталога.
func validateGroup(g *Group) error {
	if !validID(g.ID) {
		return fmt.Errorf("service_catalog: некорректный id группы %q", g.ID)
	}
	if len(g.Name) > maxNameLen || hasControl(g.Name) {
		return fmt.Errorf("service_catalog: группа %q: некорректное имя", g.ID)
	}
	if len(g.Keywords) > maxKeywords {
		return fmt.Errorf("service_catalog: группа %q: слишком много keywords", g.ID)
	}
	for i, k := range g.Keywords {
		if !validKeyword(k) {
			return fmt.Errorf("service_catalog: группа %q: некорректный keyword %q", g.ID, k)
		}
		g.Keywords[i] = strings.ToLower(k)
	}
	if !inList(g.Class, AllowedClasses) {
		return fmt.Errorf("service_catalog: группа %q: неизвестный класс %q", g.ID, g.Class)
	}
	if len(g.OrderedPaths) == 0 || len(g.OrderedPaths) > maxPaths {
		return fmt.Errorf("service_catalog: группа %q: ordered_paths должен быть непустым (до %d)", g.ID, maxPaths)
	}
	if len(g.Mechanisms) == 0 || len(g.Mechanisms) > maxPaths {
		return fmt.Errorf("service_catalog: группа %q: mechanisms должен быть непустым (до %d)", g.ID, maxPaths)
	}
	for _, m := range g.Mechanisms {
		if !inList(m, AllowedMechanisms) {
			return fmt.Errorf("service_catalog: группа %q: неизвестный механизм %q", g.ID, m)
		}
	}
	if err := uniqueList("mechanisms", g.Mechanisms); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if err := uniqueList("ordered_paths", g.OrderedPaths); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	for _, p := range g.OrderedPaths {
		if !inList(p, AllowedMechanisms) {
			return fmt.Errorf("service_catalog: группа %q: неизвестный путь %q", g.ID, p)
		}
		if !containsString(g.Mechanisms, p) {
			return fmt.Errorf("service_catalog: группа %q: путь %q не объявлен в mechanisms", g.ID, p)
		}
	}
	if g.Fallback == "" || !containsString(g.OrderedPaths, g.Fallback) {
		return fmt.Errorf("service_catalog: группа %q: fallback %q должен входить в ordered_paths", g.ID, g.Fallback)
	}
	for _, p := range g.ProbePolicy.Paths {
		if !inList(p, AllowedMechanisms) {
			return fmt.Errorf("service_catalog: группа %q: неизвестный путь probe_policy %q", g.ID, p)
		}
	}
	if err := uniqueList("probe_policy.paths", g.ProbePolicy.Paths); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if len(g.ProbePolicy.Paths) > maxPaths {
		return fmt.Errorf("service_catalog: группа %q: слишком много probe_policy.paths", g.ID)
	}
	for _, r := range g.Requires {
		if !inList(r, AllowedRequires) {
			return fmt.Errorf("service_catalog: группа %q: неизвестное требование %q", g.ID, r)
		}
	}
	if err := uniqueList("requires", g.Requires); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if len(g.Requires) > maxPaths {
		return fmt.Errorf("service_catalog: группа %q: слишком много requires", g.ID)
	}
	// Matchers.
	m := &g.Matchers
	if err := validateDomains(m); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	for i, p := range m.Protocols {
		norm := strings.ToLower(strings.TrimSpace(p))
		if norm == "" {
			return fmt.Errorf("service_catalog: группа %q: пустой протокол", g.ID)
		}
		m.Protocols[i] = norm
	}
	if err := validateProtocols(m.Protocols); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if err := validatePorts("ports", m.Ports, 1); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if err := validatePortRanges(m); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if err := validatePorts("game_ports", m.GamePorts, 1024); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	for i, proc := range m.Processes {
		if !validProcess(proc) {
			return fmt.Errorf("service_catalog: группа %q: некорректный процесс %q", g.ID, proc)
		}
		m.Processes[i] = proc
	}
	if len(m.Processes) > 64 {
		return fmt.Errorf("service_catalog: группа %q: слишком много processes", g.ID)
	}
	if err := uniqueList("processes", m.Processes); err != nil {
		return fmt.Errorf("service_catalog: группа %q: %v", g.ID, err)
	}
	if matcherCount(m) == 0 {
		return fmt.Errorf("service_catalog: группа %q: пустые matchers", g.ID)
	}
	return nil
}

func validateDomains(m *Matchers) error {
	if len(m.Domains) > maxMatcherItems || len(m.Suffixes) > maxMatcherItems {
		return fmt.Errorf("слишком много доменов (лимит %d)", maxMatcherItems)
	}
	for i, d := range m.Domains {
		norm, err := normalizeDomain(d)
		if err != nil {
			return fmt.Errorf("некорректный домен %q", d)
		}
		m.Domains[i] = norm
	}
	for i, s := range m.Suffixes {
		s = strings.TrimPrefix(strings.TrimSpace(s), ".")
		norm, err := normalizeDomain(s)
		if err != nil {
			return fmt.Errorf("некорректный суффикс домена %q", s)
		}
		m.Suffixes[i] = norm
	}
	if err := uniqueList("domains", m.Domains); err != nil {
		return err
	}
	if err := uniqueList("suffixes", m.Suffixes); err != nil {
		return err
	}
	if len(m.IPs) > maxMatcherItems || len(m.CIDRs) > maxMatcherItems {
		return fmt.Errorf("слишком много адресов (лимит %d)", maxMatcherItems)
	}
	for i, ip := range m.IPs {
		addr, err := netip.ParseAddr(strings.TrimSpace(ip))
		if err != nil {
			return fmt.Errorf("некорректный IP %q", ip)
		}
		m.IPs[i] = addr.String()
	}
	for i, c := range m.CIDRs {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(c))
		if err != nil {
			return fmt.Errorf("некорректный CIDR %q", c)
		}
		m.CIDRs[i] = prefix.Masked().String()
	}
	if err := uniqueList("ips", m.IPs); err != nil {
		return err
	}
	return uniqueList("cidrs", m.CIDRs)
}

// validatePortRanges проверяет и нормализует диапазоны портов вида
// "1000-2000": границы целые 1..65535 и from <= to.
func validatePortRanges(m *Matchers) error {
	if len(m.PortRanges) == 0 {
		m.PortRanges = nil
		return nil
	}
	if len(m.PortRanges) > 64 {
		return errors.New("слишком много port_ranges")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(m.PortRanges))
	for _, raw := range m.PortRanges {
		text := strings.TrimSpace(raw)
		fromS, toS, ok := strings.Cut(text, "-")
		if !ok || strings.Contains(toS, "-") || strings.TrimSpace(fromS) != fromS || strings.TrimSpace(toS) != toS {
			return fmt.Errorf("некорректный диапазон портов %q", raw)
		}
		from, err1 := strconv.Atoi(fromS)
		to, err2 := strconv.Atoi(toS)
		if err1 != nil || err2 != nil || from < 1 || to > 65535 || from > to {
			return fmt.Errorf("некорректный диапазон портов %q", raw)
		}
		norm := fmt.Sprintf("%d-%d", from, to)
		if seen[norm] {
			return fmt.Errorf("port_ranges: повтор %q", norm)
		}
		seen[norm] = true
		out = append(out, norm)
	}
	m.PortRanges = out
	return nil
}

func validateProtocols(list []string) error {
	if len(list) > 16 {
		return errors.New("слишком много protocols")
	}
	for _, p := range list {
		if !inList(p, AllowedProtocols) {
			return fmt.Errorf("неизвестный протокол %q", p)
		}
	}
	return uniqueList("protocols", list)
}

func validatePorts(name string, list []int, min int) error {
	if len(list) > 64 {
		return fmt.Errorf("слишком много %s", name)
	}
	seen := map[int]bool{}
	for _, n := range list {
		if n < min || n > 65535 {
			return fmt.Errorf("%s: порт %d вне диапазона %d..65535", name, n, min)
		}
		if seen[n] {
			return fmt.Errorf("%s: повтор порта %d", name, n)
		}
		seen[n] = true
	}
	return nil
}

// normalizeDomain — строчный ASCII-домен из букв/цифр/дефиса/точек;
// без схемы, пути, wildcard и пробелов.
func normalizeDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if d == "" || len(d) > 253 || strings.ContainsAny(d, " /\\:*?<>|;$`'\"()[]{}") {
		return "", errors.New("invalid")
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return "", errors.New("invalid")
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("invalid")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
				continue
			}
			return "", errors.New("invalid")
		}
	}
	last := labels[len(labels)-1]
	for i := 0; i < len(last); i++ {
		if last[i] < 'a' || last[i] > 'z' {
			return "", errors.New("invalid")
		}
	}
	return d, nil
}

func validID(s string) bool {
	if len(s) == 0 || len(s) > maxIDLen || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validKeyword(s string) bool {
	if len(s) == 0 || len(s) > maxIDLen {
		return false
	}
	low := strings.ToLower(s)
	if low[0] < 'a' || low[0] > 'z' {
		return false
	}
	for i := 0; i < len(low); i++ {
		c := low[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validProcess(s string) bool {
	if s == "" || len(s) > maxProcessLen || strings.TrimSpace(s) != s || hasControl(s) {
		return false
	}
	if strings.ContainsAny(s, "/\\:*?<>|;$`'\"()[]{}") {
		return false
	}
	return true
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func matcherCount(m *Matchers) int {
	return len(m.Domains) + len(m.Suffixes) + len(m.IPs) + len(m.CIDRs) +
		len(m.Protocols) + len(m.Ports) + len(m.PortRanges) + len(m.Processes) + len(m.GamePorts)
}

func uniqueList(name string, list []string) error {
	seen := map[string]bool{}
	for _, v := range list {
		if seen[v] {
			return fmt.Errorf("%s: повтор %q", name, v)
		}
		seen[v] = true
	}
	return nil
}

func inList(v string, list []string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func containsString(list []string, v string) bool {
	if v == "" {
		return false
	}
	return inList(v, list)
}

func unionStrings(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, v := range b {
		if !containsString(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func indexOf(groups []Group, id string) int {
	for i := range groups {
		if groups[i].ID == id {
			return i
		}
	}
	return -1
}

func cloneMatchers(m Matchers) Matchers {
	return Matchers{
		Domains:    append([]string(nil), m.Domains...),
		Suffixes:   append([]string(nil), m.Suffixes...),
		IPs:        append([]string(nil), m.IPs...),
		CIDRs:      append([]string(nil), m.CIDRs...),
		Protocols:  append([]string(nil), m.Protocols...),
		Ports:      append([]int(nil), m.Ports...),
		PortRanges: append([]string(nil), m.PortRanges...),
		Processes:  append([]string(nil), m.Processes...),
		GamePorts:  append([]int(nil), m.GamePorts...),
	}
}

func cloneGroup(g Group) Group {
	out := g
	out.Keywords = append([]string(nil), g.Keywords...)
	out.Matchers = cloneMatchers(g.Matchers)
	out.Mechanisms = append([]string(nil), g.Mechanisms...)
	out.OrderedPaths = append([]string(nil), g.OrderedPaths...)
	out.ProbePolicy = ProbePolicy{Paths: append([]string(nil), g.ProbePolicy.Paths...)}
	out.Requires = append([]string(nil), g.Requires...)
	return out
}

// revision — короткая ревизия каталога (sha256 канонического JSON).
func revision(cat Catalog) string {
	core := Catalog{Version: cat.Version, Groups: cat.Groups}
	raw, err := json.Marshal(core)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// Group ищет группу по id.
func (c Catalog) Group(id string) (Group, bool) {
	for _, g := range c.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return Group{}, false
}

// HasGroup — есть ли группа с данным id.
func (c Catalog) HasGroup(id string) bool {
	_, ok := c.Group(id)
	return ok
}

// PlannedGroups возвращает группы, которые оценивает планировщик
// (классы stream и messenger), в порядке каталога.
func (c Catalog) PlannedGroups() []Group {
	var out []Group
	for _, g := range c.Groups {
		if g.Class == "stream" || g.Class == "messenger" {
			out = append(out, g)
		}
	}
	return out
}

// Domains возвращает доменные matchers группы (domains + suffixes) —
// то, что компилируется генераторами в правила по доменам.
func (c Catalog) Domains(id string) []string {
	g, ok := c.Group(id)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(g.Matchers.Domains)+len(g.Matchers.Suffixes))
	seen := map[string]bool{}
	for _, d := range append(append([]string(nil), g.Matchers.Domains...), g.Matchers.Suffixes...) {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// HasEvidenceItem — допустимый id измерения здоровья: группа каталога
// или доверенный механизм-проба.
func (c Catalog) HasEvidenceItem(id string) bool {
	if c.HasGroup(id) {
		return true
	}
	switch id {
	case "vpn", "zapret", "tgws", "tun", "droute":
		return true
	}
	return false
}

// UsesMechanism — использует ли группа данный механизм.
func (g Group) UsesMechanism(name string) bool {
	return containsString(g.Mechanisms, name)
}

// ToMap — представление эффективного каталога для settings.get/RPC.
func (c Catalog) ToMap() map[string]any {
	raw, err := json.Marshal(c)
	if err != nil {
		return map[string]any{"version": c.Version, "groups": []any{}}
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return map[string]any{"version": c.Version, "groups": []any{}}
	}
	return out
}
