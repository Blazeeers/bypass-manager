package daemon

import (
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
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

func (s *Server) routingUserRoutes(st *storage.State, layers routing.Layers) (map[string]any, error) {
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
	return userRoutes, nil
}

func forcedDomainCovers(forced []string, target string) bool {
	for _, domain := range forced {
		if matched, _ := routing.MatchRuleDomain(domain, target); matched {
			return true
		}
	}
	return false
}

func routeTargetsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	if matched, _ := routing.MatchRuleDomain(a, b); matched {
		return true
	}
	matched, _ := routing.MatchRuleDomain(b, a)
	return matched
}

func rawOverlapsAutoRoute(profile []config.ProfileRoute, rawTarget string) bool {
	for _, p := range profile {
		if rawTarget == "" {
			continue
		}
		if p.Process != "" || p.GamePort != 0 {
			if p.Auto {
				return true
			}
			continue
		}
		if p.Target == "" {
			continue
		}
		if !p.Auto && p.Path != "adaptive" {
			continue
		}
		if routeTargetsOverlap(p.Target, rawTarget) {
			return true
		}
	}
	return false
}

// unknownPolicyManaged reports whether unmatched captured destinations are
// governed by the profile policy evaluator: all_captured capture, automatic
// unknown selection, effective select_path and an active profile policy.
func unknownPolicyManaged(st *storage.State, settings routing.Settings, selection routing.Selection) bool {
	if settings.Reachability.Mode != "all_captured" || selection.Policy == nil {
		return false
	}
	if !selectPathEnabled(st.Data, settings) {
		return false
	}
	_, eff := adaptiveAutomation(st.Data, settings)
	return effectiveString(eff, automation.SwitchUnknownDestinations) == automation.UnknownAuto
}

// effectiveRoutingLayers drops automatic observation layers from effective
// routing when unmatched captured destinations are governed by the profile
// policy evaluator. Explicit user layers and static/manual/off/no-policy
// configurations remain unchanged.
func effectiveRoutingLayers(st *storage.State, settings routing.Settings, selection routing.Selection, layers routing.Layers) routing.Layers {
	if !unknownPolicyManaged(st, settings, selection) {
		return layers
	}
	effective := layers
	effective.Audit = nil
	effective.Escalation = nil
	effective.ZapretOff = nil
	return effective
}

// unknownFullTunnelPolicyEligible reports whether unmatched captured traffic
// inherits the profile policy in static full-tunnel compilation. Manual/off/
// no-policy configurations keep their existing default route.
func unknownFullTunnelPolicyEligible(st *storage.State, settings routing.Settings, selection routing.Selection) bool {
	if !unknownPolicyManaged(st, settings, selection) {
		return false
	}
	return settings.Mode == "all" || settings.TunFull()
}

// unknownFullTunnelPolicyBlocked reports whether eligible unmatched traffic is
// exhausted by the profile policy under full tunnel (e.g. direct-only policy,
// or fallback disabled before an available VPN step) and must end in block.
func unknownFullTunnelPolicyBlocked(st *storage.State, settings routing.Settings, selection routing.Selection) bool {
	if !unknownFullTunnelPolicyEligible(st, settings, selection) {
		return false
	}
	full := settings.Mode == "all" || settings.TunFull()
	return routing.StaticPolicyPathWithFallback(*selection.Policy, false, full, fallbackEnabled(st.Data, settings)) == "block"
}

// profileCanonicalOrdering is the shared ordering decision used by route
// resolution and probe authorization.
func profileCanonicalOrdering(st *storage.State, settings routing.Settings, selection routing.Selection, forcedDomains []string) bool {
	if settings.Reachability.Mode != "off" {
		return true
	}
	if selectPathEnabled(st.Data, settings) && selection.PolicyApplies() {
		return true
	}
	if len(forcedDomains) == 0 {
		return false
	}
	for _, rule := range selection.Rules {
		if rule.Path != "auto" {
			continue
		}
		if rule.Process != "" || rule.GamePort != 0 {
			return true
		}
		for _, target := range rule.Domains {
			for _, forced := range forcedDomains {
				if forced == "" {
					continue
				}
				if matched, _ := routing.MatchRuleDomain(forced, target); matched {
					return true
				}
				if matched, _ := routing.MatchRuleDomain(target, forced); matched {
					return true
				}
			}
		}
	}
	return false
}

