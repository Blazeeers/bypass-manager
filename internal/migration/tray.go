package migration

import (
	"fmt"
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// TrayConfig — маппинг config.json bypass-tray в patch настроек ядра
// (P1.6.1, чистая функция). Известные ключам ядра (routing.IsSettingsKey)
// значения валидируются routing.ValidateKey и попадают в patch;
// xray_routes/xray_extra_domains/xray_direct_domains сливаются в
// xray_routes (proxy/direct) и нормализуются; устаревшие ключи
// (discord_switch_on_zapret, blocked_list_enabled) отбрасываются с заметкой;
// неизвестные ключи и ключи без аналога в ядре (zapret_dir, youtube_ws_mode,
// game_filter_mode, guard_minutes, zapret_bat) — в notes, не в patch.
// Заметки сортируются (идемпотентность/golden).
func TrayConfig(raw map[string]any) (map[string]any, []string, error) {
	patch := map[string]any{}
	var notes []string
	routes := map[string]any{} // домен -> "direct"|"proxy" (до нормализации)
	hasRoutes := false

	for key, value := range raw {
		switch key {
		case "xray_routes":
			// Сырой конфиг Tray — map[string]any; повторный прогон по patch —
			// map[string]string (результат NormaliseUserRoutes).
			switch m := value.(type) {
			case map[string]any:
				for domain, path := range m {
					name := NormDomain(domain)
					if name == "" {
						continue
					}
					routes[name] = path
				}
				hasRoutes = true
			case map[string]string:
				for domain, path := range m {
					name := NormDomain(domain)
					if name == "" {
						continue
					}
					routes[name] = path
				}
				hasRoutes = true
			default:
				notes = append(notes, "xray_routes: требуется объект — пропущен")
			}
		case "xray_extra_domains", "xray_direct_domains":
			path := "proxy"
			if key == "xray_direct_domains" {
				path = "direct"
			}
			list, ok := value.([]any)
			if !ok {
				notes = append(notes, key+": требуется список доменов — пропущен")
				continue
			}
			for _, item := range list {
				name := NormDomain(item)
				if name == "" {
					continue
				}
				routes[name] = path
			}
			hasRoutes = true
		case "discord_switch_on_zapret", "blocked_list_enabled":
			notes = append(notes, key+": устаревший ключ — отброшен")
		default:
			if !routing.IsSettingsKey(key) {
				notes = append(notes, "неизвестный ключ: "+key)
				continue
			}
			if err := routing.ValidateKey(key, value); err != nil {
				notes = append(notes, err.Error())
				continue
			}
			patch[key] = value
		}
	}

	if hasRoutes {
		normalised, err := routing.NormaliseUserRoutes(routes)
		if err != nil {
			return nil, nil, fmt.Errorf("xray_routes: %w", err)
		}
		// Канонический вид для settings.patch/состояния — map[string]any
		// (NormaliseUserRoutes возвращает map[string]string).
		asAny := make(map[string]any, len(normalised))
		for domain, path := range normalised {
			asAny[domain] = path
		}
		patch["xray_routes"] = asAny
	}

	sort.Strings(notes)
	return patch, notes, nil
}