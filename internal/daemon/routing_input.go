package daemon

import (
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// EffectiveRouting — эффективные (применённые) флаги маршрутизации
// потоковых сервисов и пути всех групп каталога (ID → путь).
type EffectiveRouting struct {
	YouTubeViaVPN bool
	DiscordViaVPN bool
	Groups        map[string]string
}

// defaultEffective — P0-отображение настроек в эффективные флаги.
func defaultEffective(st *storage.State) EffectiveRouting {
	return effectiveFromSettings(routing.SettingsFrom(st.Data), false)
}

// Системный прокси и диагностика используют подтверждённый маршрут.
func (s *Server) effectiveRouting(st *storage.State) EffectiveRouting {
	if eff, _, ok := s.confirmedRouting(); ok {
		return s.normalizeEffective(st, eff)
	}
	b := s.loadPlanBudget()
	if b.AppliedSettings != "" || b.LastChangeMS != 0 || len(b.Groups) > 0 {
		eff := EffectiveRouting{YouTubeViaVPN: b.LastYouTubeVPN, DiscordViaVPN: b.LastDiscordVPN}
		if len(b.Groups) > 0 {
			eff.Groups = make(map[string]string, len(b.Groups))
			for id, gs := range b.Groups {
				if gs.Applied != "" {
					eff.Groups[id] = gs.Applied
				}
			}
		}
		return s.normalizeEffective(st, eff)
	}
	return initialRouting(st)
}

func initialRouting(st *storage.State) EffectiveRouting {
	settings := routing.SettingsFrom(st.Data)
	return effectiveFromSettings(settings, settings.Mode == "all" || settings.TunFull())
}

// Called under operationMu. Only the current routing restart owns candidate.
func (s *Server) executorRouting(st *storage.State) EffectiveRouting {
	if candidate := s.routingAdv.candidate; candidate != nil {
		return s.normalizeEffective(st, *candidate)
	}
	eff := initialRouting(st)
	settings := routing.SettingsFrom(st.Data)
	if settings.StreamFallback {
		b := s.loadPlanBudget()
		if len(b.Groups) > 0 {
			for id, gs := range b.Groups {
				if _, ok := eff.Groups[id]; !ok {
					continue
				}
				// Автоматический резервный путь (намерение не пользователя)
				// переживает ручной перезапуск исполнителя.
				if gs.Applied != "" && gs.User != string(krouting.PathVPN) {
					eff.Groups[id] = gs.Applied
				}
			}
		} else {
			a, bID := streamLegacyIDs(settings.ServiceCatalog)
			if a != "" && b.LastYouTubeVPN && !b.LastUserYouTube {
				eff.Groups[a] = string(krouting.PathVPN)
			}
			if bID != "" && b.LastDiscordVPN && !b.LastUserDiscord {
				eff.Groups[bID] = string(krouting.PathVPN)
			}
		}
		eff.YouTubeViaVPN, eff.DiscordViaVPN = legacyStreamFlags(settings.ServiceCatalog, eff.Groups)
	}
	return s.normalizeEffective(st, eff)
}

func (s *Server) buildRoutingInput(st *storage.State, eff EffectiveRouting) (*config.Input, error) {
	settings := routing.SettingsFrom(st.Data)
	eff = s.normalizeEffective(st, eff)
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
	profile := selection.Compile(layers, zapret, settings.Mode == "all" || settings.TunFull(), settings.Reachability.Mode != "off")
	if settings.Reachability.Mode != "off" && !settings.TunFull() && settings.Mode != "all" {
		for _, r := range routes.NormaliseRoutes(userRoutes) {
			profile = append(profile, config.ProfileRoute{Target: r.Domain, Path: r.Route, Server: r.Server})
		}
		config.OrderProfile(profile)
	}
	// Старые флаги config.Input — адаптер legacy-групп из путей групп.
	ytVia, dcVia := legacyStreamFlags(settings.ServiceCatalog, s.groupPaths(settings, eff))
	return &config.Input{
		ProfileRoutes: profile, AdaptiveAll: settings.Reachability.Mode == "all_captured" && settings.Mode != "all" && !settings.TunFull(),
		RoutingMode:     settings.Mode,
		StreamViaProxy:  ytVia,
		DiscordViaProxy: dcVia,
		DiscordVia:      settings.DiscordVia,
		// Каталог авторитетен: потоковые домены задаёт только ServiceRoutes,
		// резервные legacy-списки движков не подмешиваются.
		CatalogStreams:       !settings.TunFull(),
		CatalogAuthoritative: true,
		ServiceRoutes:        s.serviceRoutes(settings, eff),
		UserRoutes:           userRoutes,
		DirectDomains:        direct,
		PriorityProxyDomains: priority,
		XrayStatsPort:        settings.XrayStatsPort,
		DroutePort:           settings.DRouteSocksPort,
		GameViaProxy:         settings.DRouteGameEnabled,
		TunEnabled:           settings.TunFull(),
		TunSplit:             settings.TunSplit(),
	}, nil
}

func isVPNPath(path string) bool {
	return krouting.GroupPathVPN(path) || path == "proxy" || path == "xray"
}

// groupPaths — действующие пути всех PlannedGroups (применённый eff,
// иначе решение планировщика, иначе первичный путь цепочки).
func (s *Server) groupPaths(settings routing.Settings, eff EffectiveRouting) map[string]string {
	cat := settings.ServiceCatalog
	in := adaptInput(settings)
	decision, hasDecision := s.routingAdvisorLast()
	out := make(map[string]string, len(cat.PlannedGroups()))
	for _, g := range cat.PlannedGroups() {
		path := groupPathFor(decision, hasDecision, eff, g.ID)
		if path == "" || path == "pending" {
			path = groupPrimaryPath(in, g)
		}
		out[g.ID] = path
	}
	return out
}

// serviceRoutes supplies both engines with the same effective stream groups.
// Matchers always come from the catalog; the ID→path comes from the applied
// path (eff) first, the group decision only as fallback.
func (s *Server) serviceRoutes(settings routing.Settings, eff EffectiveRouting) []config.ServiceRoute {
	if settings.TunFull() {
		return nil // полный туннель: всё по умолчанию через proxy
	}
	cat := settings.ServiceCatalog
	in := adaptInput(settings)
	decision, hasDecision := s.routingAdvisorLast()
	routesOut := make([]config.ServiceRoute, 0, len(cat.PlannedGroups()))
	for _, g := range cat.PlannedGroups() {
		if g.Class != "stream" {
			continue
		}
		path := groupPathFor(decision, hasDecision, eff, g.ID)
		if path == "" || path == "pending" {
			path = groupPrimaryPath(in, g)
		}
		viaProxy := isVPNPath(path)
		if settings.Mode == "all" || settings.TunFull() {
			// An all-mode engine already defaults to proxy. Do not add a direct exception.
			if g.Legacy != servicecatalog.LegacyNone && !viaProxy {
				continue
			}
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

// User-defined matchers keep exact domains separate from suffixes.
func serviceRouteFor(cat servicecatalog.Catalog, g servicecatalog.Group, route string) config.ServiceRoute {
	sr := config.ServiceRoute{ID: g.ID, DomainSource: g.DomainSource, Path: route, Domains: cat.Domains(g.ID)}
	m := g.Matchers
	if g.DomainTree && len(m.Suffixes) == 0 && len(m.IPs) == 0 && len(m.CIDRs) == 0 &&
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