func rawRuleCovers(rule routing.ProfileRule, rawTarget string) bool {
	if rule.Process != "" || rule.GamePort != 0 {
		// Process/game selectors are broad automatic rules that already
		// overlap every promoted raw target; never infer a narrower identity.
		return true
	}
	for _, pattern := range rule.Domains {
		if matched, _ := routing.MatchRuleDomain(pattern, rawTarget); matched {
			return true
		}
	}
	return false
}

func normalizedRouteTarget(target string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "."))
}

// protectOverlappingPolicyAutoRoutes keeps narrower policy-bearing automatic
// routes ahead of a broader promoted raw route. The raw route may still handle
// its non-overlapping siblings, while the auto route's intersection retains its
// own policy/fallback semantics.
func protectOverlappingPolicyAutoRoutes(profile []config.ProfileRoute, rule routing.ProfileRule, rawDomain string) {
	if rule.Process != "" || rule.GamePort != 0 {
		for i := range profile {
			pr := &profile[i]
			if pr.Raw || pr.Forced || (!pr.Auto && pr.Path != "adaptive") {
				continue
			}
			if rule.Process != "" && strings.EqualFold(pr.Process, rule.Process) {
				pr.Policy = true
			}
			if rule.GamePort != 0 && pr.GamePort == rule.GamePort {
				pr.Policy = true
			}
		}
	}
	raw := normalizedRouteTarget(rawDomain)
	for _, pattern := range rule.Domains {
		target := normalizedRouteTarget(pattern)
		if target == "" || target == raw {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(rawDomain, pattern); !matched {
			continue
		}
		for i := range profile {
			pr := &profile[i]
			if pr.Raw || pr.Forced || pr.Target == "" {
				continue
			}
			if !pr.Auto && pr.Path != "adaptive" {
				continue
			}
			if normalizedRouteTarget(pr.Target) != target {
				continue
			}
			pr.Policy = true
		}
	}
}

// mergePromotedRawLegacy inserts promoted raw overrides immediately before the
// first automatic selector they overlap without reordering unrelated legacy
// selectors. Fixed profile entries that overlap a promoted raw target are
// emitted before that raw override so legacy raw promotion cannot shadow a
// fixed sibling restriction (vpn/block/direct).
func mergePromotedRawLegacy(profile, promoted []config.ProfileRoute) []config.ProfileRoute {
	if len(promoted) == 0 {
		return profile
	}
	emitted := make([]bool, len(profile))
	inserted := make([]bool, len(promoted))
	out := make([]config.ProfileRoute, 0, len(profile)+len(promoted))
	fixedOverlapsRaw := func(entry, raw config.ProfileRoute) bool {
		if entry.Auto || entry.Path == "adaptive" {
			return false
		}
		if entry.Process != "" || entry.GamePort != 0 {
			return true
		}
		if entry.Target == "" || raw.Target == "" {
			return false
		}
		return routeTargetsOverlap(entry.Target, raw.Target)
	}
	pullFixed := func(raw config.ProfileRoute) {
		for i, entry := range profile {
			if emitted[i] || !fixedOverlapsRaw(entry, raw) {
				continue
			}
			out = append(out, entry)
			emitted[i] = true
		}
	}
	for i, entry := range profile {
		if emitted[i] {
			continue
		}
		insertAll := entry.Auto && (entry.Process != "" || entry.GamePort != 0)
		if insertAll || entry.Target != "" && (entry.Auto || entry.Path == "adaptive") {
			for j, raw := range promoted {
				if inserted[j] {
					continue
				}
				if insertAll || routeTargetsOverlap(entry.Target, raw.Target) {
					pullFixed(raw)
					out = append(out, raw)
					inserted[j] = true
				}
			}
		}
		if emitted[i] {
			continue
		}
		out = append(out, entry)
		emitted[i] = true
	}
	for j, raw := range promoted {
		if !inserted[j] {
			pullFixed(raw)
			out = append(out, raw)
			inserted[j] = true
		}
	}
	return out
}

// resolveProfileRoutes is the single read-only route resolution shared by
// engine construction and routing.state diagnostics.
func (s *Server) resolveProfileRoutes(st *storage.State, settings routing.Settings, selection routing.Selection, layers routing.Layers, userRoutes map[string]any) ([]config.ProfileRoute, bool, bool) {
	rawRoutes, _ := routing.NormaliseUserRoutes(st.Data["xray_routes"])
	// Raw user routes are the explicit user layer during static compilation
	// as well, not just when reachability is enabled.
	compileLayers := layers
	compileLayers.User = make(map[string]routing.Path, len(layers.User)+len(rawRoutes))
	for domain, path := range layers.User {
		compileLayers.User[domain] = path
	}
	rawServers := map[string]string{}
	for domain, route := range rawRoutes {
		compileLayers.User[domain] = routing.Path(route)
	}
	for _, route := range routes.NormaliseRoutes(userRoutes) {
		if route.Server != "" {
			rawServers[route.Domain] = route.Server
		}
	}
	var zapretLegacy, zapretPolicy bool
	if len(selection.Rules) > 0 {
		zapretLegacy = s.zapretRunningLegacyForPlan() && !settings.ZapretUserOff
		zapretPolicy = s.zapretRunningForPlan() && !settings.ZapretUserOff
	}
	forcedDomains := legacyForcedProxyDomains(st.Data, settings)
	full := settings.Mode == "all" || settings.TunFull()
	allowFallback := fallbackEnabled(st.Data, settings)
	selectPath := selectPathEnabled(st.Data, settings)
	canonicalOrder := profileCanonicalOrdering(st, settings, selection, forcedDomains)
	probeOpts := routing.ProbePermissionOptions{
		PolicyActive:     selectPath,
		FallbackDisabled: !allowFallback,
		Ordering:         routing.ProbeOrderLegacy,
	}
	if canonicalOrder {
		probeOpts.Ordering = routing.ProbeOrderCanonical
	}
	profile := selection.CompileWithOptions(compileLayers, zapretLegacy, full, routing.CompileOptions{
		Dynamic: settings.Reachability.Mode != "off", SelectPath: selectPath, FallbackDisabled: !allowFallback,
		ForcedVPN: forcedDomains, UserServers: rawServers, PolicyZapretAvailable: &zapretPolicy,
	})
	ordered := false
	preserveOrder := false
	if !settings.TunFull() && settings.Mode != "all" {
		var promoted []config.ProfileRoute
		if len(selection.Rules) > 0 {
			for _, r := range routes.NormaliseRoutes(userRoutes) {
				// Fixed profile restrictions and forced legacy VPN remain stronger
				// than raw user routes (health and engine must agree).
				if rule, ok := selection.RuleForProbeTargetWithOptions(r.Domain, probeOpts); ok {
					if rule.Path == "block" {
						continue
					}
					if rule.Path == "vpn" && r.Route == "direct" {
						continue
					}
				}
				if r.Route == "direct" && forcedDomainCovers(forcedDomains, r.Domain) {
					continue
				}
				// Promote only routes that resolve an overlap with an automatic
				// selector; ordinary raw routes keep legacy placement below the
				// engine's protected built-in rules.
				if !rawOverlapsAutoRoute(profile, r.Domain) {
					continue
				}
				blocked := false
				requiresVPN := false
				if selectPath {
					blocked = routing.RawRouteBlockedByRules(selection.Rules, r.Domain, r.Route, zapretPolicy, full, allowFallback)
					for _, rule := range selection.Rules {
						if rule.Path != "auto" && rule.Path != "tgws" {
							continue
						}
						if rule.Policy == nil && selection.Policy == nil {
							continue
						}
						p, _ := selection.RulePolicy(rule)
						if p == nil {
							continue
						}
						if rawRuleCovers(rule, r.Domain) {
							if r.Route != "proxy" {
								continue
							}
							if !routing.RawRouteAllowedByRules([]routing.ProfileRule{rule}, r.Domain, r.Route, zapretPolicy, full, allowFallback) {
								continue
							}
							// Explicit raw proxy routes never inherit an automatic
							// direct fallback; active VPN restrictions require a real
							// selected VPN transport.
							requiresVPN = true
							continue
						}
						// A broader raw route must not shadow a narrower policy-bearing
						// automatic route. Keep that intersection in its policy tier so
						// sibling destinations remain under the raw route unchanged.
						protectOverlappingPolicyAutoRoutes(profile, rule, r.Domain)
					}
				}
				promoted = append(promoted, config.ProfileRoute{Target: r.Domain, Path: r.Route, Server: r.Server, Raw: true, RawBlocked: blocked, RequiresVPN: requiresVPN})
			}
		}
		if canonicalOrder {
			profile = append(profile, promoted...)
			config.OrderProfile(profile)
			ordered = true
		} else if len(promoted) > 0 {
			profile = mergePromotedRawLegacy(profile, promoted)
			preserveOrder = true
		}
	}
	return profile, ordered, preserveOrder
}

// rawRouteSuffixOrder is the effective raw-route ordering gate shared by
// compilation and fingerprinting. Dynamic capture always keeps suffix order;
// policy-only static modes require effective select_path permission.
func rawRouteSuffixOrder(st *storage.State, settings routing.Settings, selection routing.Selection) bool {
	return settings.Reachability.Mode != "off" ||
		selectPathEnabled(st.Data, settings) && (selection.Policy != nil || selection.PolicyApplies())
}

func (s *Server) buildRoutingInput(st *storage.State, eff EffectiveRouting) (*config.Input, error) {
	settings := routing.SettingsFrom(st.Data)
	eff = s.normalizeEffective(st, eff)
	layers := s.loadLayers()
	userRoutes, err := s.routingUserRoutes(st, layers)
	if err != nil {
		return nil, err
	}
	selection, err := routing.ResolveProfiles(st.Data)
	if err != nil {
		return nil, err
	}
	// Automatic observation layers must not become static direct/proxy rules
	// ahead of the adaptive catch-all when unmatched captured destinations are
	// governed by the profile policy evaluator. Explicit user routes and static
	// (off/full-exhaustion uses FinalBlock) behavior remain intact.
	effectiveLayers := effectiveRoutingLayers(st, settings, selection, layers)
	// Слои решений (P1.1.2): effective-записи вне user-правил —
	// direct → DirectDomains, proxy → PriorityProxyDomains (порядок
	// правил в BuildConfig: user → audit direct → priority proxy → …).
	var direct, priority []string
	for domain, path := range effectiveLayers.Effective() {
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
	profile, ordered, preserveOrder := s.resolveProfileRoutes(st, settings, selection, layers, userRoutes)
	// Старые флаги config.Input — адаптер legacy-групп из путей групп.
	ytVia, dcVia := legacyStreamFlags(settings.ServiceCatalog, s.groupPaths(settings, eff))
	auditSeen := map[string]bool{}
	var auditTargets []string
	for _, domain := range append(routing.DefaultAuditDomains(), settings.Selection.AuditTargets(settings.Reachability.Mode != "off")...) {
		if domain != "" && !auditSeen[domain] {
			auditSeen[domain] = true
			auditTargets = append(auditTargets, domain)
		}
	}
	sort.Strings(auditTargets)
	unknownEligible := unknownFullTunnelPolicyEligible(st, settings, selection)
	unknownVPN := false
	finalBlock := false
	if unknownEligible {
		full := settings.Mode == "all" || settings.TunFull()
		policyPath := routing.StaticPolicyPathWithFallback(*selection.Policy, false, full, fallbackEnabled(st.Data, settings))
		unknownVPN = policyPath == "proxy"
		finalBlock = policyPath == "block" || unknownVPN && s.mainOutboundIsDirect()
	}
	return &config.Input{
		ProfileRoutes: profile, ProfileOrdered: ordered, ProfilePreserveOrder: preserveOrder,
		FinalBlock:            finalBlock,
		UnknownPolicyEligible: unknownEligible,
		UnknownPolicyVPN:      unknownVPN,
		RawSuffixOrder:        rawRouteSuffixOrder(st, settings, selection),
		AdaptiveAll:           settings.Reachability.Mode == "all_captured" && settings.Mode != "all" && !settings.TunFull(),
		RoutingMode:           settings.Mode,
		StreamViaProxy:        ytVia,
		DiscordViaProxy:       dcVia,
		DiscordVia:            settings.DiscordVia,
		// Каталог авторитетен: потоковые домены задаёт только ServiceRoutes,
		// резервные legacy-списки движков не подмешиваются.
		CatalogStreams:       !settings.TunFull(),
		CatalogAuthoritative: true,
		ServiceRoutes:        s.serviceRoutes(settings, eff),
		UserRoutes:           userRoutes,
		DirectDomains:        direct,
		PriorityProxyDomains: priority,
		AuditTargets:         auditTargets,
		PreferredProxyPort:   settings.XrayPort,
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
