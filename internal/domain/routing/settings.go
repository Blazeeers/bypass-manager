// Package routing — декларативные настройки маршрутизации и слои решений
// (QWEN-BYPASS-PLAN P0). Чистая доменная логика: без ОС, сети и диска.
package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

// Path — путь маршрутизации домена/записи оверрайда.
type Path string

const (
	PathDirect Path = "direct"
	PathProxy  Path = "proxy"
	PathBlock  Path = "block"
)

// Source — происхождение записи оверрайда. Приоритет слоёв:
// user > escalation/zapret_off > audit (P1.1).
type Source string

const (
	SourceUser       Source = "user"
	SourceAudit      Source = "audit"
	SourceEscalation Source = "escalation"
	SourceZapretOff  Source = "zapret_off"
)

// ErrUnknownKey — ключ настроек вне справочника маршрутизации.
var ErrUnknownKey = errors.New("неизвестный ключ настроек маршрутизации")

// Канонические дефолты ядра (P0.2.1; расписания — P1.3).
const (
	DefaultMode             = "blocked"
	DefaultDiscordVia       = "zapret"
	DefaultStreamFallback   = true
	DefaultSystemProxy      = true
	DefaultXrayPort         = 10818
	DefaultXrayStatsPort    = 10085
	DefaultHealthMinutes    = 10
	DefaultRouteAuditMinute = 60
	DefaultTunDNS           = "198.18.0.1"
	DefaultTgwsPort         = 1443
	DefaultDRouteSocksPort  = 10819
)

// DefaultTunBypassSubnets — приватные диапазоны вне полного туннеля (P1.4).
var DefaultTunBypassSubnets = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

// Режимы захвата (политика выхода отделена от способа захвата).
const (
	CaptureExistingProxy = "existing_proxy" // только SOCKS-вход, без TUN
	CaptureTunSplit      = "tun_split"      // TUN + единый планировщик (direct/vpn по правилам)
	CaptureTunFull       = "tun_full"       // строгий полный туннель, direct запрещён
)

// Settings — валидированные настройки маршрутизации из state.Data.
type Settings struct {
	Selection         Selection
	Mode              string            // routing_mode: "blocked"|"all"
	YouTubeViaVPN     bool              // youtube_via_vpn
	DiscordVia        string            // discord_via: "zapret"|"vpn"
	StreamFallback    bool              // xray_stream_fallback
	SystemProxy       bool              // xray_system_proxy
	ZapretUserOff     bool              // zapret_user_off (тумблер, P1.2.1)
	XrayPort          int               // xray_port
	XrayStatsPort     int               // xray_stats_port
	UserRoutes        map[string]string // xray_routes: domain -> "direct"|"proxy"
	HealthMinutes     int               // health_minutes: период расписания проб (P1.3)
	RouteAuditMinutes int               // route_audit_minutes: период аудита маршрутов (P1.3)
	TelegramMode      string            // telegram_mode: "xray"|"tgws" (self-heal P1.3; полный P1.5)
	TgwsManualOff     bool              // tgws_manual_off: ручной выключ tg-ws-proxy (P1.3/P1.5)
	TgwsPort          int               // tgws_port: MTProto-порт tg-ws-proxy (P1.5)
	TunEnabled        bool              // фактический захват TUN (tun_split или tun_full)
	CaptureMode       string            // capture_mode: existing_proxy|tun_split|tun_full
	TunDNS            string            // tun_dns: DNS TUN-моста (P1.4; пока не потребляется)
	TunBypassSubnets  []string          // tun_bypass_subnets: CIDR/IP вне туннеля (P1.4)
	DRouteEnabled     bool              // droute_enabled: Droute-механизм (P1.5)
	DRouteSocksPort   int               // droute_socks_port: SOCKS-порт Droute (P1.5)
	DRouteGameEnabled bool              // droute_game_enabled: игровые фильтры через Droute (P1.5)
	// Reachability — адаптивная маршрутизация (ключ reachability). Отсутствующий
	// объект на старой установке — режим off (ReachabilityOff).
	Reachability Reachability
	// RoutingActive — идентификатор активного профиля маршрутизации.
	RoutingActive string
	// ServiceCatalog — эффективный каталог сервисов: встроенный +
	// пользовательский слой service_catalog (v1).
	ServiceCatalog servicecatalog.Catalog
}

