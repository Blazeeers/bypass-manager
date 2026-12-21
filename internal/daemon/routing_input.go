package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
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
		ServiceRoutes:        s.serviceRoutes(settings),
		UserRoutes:           userRoutes,
		DirectDomains:        direct,
		PriorityProxyDomains: priority,
		XrayStatsPort:        settings.XrayStatsPort,
		DroutePort:           settings.DRouteSocksPort,
		GameViaProxy:         settings.DRouteGameEnabled,
		TunEnabled:           settings.TunEnabled,
	}, nil
}

// serviceRoutes — доменные группы эффективного каталога и их выбранный
// путь. Устаревшие потоковые группы компилируются старыми флагами и
// списками (совместимость); остальные (demo_media и пользовательские) —
// по последнему решению планировщика, а до первого такта — по первому
// пути ordered_paths из настроек.
func (s *Server) serviceRoutes(settings routing.Settings) []config.ServiceRoute {
	if settings.TunEnabled {
		return nil // полный туннель: всё по умолчанию через proxy
	}
	cat := settings.ServiceCatalog
	decision, hasDecision := s.routingAdvisorLast()
	routesOut := make([]config.ServiceRoute, 0, len(cat.PlannedGroups()))
	for _, g := range cat.PlannedGroups() {
		if g.Class != "stream" || g.Legacy != servicecatalog.LegacyNone {
			continue
		}
		path := ""
		if hasDecision {
			path = decision.Groups[g.ID]
		}
		if path == "" || path == "pending" {
			if len(g.OrderedPaths) > 0 {
				path = g.OrderedPaths[0]
			}
		}
		viaProxy := path == "vpn" || path == "proxy" || path == "xray"
		if settings.Mode == "all" || settings.TunEnabled {
			viaProxy = true
		}
		route := "direct"
		if viaProxy {
			route = "proxy"
		}
		routesOut = append(routesOut, serviceRouteFor(cat, g, route))
	}
	return routesOut
}

// serviceRouteFor переносит matchers группы в config.ServiceRoute. Для
// встроенной demo_media с чисто доменным описанием сохраняется legacy-вид
// (Domains), чтобы golden-конфиги не менялись; пользовательские/новые
// группы и переопределённые matchers идут полным набором.
func serviceRouteFor(cat servicecatalog.Catalog, g servicecatalog.Group, route string) config.ServiceRoute {
	sr := config.ServiceRoute{ID: g.ID, Path: route, Domains: cat.Domains(g.ID)}
	m := g.Matchers
	if g.ID == "demo_media" && len(m.Suffixes) == 0 && len(m.IPs) == 0 && len(m.CIDRs) == 0 &&
		len(m.Protocols) == 0 && len(m.Ports) == 0 && len(m.PortRanges) == 0 &&
		len(m.Processes) == 0 && len(m.GamePorts) == 0 {
		return sr
	}
	sr.ExactDomains = append([]string(nil), m.Domains...)
	sr.Suffixes = append([]string(nil), m.Suffixes...)
	sr.IPs = append([]string(nil), m.IPs...)
	sr.CIDRs = append([]string(nil), m.CIDRs...)
	sr.Protocols = append([]string(nil), m.Protocols...)
	sr.Ports = append([]int(nil), m.Ports...)
	sr.PortRanges = append([]string(nil), m.PortRanges...)
	sr.Processes = append([]string(nil), m.Processes...)
	sr.GamePorts = append([]int(nil), m.GamePorts...)
	return sr
}
