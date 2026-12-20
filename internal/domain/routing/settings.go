// Package routing — декларативные настройки маршрутизации и слои решений
// (QWEN-BYPASS-PLAN P0). Чистая доменная логика: без ОС, сети и диска.
package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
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
)

// Settings — валидированные настройки маршрутизации из state.Data.
type Settings struct {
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
	}
	if data == nil {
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
	return s
}

// IsSettingsKey — ключ в справочнике маршрутизации (P0; P1.x расширит).
func IsSettingsKey(key string) bool {
	switch key {
	case "routing_mode", "youtube_via_vpn", "discord_via", "xray_stream_fallback",
		"xray_system_proxy", "zapret_user_off", "xray_port", "xray_stats_port", "xray_routes",
		"health_minutes", "route_audit_minutes", "telegram_mode", "tgws_manual_off":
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
	case "routing_mode":
		s, ok := value.(string)
		if !ok || (s != "blocked" && s != "all") {
			return errors.New("routing_mode: требуется blocked или all")
		}
	case "youtube_via_vpn", "xray_stream_fallback", "xray_system_proxy", "zapret_user_off", "tgws_manual_off":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: требуется bool", key)
		}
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
	case "xray_port", "xray_stats_port":
		n, ok := toInt(value)
		if !ok || n < 1 || n > 65535 {
			return fmt.Errorf("%s: требуется целое 1..65535", key)
		}
	case "xray_routes":
		_, err := NormaliseUserRoutes(value)
		return err
	}
	return nil
}

// NormaliseUserRoutes — «xray_routes» в канонический вид domain→direct|proxy.
// Строгая проверка: невалидный домен (не-ASCII, пустой), маршрут вне
// direct|proxy (включая block) и неверный тип значения — ошибка. Объектная
// форма {"route","server"} принимается; сервер отбрасывается (P0:
// map[string]string; серверная форма — отклонение зафиксировано в PROGRESS).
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