// SettingsFrom — настройки из state.Data; отсутствующие и некорректные
// значения дают дефолт (мягкая нормализация, как в domain/config).
func SettingsFrom(data map[string]any) Settings {
	s := Settings{
		Mode:              DefaultMode,
		DiscordVia:        DefaultDiscordVia,
		StreamFallback:    DefaultStreamFallback,
		SystemProxy:       DefaultSystemProxy,
		XrayPort:          DefaultXrayPort,
		XrayStatsPort:     DefaultXrayStatsPort,
		UserRoutes:        map[string]string{},
		HealthMinutes:     DefaultHealthMinutes,
		RouteAuditMinutes: DefaultRouteAuditMinute,
		TelegramMode:      "xray",
		TgwsPort:          DefaultTgwsPort,
		TunDNS:            DefaultTunDNS,
		TunBypassSubnets:  append([]string(nil), DefaultTunBypassSubnets...),
		DRouteSocksPort:   DefaultDRouteSocksPort,
	}
	if data == nil {
		s.CaptureMode = CaptureExistingProxy
		return s
	}
	if v, ok := data["routing_mode"].(string); ok && (v == "blocked" || v == "all") {
		s.Mode = v
	}
	if v, ok := data["youtube_via_vpn"].(bool); ok {
		s.YouTubeViaVPN = v
	}
	if v, ok := data["discord_via"].(string); ok && (v == "zapret" || v == "vpn") {
		s.DiscordVia = v
	}
	if v, ok := data["xray_stream_fallback"].(bool); ok {
		s.StreamFallback = v
	}
	if v, ok := data["xray_system_proxy"].(bool); ok {
		s.SystemProxy = v
	}
	if v, ok := data["zapret_user_off"].(bool); ok {
		s.ZapretUserOff = v
	}
	if v, ok := toInt(data["xray_port"]); ok && v >= 1 && v <= 65535 {
		s.XrayPort = v
	}
	if v, ok := toInt(data["xray_stats_port"]); ok && v >= 1 && v <= 65535 {
		s.XrayStatsPort = v
	}
	if m, err := NormaliseUserRoutes(data["xray_routes"]); err == nil {
		s.UserRoutes = m
	}
	if v, ok := toInt(data["health_minutes"]); ok && v >= 1 && v <= 1440 {
		s.HealthMinutes = v
	}
	if v, ok := toInt(data["route_audit_minutes"]); ok && v >= 1 && v <= 1440 {
		s.RouteAuditMinutes = v
	}
	if v, ok := data["telegram_mode"].(string); ok && (v == "xray" || v == "tgws") {
		s.TelegramMode = v
	}
	if v, ok := data["tgws_manual_off"].(bool); ok {
		s.TgwsManualOff = v
	}
	if v, ok := toInt(data["tgws_port"]); ok && v >= 1 && v <= 65535 {
		s.TgwsPort = v
	}
	if v, ok := data["tun_enabled"].(bool); ok {
		s.TunEnabled = v
	}
	if v, ok := data["capture_mode"].(string); ok && validCaptureMode(v) {
		s.CaptureMode = v
		// Явный режим захвата приоритетнее старого флага; all и
		// tun_enabled не превращаются автоматически в split.
		s.TunEnabled = v == CaptureTunSplit || v == CaptureTunFull
	}
	if s.CaptureMode == "" {
		if s.TunEnabled {
			s.CaptureMode = CaptureTunFull
		} else {
			s.CaptureMode = CaptureExistingProxy
		}
	}
	if v, ok := data["tun_dns"].(string); ok && v != "" {
		s.TunDNS = v
	}
	if v, ok := data["tun_bypass_subnets"].([]any); ok {
		if subs, err := normaliseSubnets(v); err == nil {
			s.TunBypassSubnets = subs
		}
	}
	if v, ok := data["droute_enabled"].(bool); ok {
		s.DRouteEnabled = v
	}
	if v, ok := toInt(data["droute_socks_port"]); ok && v >= 1 && v <= 65535 {
		s.DRouteSocksPort = v
	}
	if v, ok := data["droute_game_enabled"].(bool); ok {
		s.DRouteGameEnabled = v
	}
	if cat, err := servicecatalog.Compile(data["service_catalog"]); err == nil {
		s.ServiceCatalog = cat
	} else {
		s.ServiceCatalog = servicecatalog.Builtin()
	}
	s.Selection, _ = ResolveProfiles(data)
	selectPath := legacySelectPathEnabled(data)
	for _, rule := range s.Selection.Rules {
		if g, ok := s.ServiceCatalog.Group(rule.Service); ok {
			switch g.Legacy {
			case servicecatalog.LegacyStreamA:
				s.YouTubeViaVPN = rule.Path == "vpn"
			case servicecatalog.LegacyStreamB:
				s.DiscordVia = "zapret"
				if rule.Path == "vpn" {
					s.DiscordVia = "vpn"
				}
			case servicecatalog.LegacyMessenger:
				s.TelegramMode = "xray"
				if rule.Path == "tgws" && legacyTGWSSelected(s.Selection, rule, selectPath) {
					s.TelegramMode = "tgws"
				}
			}
		}
		for _, domain := range rule.Domains {
			switch rule.Path {
			case "direct":
				s.UserRoutes[domain] = "direct"
			case "vpn", "block", "tgws":
				s.UserRoutes[domain] = "proxy"
			case "auto", "zapret":
				delete(s.UserRoutes, domain)
			}
		}
	}
	// Reachability: отсутствующий или некорректный объект — прежний режим off.
	if raw, ok := data["reachability"]; ok {
		if rc, err := NormaliseReachability(raw); err == nil {
			s.Reachability = rc
		} else {
			s.Reachability = ReachabilityOff()
		}
	} else {
		s.Reachability = ReachabilityOff()
	}
	if v, ok := data["routing_active"].(string); ok {
		s.RoutingActive = v
	}
	return s
}

