package daemon

import (
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// EffectiveRouting — эффективные (применённые) флаги маршрутизации
// потоковых сервисов. P0: прямо из настроек (P1.1 добавит слои решений).
type EffectiveRouting struct {
	YouTubeViaVPN bool
	DiscordViaVPN bool
}

// defaultEffective — P0-отображение настроек в эффективные флаги.
func defaultEffective(st *storage.State) EffectiveRouting {
	settings := routing.SettingsFrom(st.Data)
	return EffectiveRouting{
		YouTubeViaVPN: settings.YouTubeViaVPN,
		DiscordViaVPN: settings.DiscordVia == "vpn",
	}
}

// effectiveRouting — эффективные флаги кандидата исполнителя (P0.3.2):
// последнее решение планировщика (P0.6); до первого такта — прямое
// отображение настроек (defaultEffective).
func (s *Server) effectiveRouting(st *storage.State) EffectiveRouting {
	if d, ok := s.routingAdvisorLast(); ok {
		return EffectiveRouting{YouTubeViaVPN: d.YouTubeViaVPN, DiscordViaVPN: d.DiscordViaVPN}
	}
	return defaultEffective(st)
}

// buildRoutingInput — чистое отображение «состояние → config.Input» (P0.3.1).
// Port/Server/Servers/CurrentServer заполняет cmd (внешний исполнитель);
// TunEnabled=false до P1.4; списки аудита/приоритета пустые до P1.1.
func (s *Server) buildRoutingInput(st *storage.State, eff EffectiveRouting) (*config.Input, error) {
	settings := routing.SettingsFrom(st.Data)
	layers := s.loadLayers()
	// Пользовательские маршруты: xray_routes ∪ user-слой решений.
	userRoutes := map[string]any{}
	for domain, route := range settings.UserRoutes {
		userRoutes[domain] = route
	}
	for domain, path := range layers.User {
		if path == routing.PathDirect || path == routing.PathProxy {
			userRoutes[domain] = string(path)
		}
	}
	// Слои решений (P1.1.2): effective-записи вне user-правил —
	// direct → DirectDomains, proxy → PriorityProxyDomains (порядок
	// правил в BuildConfig: user → audit direct → priority proxy → …).
	var direct, priority []string
	for domain, path := range layers.Effective() {
		if _, isUser := userRoutes[domain]; isUser {
			continue
		}
		switch path {
		case routing.PathDirect:
			direct = append(direct, domain)
		case routing.PathProxy:
			priority = append(priority, domain)
		}
	}
	sort.Strings(direct)
	sort.Strings(priority)
	return &config.Input{
		RoutingMode:          settings.Mode,
		StreamViaProxy:       eff.YouTubeViaVPN || eff.DiscordViaVPN,
		DiscordViaProxy:      eff.DiscordViaVPN,
		DiscordVia:           settings.DiscordVia,
		StreamFallback:       settings.StreamFallback,
		UserRoutes:           userRoutes,
		DirectDomains:        direct,
		PriorityProxyDomains: priority,
		XrayStatsPort:        settings.XrayStatsPort,
		DroutePort:           settings.DRouteSocksPort,
		GameViaProxy:         settings.DRouteGameEnabled,
		TunEnabled:           settings.TunEnabled,
	}, nil
}
