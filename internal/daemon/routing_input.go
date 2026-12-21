package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// EffectiveRouting — эффективные (применённые) флаги маршрутизации
// потоковых сервисов.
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

// Системный прокси и диагностика используют подтверждённый маршрут.
func (s *Server) effectiveRouting(st *storage.State) EffectiveRouting {
	if eff, _, ok := s.confirmedRouting(); ok {
		return eff
	}
	b := s.loadPlanBudget()
	if b.AppliedSettings != "" || b.LastChangeMS != 0 {
		return EffectiveRouting{YouTubeViaVPN: b.LastYouTubeVPN, DiscordViaVPN: b.LastDiscordVPN}
	}
	return initialRouting(st)
}

func initialRouting(st *storage.State) EffectiveRouting {
	settings := routing.SettingsFrom(st.Data)
	if settings.Mode == "all" || settings.TunEnabled {
		return EffectiveRouting{true, true}
	}
	return defaultEffective(st)
}

// Called under operationMu. Only the current routing restart owns candidate.
func (s *Server) executorRouting(st *storage.State) EffectiveRouting {
	if candidate := s.routingAdv.candidate; candidate != nil {
		return *candidate
	}
	eff := initialRouting(st)
	if routing.SettingsFrom(st.Data).StreamFallback {
		b := s.loadPlanBudget()
		eff.YouTubeViaVPN = eff.YouTubeViaVPN || (b.LastYouTubeVPN && !b.LastUserYouTube)
		eff.DiscordViaVPN = eff.DiscordViaVPN || (b.LastDiscordVPN && !b.LastUserDiscord)
	}
	return eff
}

func (s *Server) buildRoutingInput(st *storage.State, eff EffectiveRouting) (*config.Input, error) {
	settings := routing.SettingsFrom(st.Data)
	layers := s.loadLayers()
	// Пользовательские маршруты: xray_routes ∪ user-слой решений.
	userRoutes, err := routing.UserRoutePayload(st.Data["xray_routes"])
	if err != nil {
		return nil, err
	}
	for domain, path := range layers.User {
		if _, exists := userRoutes[domain]; !exists && (path == routing.PathDirect || path == routing.PathProxy) {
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
	selection, err := routing.ResolveProfiles(st.Data)
	if err != nil {
		return nil, err
	}
	var zapret bool
	if len(selection.Rules) > 0 {
		zapret = s.servicesForPlan().Zapret && !settings.ZapretUserOff
	}
	profile := selection.Compile(layers, zapret, settings.Mode == "all" || settings.TunEnabled, settings.Reachability.Mode != "off")
	if settings.Reachability.Mode != "off" && !settings.TunEnabled && settings.Mode != "all" {
		for _, r := range routes.NormaliseRoutes(userRoutes) {
			profile = append(profile, config.ProfileRoute{Target: r.Domain, Path: r.Route, Server: r.Server})
		}
		config.OrderProfile(profile)
	}
	return &config.Input{
		ProfileRoutes: profile, AdaptiveAll: settings.Reachability.Mode == "all_captured" && settings.Mode != "all" && !settings.TunEnabled,
		RoutingMode:          settings.Mode,
		StreamViaProxy:       eff.YouTubeViaVPN,
		DiscordViaProxy:      eff.DiscordViaVPN,
		DiscordVia:           settings.DiscordVia,
		UserRoutes:           userRoutes,
		DirectDomains:        direct,
		PriorityProxyDomains: priority,
		XrayStatsPort:        settings.XrayStatsPort,
		DroutePort:           settings.DRouteSocksPort,
		GameViaProxy:         settings.DRouteGameEnabled,
		TunEnabled:           settings.TunEnabled,
	}, nil
}