// legacyTGWSSelected derives TGWS client activation from the effective rule
// policy. Without an explicit policy the legacy tgws path behavior is kept;
// with a policy only a first/primary tgws strategy enables TGWS.
func legacyTGWSSelected(sel Selection, rule ProfileRule, selectPath bool) bool {
	if rule.Path != "tgws" {
		return false
	}
	if !selectPath {
		return true
	}
	policy, _ := sel.RulePolicy(rule)
	if policy == nil {
		return true
	}
	eff := policy.WithDefaults()
	return len(eff.Strategies) > 0 && eff.Strategies[0] == StrategyTGWS
}

// legacySelectPathEnabled mirrors the daemon effective select_path gate so
// inactive/manual profiles keep explicit legacy TGWS selection unchanged.
func legacySelectPathEnabled(data map[string]any) bool {
	auto := automation.FromLegacy(data)
	state := auto.Effective()[automation.SwitchSelectPath]
	enabled, _ := state.Effective.(bool)
	return enabled
}

// normaliseSubnets — список CIDR/IP из state.Data/IPC в канонический вид
// (голый адрес → /32|/128); невалидный элемент — ошибка.
func normaliseSubnets(list []any) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, raw := range list {
		s, ok := raw.(string)
		if !ok {
			return nil, errors.New("tun_bypass_subnets: требуется список строк")
		}
		prefix, err := normalisePrefix(s)
		if err != nil {
			return nil, err
		}
		out = append(out, prefix)
	}
	return out, nil
}

func normalisePrefix(raw string) (string, error) {
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		if prefix != prefix.Masked() {
			return "", errors.New("tun_bypass_subnets: незамаскированный CIDR")
		}
		return prefix.String(), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", errors.New("tun_bypass_subnets: невалидный адрес")
	}
	bits := 32
	if addr.Is6() {
		bits = 128
	}
	return netip.PrefixFrom(addr, bits).String(), nil
}

func validCaptureMode(s string) bool {
	return s == CaptureExistingProxy || s == CaptureTunSplit || s == CaptureTunFull
}

// TunSplit — захват TUN с единым планировщиком (не полный туннель).
func (s Settings) TunSplit() bool { return s.CaptureMode == CaptureTunSplit }

// TunFull — строгий полный туннель (direct пользователя запрещён).
func (s Settings) TunFull() bool {
	return s.CaptureMode == CaptureTunFull || (s.CaptureMode == "" && s.TunEnabled)
}

// Capture returns the normalised capture mode; explicit capture_mode wins
// over the legacy tun_enabled flag.
func (s Settings) Capture() string {
	if s.TunSplit() {
		return CaptureTunSplit
	}
	if s.TunFull() {
		return CaptureTunFull
	}
	return CaptureExistingProxy
}

// ValidateCapturePatch rejects contradictory explicit capture settings in a
// single patch. A lone legacy tun_enabled keeps its previous full-tunnel
// meaning; conflicting pairs are an explicit error.
func ValidateCapturePatch(patch map[string]any) error {
	cm, hasCM := patch["capture_mode"].(string)
	te, hasTE := patch["tun_enabled"].(bool)
	if hasCM && hasTE {
		want := cm == CaptureTunSplit || cm == CaptureTunFull
		if te != want {
			return errors.New("capture_mode conflicts with tun_enabled: choose one explicit mode")
		}
	}
	return nil
}

// IsSettingsKey — ключ в справочнике маршрутизации (P0; P1.x расширит).
func IsSettingsKey(key string) bool {
	switch key {
	case "routing_profiles", "routing_active", "routing_catalog", "routing_mode", "youtube_via_vpn", "discord_via", "xray_stream_fallback",
		"xray_system_proxy", "zapret_user_off", "xray_port", "xray_stats_port", "xray_routes",
		"health_minutes", "route_audit_minutes", "telegram_mode", "tgws_manual_off",
		"tgws_port", "tun_enabled", "capture_mode", "tun_dns", "tun_bypass_subnets",
		"droute_enabled", "droute_socks_port", "droute_game_enabled",
		"reachability", "service_catalog":
		return true
	}
	return false
}

