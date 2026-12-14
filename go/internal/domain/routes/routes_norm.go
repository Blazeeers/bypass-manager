package routes

import (
	"fmt"
	"sort"
	"strings"
)

// RouteEntry — правило ``xray_routes`` в едином виде.
type RouteEntry struct {
	Domain string
	Route  string // "direct" | "proxy"
	Server string // пусто — сервер не указан
}

// RoutesPayload — ``xray_routes`` из формы настроек: строка без сервера,
// объект с ним. Обратная сторона NormaliseRoutes. Без сервера правило
// пишется строкой — файл остаётся понятным прежним версиям; правило proxy
// со своим сервером становится объектом {"route", "server"}.
func RoutesPayload(routesMap map[string]string, servers map[string]string) map[string]any {
	payload := map[string]any{}
	for raw, route := range routesMap {
		name := NormalizeUserDomain(raw)
		route = strings.TrimSpace(route)
		if name == "" || (route != "direct" && route != "proxy") {
			continue
		}
		server := ""
		if route == "proxy" && servers != nil {
			if value, ok := servers[name]; ok && strings.TrimSpace(value) != "" {
				server = strings.TrimSpace(value)
			} else if value, ok := servers[raw]; ok && strings.TrimSpace(value) != "" {
				server = strings.TrimSpace(value)
			}
		}
		if server != "" {
			payload[name] = map[string]any{"route": "proxy", "server": server}
		} else {
			payload[name] = route
		}
	}
	return payload
}

func strAny(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", t)
	}
}

// NormaliseRoutes — правила ``xray_routes`` в едином виде. Читаются обе
// схемы: строка ``"direct"|"proxy"`` (старый файл) и объект
// ``{"route": ..., "server": ...}``. Принимает и сам словарь правил, и
// конфиг целиком (``{"xray_routes": ...}``).
//
// Домены нормализованы и не повторяются; при конфликте побеждает direct.
// У direct сервер отбрасывается. Пустая строка и не-строка в ``server`` —
// это отсутствие сервера. Запись с неизвестным ``route`` пропускается.
//
// Расхождение с Python (зафиксировано для E08): Python-словарь сохраняет
// порядок вставки, Go-карта — нет; ключи сортируются. Влияет только на
// порядок разрешения конфликта одинаковых доменов после нормализации.
func NormaliseRoutes(source map[string]any) []RouteEntry {
	if source == nil {
		return nil
	}
	mapping := source
	if inner, ok := source["xray_routes"].(map[string]any); ok {
		mapping = inner
	}
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var entries []RouteEntry
	index := map[string]int{}
	for _, raw := range keys {
		name := NormalizeUserDomain(raw)
		if name == "" {
			continue
		}
		value := mapping[raw]
		var route string
		var server any
		if obj, ok := value.(map[string]any); ok {
			route = strings.ToLower(strings.TrimSpace(strAny(obj["route"])))
			server = obj["server"]
		} else {
			route = strings.ToLower(strings.TrimSpace(strAny(value)))
		}
		if route != "direct" && route != "proxy" {
			// Мусор в значении не становится правилом.
			continue
		}
		serverName := ""
		if route == "proxy" {
			if s, ok := server.(string); ok {
				serverName = strings.TrimSpace(s)
			}
		}
		previous, exists := index[name]
		if exists {
			// Тот же домен после нормализации: direct сильнее, иначе первое
			// правило остаётся.
			if entries[previous].Route == "direct" || route != "direct" {
				continue
			}
		} else {
			index[name] = len(entries)
			entries = append(entries, RouteEntry{})
		}
		entries[index[name]] = RouteEntry{Domain: name, Route: route, Server: serverName}
	}
	return entries
}