// ValidateKey — проверка типа и значения одного ключа; чужой ключ —
// ErrUnknownKey. Строки для портов не принимаются (типизированный контракт).
func ValidateKey(key string, value any) error {
	if !IsSettingsKey(key) {
		return fmt.Errorf("%w: %s", ErrUnknownKey, key)
	}
	switch key {
	case "routing_profiles", "routing_catalog":
		if _, ok := value.(map[string]any); !ok {
			return errors.New("требуется объект")
		}
	case "routing_active":
		if id, ok := value.(string); !ok || id != "" && !validID(id) {
			return errors.New("invalid routing profile ID")
		}
	case "routing_mode":
		s, ok := value.(string)
		if !ok || (s != "blocked" && s != "all") {
			return errors.New("routing_mode: требуется blocked или all")
		}
	case "youtube_via_vpn", "xray_stream_fallback", "xray_system_proxy", "zapret_user_off", "tgws_manual_off", "tun_enabled", "droute_enabled", "droute_game_enabled":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: требуется bool", key)
		}
	case "capture_mode":
		s, ok := value.(string)
		if !ok || !validCaptureMode(s) {
			return errors.New("capture_mode: требуется existing_proxy, tun_split или tun_full")
		}
	case "tun_dns":
		s, ok := value.(string)
		if !ok || s == "" {
			return errors.New("tun_dns: требуется непустая строка")
		}
	case "tun_bypass_subnets":
		list, ok := value.([]any)
		if !ok {
			return errors.New("tun_bypass_subnets: требуется список")
		}
		_, err := normaliseSubnets(list)
		return err
	case "health_minutes", "route_audit_minutes":
		n, ok := toInt(value)
		if !ok || n < 1 || n > 1440 {
			return fmt.Errorf("%s: требуется целое 1..1440", key)
		}
	case "discord_via":
		s, ok := value.(string)
		if !ok || (s != "zapret" && s != "vpn") {
			return errors.New("discord_via: требуется zapret или vpn")
		}
	case "telegram_mode":
		s, ok := value.(string)
		if !ok || (s != "xray" && s != "tgws") {
			return errors.New("telegram_mode: требуется xray или tgws")
		}
	case "xray_port", "xray_stats_port", "tgws_port", "droute_socks_port":
		n, ok := toInt(value)
		if !ok || n < 1 || n > 65535 {
			return fmt.Errorf("%s: требуется целое 1..65535", key)
		}
	case "xray_routes":
		_, err := NormaliseUserRoutes(value)
		return err
	case "reachability":
		_, err := NormaliseReachability(value)
		return err
	case "service_catalog":
		if _, ok := value.(map[string]any); !ok {
			return errors.New("service_catalog: требуется объект")
		}
		return servicecatalog.ValidateUser(value)
	}
	return nil
}

// NormaliseUserRoutes — «xray_routes» в канонический вид domain→direct|proxy.
// Строгая проверка: невалидный домен (не-ASCII, пустой), маршрут вне
// direct|proxy (включая block) и неверный тип значения — ошибка. Объектная
// форма читается как направление для аудита. Для Xray используется UserRoutePayload.
func NormaliseUserRoutes(v any) (map[string]string, error) {
	out := map[string]string{}
	if v == nil {
		return out, nil
	}
	mapping, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("xray_routes: требуется объект")
	}
	for raw, value := range mapping {
		name := routes.NormalizeUserDomain(raw)
		if name == "" || !asciiName(name) {
			return nil, fmt.Errorf("xray_routes: некорректный домен %q", raw)
		}
		var route string
		switch t := value.(type) {
		case string:
			route = strings.ToLower(strings.TrimSpace(t))
		case map[string]any:
			if s, ok := t["route"].(string); ok {
				route = strings.ToLower(strings.TrimSpace(s))
			}
		}
		if route != "direct" && route != "proxy" {
			return nil, fmt.Errorf("xray_routes: %q: требуется direct или proxy", raw)
		}
		if prev, exists := out[name]; exists && prev == string(PathDirect) {
			continue // конфликт после нормализации: direct сильнее
		}
		out[name] = route
	}
	return out, nil
}

// UserRoutePayload сохраняет привязку к узлу при импорте и сборке Xray.
func UserRoutePayload(v any) (map[string]any, error) {
	directions, err := NormaliseUserRoutes(v)
	if err != nil {
		return nil, err
	}
	raw, _ := v.(map[string]any)
	servers := map[string]string{}
	for _, e := range routes.NormaliseRoutes(raw) {
		if e.Server != "" {
			servers[e.Domain] = e.Server
		}
	}
	return routes.RoutesPayload(directions, servers), nil
}

// toInt — целое из форм state.Data/IPC (int, int64, float64-целое, json.Number).
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == float64(int64(n)) {
			return int(n), true
		}
		return 0, false
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	}
	return 0, false
}

// asciiName — домен только из строчных ASCII-символов имени хоста.
func asciiName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}
