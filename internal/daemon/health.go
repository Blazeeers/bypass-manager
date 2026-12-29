package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/policy"
	domainroutes "github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// healthCycleMinutes — дефолт периода расписания проб (настройка
// health_minutes, P1.3; план §таблица настроек — 10).
const healthCycleMinutes = 10

// healthTimeout — общий бюджет одного цикла проб.
const healthTimeout = 90 * time.Second

// SetHealthProber задаёт порт проб (вызывается cmd до Start; nil — пробы
// не запускаются).
func (s *Server) SetHealthProber(p HealthProber) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.healthProber = p
}

// SetDPIController/SetTgwsController — контроллеры механизмов для
// сервисных пунктов здоровья (адаптеры P1.2/P1.5).
func (s *Server) SetDPIController(c DPIController) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.dpi = c
}

func (s *Server) SetTgwsController(c TgwsController) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.tgws = c
}

func (s *Server) SetDRouteController(c DRouteController) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.droute = c
}

func (s *Server) healthProberPort() HealthProber {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.healthProber
}

func (s *Server) dpiController() DPIController {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.dpi
}

func (s *Server) tgwsController() TgwsController {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.tgws
}

func (s *Server) drouteController() DRouteController {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.droute
}

// healthStore — отдельное хранилище отчёта (не двигает ревизию
// пользовательских настроек; образец — recovery/routing-хранилища).
func (s *Server) healthStore() *storage.Store {
	return storage.NewStore(filepath.Join(s.dataDir, "health"))
}

// healthCycleMS — период расписания проб из настроек (health_minutes,
// P1.3); некорректное значение — дефолт.
func (s *Server) healthCycleMS(st *storage.State) int64 {
	minutes := healthCycleMinutes
	if st != nil {
		if m := routing.SettingsFrom(st.Data).HealthMinutes; m > 0 {
			minutes = m
		}
	}
	return int64(minutes) * 60 * 1000
}

// maybeHealthCycle — расписание (P0.5.3): вызывается из routingTick; если
// пробайдер есть, отчёт отсутствует или устарел (now > at + период) —
// запуск цикла асинхронно (под флагом healthRunning: один активный цикл).
func (s *Server) maybeHealthCycle(st *storage.State) {
	if s.healthProberPort() == nil {
		return
	}
	s.healthMu.Lock()
	if s.healthRunning {
		s.healthMu.Unlock()
		return
	}
	if saved, err := s.healthStore().Load(); err == nil {
		if raw, ok := saved.Data["report"].(string); ok && raw != "" {
			var rep struct {
				Generation *int  `json:"generation"`
				AtMS       int64 `json:"at_ms"`
			}
			if json.Unmarshal([]byte(raw), &rep) == nil {
				if rep.Generation != nil && *rep.Generation == connGeneration(st) && s.nowFunc().UnixMilli() < rep.AtMS+s.healthCycleMS(st) {
					s.healthMu.Unlock()
					return
				}
			}
		}
	}
	s.healthRunning = true
	s.healthMu.Unlock()
	s.routingWG.Go(func() {
		defer func() {
			s.healthMu.Lock()
			s.healthRunning = false
			s.healthMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
		defer cancel()
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-s.stopCh:
				cancel()
			case <-done:
			}
		}()
		s.runHealthCycle(ctx, policy.DefaultHealthItems())
	})
}

func healthProbeDomains(settings routing.Settings, item string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(host string) {
		host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if host != "" && !seen[host] {
			seen[host] = true
			out = append(out, host)
		}
	}
	for _, d := range probe.TargetDomains(item) {
		add(d)
	}
	if g, ok := settings.ServiceCatalog.Group(item); ok {
		for _, d := range settings.ServiceCatalog.Domains(g.ID) {
			add(d)
		}
	}
	if strings.Contains(item, ".") {
		add(item)
	}
	return out
}

func probeHostMatches(pattern, target string) bool {
	p := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pattern), "."))
	t := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "."))
	return p != "" && t != "" && (p == t || strings.HasSuffix(t, "."+p))
}

func matchingUserProbeRoute(routes map[string]string, target string) (string, bool) {
	best := 0
	route := ""
	found := false
	for domain, r := range routes {
		if matched, spec := routing.MatchRuleDomain(domain, target); matched && (!found || spec > best) {
			best, route, found = spec, r, true
		}
	}
	return route, found
}

func matchingLayerProbeRoute(layers map[string]routing.Path, target string) (routing.Path, bool) {
	best := 0
	var path routing.Path
	found := false
	for domain, p := range layers {
		if matched, spec := routing.MatchRuleDomain(domain, target); matched && (!found || spec > best) {
			best, path, found = spec, p, true
		}
	}
	return path, found
}

type healthProbePolicy struct {
	settings         routing.Settings
	zapret           bool
	policyZapret     bool
	full             bool
	opts             routing.ProbePermissionOptions
	userRoutes       map[string]string
	layers           routing.Layers
	forced           map[string]bool
	forcedHost       []string
	mainDirect       bool
	userRouteServers map[string]string
	outboundDirect   func(string) bool
	nativeRules      []NativePolicyRule
}

// unknownProbeBehavior mirrors AdaptiveSession's unknown destination gate for
// probe authorization: only unknown_destinations=auto applies profile policy.
func unknownProbeBehavior(data map[string]any, settings routing.Settings) (mode, path string) {
	auto, eff := adaptiveAutomation(data, settings)
	mode = effectiveString(eff, automation.SwitchUnknownDestinations)
	if mode == "" || mode == automation.UnknownAuto {
		return automation.UnknownAuto, ""
	}
	path = string(auto.DefaultPath)
	switch path {
	case "direct", "proxy", "block":
		return mode, path
	}
	if settings.Mode == "all" || settings.TunFull() {
		return mode, "proxy"
	}
	return mode, "direct"
}

func (s *Server) newHealthProbePolicy(st *storage.State, settings routing.Settings, zapret bool) healthProbePolicy {
	// Only raw xray_routes are explicit user overrides for probe policy;
	// routes synthesized from profile rules (e.g. tgws -> proxy) must not
	// widen the rule's policy permissions.
	userRoutes := map[string]string{}
	if raw, err := routing.NormaliseUserRoutes(st.Data["xray_routes"]); err == nil {
		for domain, route := range raw {
			userRoutes[domain] = route
		}
	}
	userRouteServers := map[string]string{}
	if raw, ok := st.Data["xray_routes"].(map[string]any); ok {
		for _, entry := range domainroutes.NormaliseRoutes(raw) {
			if entry.Server != "" {
				userRouteServers[entry.Domain] = entry.Server
			}
		}
	}
	forced := legacyForcedGroupsForHealth(st.Data, settings)
	forcedDomains := legacyForcedProxyDomains(st.Data, settings)
	unknownMode, unknownPath := unknownProbeBehavior(st.Data, settings)
	opts := routing.ProbePermissionOptions{
		PolicyActive:     selectPathEnabled(st.Data, settings),
		FallbackDisabled: !fallbackEnabled(st.Data, settings),
		UnknownMode:      unknownMode,
		UnknownPath:      unknownPath,
		Ordering:         probeCanonicalOrdering(st, settings, forcedDomains),
	}
	var forcedHosts []string
	seenHost := map[string]bool{}
	for id, on := range forced {
		if !on {
			continue
		}
		for _, domain := range healthProbeDomains(settings, id) {
			if rule, ok := settings.Selection.RuleForProbeTargetWithOptions(domain, opts); ok {
				switch rule.Path {
				case "direct", "zapret", "tgws":
					// An explicit fixed exception waives forced VPN only for
					// destinations it actually governs.
					continue
				}
			}
			if !seenHost[domain] {
				seenHost[domain] = true
				forcedHosts = append(forcedHosts, domain)
			}
		}
	}
	// Prior audit/escalation verdicts are observations, not safety
	// restrictions: a new probe/audit cycle must be able to re-measure both
	// paths. Only explicit user overrides and profile/legacy policy restrict it.
	layers := s.loadLayers()
	layers.Audit = nil
	layers.Escalation = nil
	layers.ZapretOff = nil
	policyZapret := zapret
	if dpi := s.dpiController(); dpi != nil {
		if _, managed := dpi.(*managedDPI); managed {
			policyZapret = zapret && s.zapretRunningForPlan()
		}
	}
	nativeRules := s.nativePolicyRulesSnapshot()
	return healthProbePolicy{
		settings: settings, zapret: zapret, policyZapret: policyZapret, full: settings.Mode == "all" || settings.TunFull(),
		opts:             opts,
		userRoutes:       userRoutes,
		layers:           layers,
		forced:           forced,
		forcedHost:       forcedHosts,
		mainDirect:       s.mainOutboundIsDirect(),
		userRouteServers: userRouteServers,
		outboundDirect:   s.outboundIsDirect,
		nativeRules:      nativeRules,
	}
}

func probeCanonicalOrdering(st *storage.State, settings routing.Settings, forcedDomains []string) string {
	if profileCanonicalOrdering(st, settings, settings.Selection, forcedDomains) {
		return routing.ProbeOrderCanonical
	}
	return routing.ProbeOrderLegacy
}

func (p healthProbePolicy) selectedRouteServer(target string) string {
	if rule, ok := p.settings.Selection.RuleForProbeTargetWithOptions(target, p.opts); ok {
		if rule.Server != "" {
			return rule.Server
		}
		switch rule.Path {
		case "vpn", "block", "direct", "zapret", "tgws":
			return ""
		}
	}
	best := -1
	server := ""
	found := false
	for domain := range p.userRoutes {
		if matched, spec := routing.MatchRuleDomain(domain, target); matched && (!found || spec > best) {
			best, server, found = spec, p.userRouteServers[domain], true
		}
	}
	return server
}

func (p healthProbePolicy) nativeAction(target string) string {
	return nativeRulesAction(p.nativeRules, target)
}

func (p healthProbePolicy) nativeProxyAllowed(capabilityTarget string, mainOnly bool) bool {
	directOnly := p.mainDirect
	if !mainOnly {
		directOnly = p.selectedOutboundDirect(capabilityTarget)
	}
	return !directOnly
}

func (p healthProbePolicy) nativeTargetAllows(target, capabilityTarget string, viaProxy, mainOnly bool) bool {
	switch p.nativeAction(target) {
	case "block":
		return false
	case "proxy":
		return viaProxy && p.nativeProxyAllowed(capabilityTarget, mainOnly)
	default:
		return true
	}
}

func (p healthProbePolicy) selectedOutboundDirect(target string) bool {
	server := p.selectedRouteServer(target)
	if p.outboundDirect != nil {
		return p.outboundDirect(server)
	}
	return p.mainDirect
}

func (p healthProbePolicy) routeAllowed(target string, viaProxy bool) bool {
	return p.routeAllowedMode(target, viaProxy, false)
}

func (p healthProbePolicy) routeAllowedMainOnly(target string, viaProxy bool) bool {
	return p.routeAllowedMode(target, viaProxy, true)
}

func (p healthProbePolicy) routeAllowedMode(target string, viaProxy bool, mainOnly bool) bool {
	opts := p.opts
	policyZapret := p.policyZapret
	opts.PolicyZapret = &policyZapret
	direct, proxy := p.settings.Selection.ProbePermissionsWithOptions(target, p.zapret, p.full, opts)
	baseDirect, baseProxy := direct, proxy
	fixedBlocked, fixedVPN, fixedExplicit, fixedTGWS := false, false, false, false
	applyForced := true
	ruleLevelPolicy := false
	ruleMatched := false
	forcedMatched := false
	if rule, ok := p.settings.Selection.RuleForProbeTargetWithOptions(target, p.opts); ok {
		ruleMatched = true
		switch rule.Path {
		case "block":
			fixedBlocked = true
		case "vpn":
			fixedVPN = true
		case "direct", "zapret":
			fixedExplicit = true
			// Explicit fixed profile routes are stronger than legacy defaults.
			applyForced = false
		case "tgws":
			fixedTGWS = true
			applyForced = false
		}
		ruleLevelPolicy = p.opts.PolicyActive && rule.Policy != nil && (rule.Path == "auto" || rule.Path == "tgws")
	}
	layer, source := p.layers.VerdictFor(target)
	if layer == routing.PathBlock {
		fixedBlocked = true
	}
	rawRoute, hasRaw := matchingUserProbeRoute(p.userRoutes, target)
	if hasRaw && ruleLevelPolicy {
		hasRaw = routing.RawRouteAllowedByRules(p.settings.Selection.Rules, target, rawRoute, p.policyZapret, p.full, !p.opts.FallbackDisabled)
	}
	if hasRaw {
		switch rawRoute {
		case "direct":
			direct = !p.full
			proxy = false
		case "proxy":
			direct = false
			proxy = true
		case "block":
			direct, proxy = false, false
			fixedBlocked = true
		}
	} else if layer != "" {
		if source == routing.SourceUser {
			switch layer {
			case routing.PathDirect:
				if !ruleLevelPolicy || baseDirect {
					direct = !p.full
					proxy = false
				}
			case routing.PathProxy:
				if !ruleLevelPolicy || baseProxy {
					direct = false
					proxy = true
				}
			case routing.PathBlock:
				direct, proxy = false, false
			}
		} else {
			switch layer {
			case routing.PathDirect:
				proxy = false
			case routing.PathProxy:
				direct = false
			case routing.PathBlock:
				direct, proxy = false, false
			}
		}
	}
	// Fixed profile restrictions are stronger than raw/synthetic user routes;
	// an explicit block can never be reopened.
	if fixedExplicit || fixedTGWS {
		direct, proxy = baseDirect, baseProxy
	}
	if fixedVPN {
		direct = false
		proxy = true
	}
	if fixedBlocked {
		direct, proxy = false, false
	}
	if applyForced {
		for _, host := range p.forcedHost {
			if probeHostMatches(host, target) {
				forcedMatched = true
				direct = false
				if !fixedBlocked {
					proxy = true
				}
				break
			}
		}
	}
	legacyUnknownProxy := !ruleMatched && !hasRaw && layer == "" && !forcedMatched &&
		p.opts.UnknownMode == automation.UnknownDefaultPath && p.opts.UnknownPath == "proxy"
	if !direct && !legacyUnknownProxy {
		// Only destinations whose effective permissions require proxy/VPN lose
		// the probe path when the selected outbound is physically direct-only.
		// Audit/quality/private adaptive probes opt into the main-only check.
		directOnly := p.mainDirect
		if !mainOnly {
			directOnly = p.selectedOutboundDirect(target)
		}
		if directOnly {
			proxy = false
		}
	}
	switch p.nativeAction(target) {
	case "block":
		direct, proxy = false, false
	case "proxy":
		direct = false
		if !p.nativeProxyAllowed(target, mainOnly) {
			proxy = false
		}
	}
	if viaProxy {
		return proxy
	}
	return direct
}

func (p healthProbePolicy) explicitTargetRule(target string) bool {
	if _, ok := p.settings.Selection.RuleForProbeTargetWithOptions(target, p.opts); ok {
		return true
	}
	if _, ok := matchingUserProbeRoute(p.userRoutes, target); ok {
		return true
	}
	layer, _ := p.layers.VerdictFor(target)
	return layer != ""
}

// routeAllowedResolved authorizes a resolved numeric address in the context
// of the originally permitted hostname: address-specific explicit rules still
// apply, otherwise the host rule's authorization is inherited.
func (p healthProbePolicy) routeAllowedResolved(host, addr string, viaProxy bool) bool {
	return p.routeAllowedResolvedMode(host, addr, viaProxy, false)
}

func (p healthProbePolicy) routeAllowedResolvedMainOnly(host, addr string, viaProxy bool) bool {
	return p.routeAllowedResolvedMode(host, addr, viaProxy, true)
}

func (p healthProbePolicy) routeAllowedResolvedMode(host, addr string, viaProxy bool, mainOnly bool) bool {
	allowed := p.routeAllowed
	if mainOnly {
		allowed = p.routeAllowedMainOnly
	}
	if !allowed(host, viaProxy) {
		return false
	}
	if !p.nativeTargetAllows(addr, host, viaProxy, mainOnly) {
		return false
	}
	if p.explicitTargetRule(addr) && !allowed(addr, viaProxy) {
		return false
	}
	return true
}

func (p healthProbePolicy) permissions(item string) (direct, proxy bool) {
	return p.permissionsMode(item, false)
}

func (p healthProbePolicy) permissionsMainOnly(item string) (direct, proxy bool) {
	return p.permissionsMode(item, true)
}

func (p healthProbePolicy) permissionsMode(item string, mainOnly bool) (direct, proxy bool) {
	domains := healthProbeDomains(p.settings, item)
	if len(domains) == 0 {
		return !p.forced[item], true
	}
	allowed := p.routeAllowed
	if mainOnly {
		allowed = p.routeAllowedMainOnly
	}
	direct, proxy = true, true
	for _, domain := range domains {
		if !allowed(domain, false) {
			direct = false
		}
		if !allowed(domain, true) {
			proxy = false
		}
	}
	return direct, proxy
}

// runHealthCycle — цикл проб (P0.5.3): сетевые пункты — через порт проб;
// сервисные (zapret/tgwsproxy/tun) — из контроллеров механизмов; отчёт
// сохраняется в health-хранилище; публикуется health.updated.
func (s *Server) runHealthCycle(ctx context.Context, items []map[string]any) {
	prober := s.healthProberPort()
	if prober == nil {
		return
	}
	st, loadErr := s.store.Load()
	env := deniedHealthEnv()
	if loadErr == nil {
		env = s.healthEnvForState(st)
	}
	trial := s.trialActive()
	proberItems := []string{}
	var serviceItems []string
	for _, item := range items {
		probe, _ := item["probe"].(string)
		if probe == "" {
			probe, _ = item["id"].(string)
		}
		switch probe {
		case "zapret", "tgwsproxy", "tun":
			serviceItems = append(serviceItems, probe)
		default:
			if probe != "" {
				proberItems = append(proberItems, probe)
			}
		}
	}
	if loadErr == nil {
		settings := routing.SettingsFrom(st.Data)
		zapret := false
		if dpi := s.dpiController(); dpi != nil {
			zapret = dpi.Status(ctx).Observed == "running"
		}
		if settings.ZapretUserOff {
			zapret = false
		}
		hp := s.newHealthProbePolicy(st, settings, zapret)
		filtered := proberItems[:0]
		for _, id := range proberItems {
			direct, proxy := hp.permissions(id)
			if !direct && !proxy {
				continue
			}
			filtered = append(filtered, id)
		}
		proberItems = filtered
	} else {
		// Fail closed: without an authorization snapshot no network probe runs.
		proberItems = nil
	}
	outItems := []map[string]any{}
	for _, r := range prober.Run(ctx, env, proberItems) {
		outItems = append(outItems, map[string]any{
			"id": r.ID, "path": r.Path, "state": r.State, "detail": r.Detail,
			"ms": r.MS, "at_ms": r.AtMS,
		})
	}
	// Проверяем восстановление основного пути отдельно от состояния VPN.
	// Не посылаем прямые пробы при явном выборе VPN. Recovery reloads live
	// state so a settings change during the main pass cannot authorize stale
	// direct probes.
	var recovery []map[string]any
	if loadErr == nil && env.ProxyAddr != "" && !trial {
		if freshSt, ferr := s.store.Load(); ferr == nil {
			freshEnv := s.healthEnvForState(freshSt)
			settings := routing.SettingsFrom(freshSt.Data)
			if settings.StreamFallback && !settings.TunEnabled && settings.Mode != "all" && !settings.ZapretUserOff {
				cat := settings.ServiceCatalog
				decision, hasDecision := s.routingAdvisorLast()
				userForced := legacyForcedGroupsForHealth(freshSt.Data, settings)
				var retry []string
				for _, id := range proberItems {
					g, ok := cat.Group(id)
					if !ok || g.Class != "stream" {
						continue
					}
					viaProxy := freshEnv.ViaProxyByGroup[g.ID]
					if hasDecision {
						reason := decision.Reasons[g.ID]
						if reason == "user" || reason == "mode_all" {
							viaProxy = false
						}
					}
					if userForced[g.ID] {
						viaProxy = false
					}
					if !viaProxy {
						continue
					}
					zapret := false
					if dpi := s.dpiController(); dpi != nil {
						zapret = dpi.Status(ctx).Observed == "running"
					}
					if settings.ZapretUserOff {
						zapret = false
					}
					hp := s.newHealthProbePolicy(freshSt, settings, zapret)
					directAllowed, _ := hp.permissions(g.ID)
					if !directAllowed {
						continue
					}
					forced := false
					for _, domain := range cat.Domains(g.ID) {
						if settings.UserRoutes[domain] == "proxy" {
							forced = true
						}
					}
					if !forced {
						retry = append(retry, id)
					}
				}
				if len(retry) > 0 {
					direct := freshEnv
					direct.YouTubeViaProxy, direct.DiscordViaProxy = false, false
					direct.ViaProxyByGroup = map[string]bool{}
					for _, r := range prober.Run(ctx, direct, retry) {
						if r.Path == "direct" {
							recovery = append(recovery, map[string]any{"id": r.ID, "path": r.Path, "state": r.State, "at_ms": r.AtMS})
						}
					}
				}
			}
		}
	}
	for _, probe := range serviceItems {
		outItems = append(outItems, s.healthServiceItem(ctx, probe))
	}
	if ctx.Err() != nil || s.stopping() || loadErr != nil || !s.currentHealthGeneration(connGeneration(st)) {
		return
	}
	now := s.nowFunc()
	verdict := policy.Verdict(outItems)
	level := policy.Level(outItems, policy.HealthCriticalBuiltins)
	report := map[string]any{"generation": connGeneration(st),
		"at_ms":          now.UnixMilli(),
		"fresh_until_ms": now.Add(time.Duration(s.healthCycleMS(st)) * time.Millisecond).UnixMilli(),
		"verdict":        verdict,
		"level":          level,
		"recovery":       recovery,
		"trial":          trial || s.trialActive(), // zapret.sweep (P1.2.3): вердикт не повышается
		"items":          outItems,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return
	}
	if _, err := s.healthStore().Save(func(st *storage.State) { st.Data["report"] = string(raw) }); err != nil {
		return
	}
	s.bus.Publish("health.updated", map[string]any{
		"generation": connGeneration(st), "verdict": verdict, "level": level, "at_ms": now.UnixMilli(),
	})
}

func deniedHealthEnv() HealthEnv {
	env := HealthEnv{
		TelegramViaProxy:   false,
		ViaProxyByGroup:    map[string]bool{},
		ProbeDirectAllowed: map[string]bool{},
		ProbeProxyAllowed:  map[string]bool{},
		HostAllowed:        func(string, bool) bool { return false },
		AddressAllowed:     func(string, string, bool) bool { return false },
	}
	return env
}

// liveHealthProbePolicy reloads settings for one authorization decision. It
// holds no daemon lock across caller I/O and fails closed on state errors.
func (s *Server) liveHealthProbePolicy() (healthProbePolicy, bool) {
	_, _, hp, _, err := s.auditProbeState(context.Background())
	if err != nil {
		return healthProbePolicy{}, false
	}
	return hp, true
}

// healthEnv — окружение проб: адрес локального прокси (если сеанс running
// и путь verified; иначе пусто — VPN-проба вернёт bad) и путь каждой
// stream-группы каталога: измерение идёт через прокси, если группа
// применена на VPN-пути (или так требует явное намерение/маршрут). Старые
// поля YouTubeViaProxy/DiscordViaProxy — снимок адаптера legacy-групп.
func (s *Server) healthEnv() HealthEnv {
	st, err := s.store.Load()
	if err != nil {
		return deniedHealthEnv()
	}
	return s.healthEnvForState(st)
}

func (s *Server) healthEnvForState(st *storage.State) HealthEnv {
	env := HealthEnv{
		TelegramViaProxy:   true,
		ViaProxyByGroup:    map[string]bool{},
		ProbeDirectAllowed: map[string]bool{},
		ProbeProxyAllowed:  map[string]bool{},
	}
	eff := s.effectiveRouting(st)
	initial := initialRouting(st)
	settings := routing.SettingsFrom(st.Data)
	cat := settings.ServiceCatalog
	decision, hasDecision := s.routingAdvisorLast()
	forced := legacyForcedGroupsForHealth(st.Data, settings)
	zapret := false
	if dpi := s.dpiController(); dpi != nil {
		zapret = dpi.Status(context.Background()).Observed == "running"
	}
	if settings.ZapretUserOff {
		zapret = false
	}
	hp := s.newHealthProbePolicy(st, settings, zapret)
	env.HostAllowed = func(host string, viaProxy bool) bool {
		cur, ok := s.liveHealthProbePolicy()
		return ok && cur.routeAllowed(host, viaProxy)
	}
	env.AddressAllowed = func(host, addr string, viaProxy bool) bool {
		cur, ok := s.liveHealthProbePolicy()
		return ok && cur.routeAllowedResolved(host, addr, viaProxy)
	}
	proxyPaths := map[string]string{}
	for _, g := range cat.PlannedGroups() {
		if g.Class != "stream" {
			continue
		}
		viaProxy := isVPNPath(eff.Groups[g.ID]) || isVPNPath(initial.Groups[g.ID]) || forced[g.ID]
		if hasDecision && isVPNPath(decision.Groups[g.ID]) {
			viaProxy = true
		}
		for _, domain := range cat.Domains(g.ID) {
			if settings.UserRoutes[domain] == "proxy" {
				viaProxy = true
				break
			}
		}
		direct, proxy := hp.permissions(g.ID)
		env.ProbeDirectAllowed[g.ID] = direct
		env.ProbeProxyAllowed[g.ID] = proxy
		if !direct && !proxy {
			viaProxy = false
		} else {
			if !proxy {
				viaProxy = false
			}
			if !direct {
				viaProxy = true
			}
		}
		env.ViaProxyByGroup[g.ID] = viaProxy
		if viaProxy {
			proxyPaths[g.ID] = string(krouting.PathVPN)
		} else {
			proxyPaths[g.ID] = string(krouting.PathDirect)
		}
	}
	env.YouTubeViaProxy, env.DiscordViaProxy = legacyStreamFlags(cat, proxyPaths)
	for _, id := range policy.HealthBuiltinProbes {
		direct, proxy := hp.permissions(id)
		env.ProbeDirectAllowed[id] = direct
		env.ProbeProxyAllowed[id] = proxy
	}
	setPathFlag := func(flag *bool, direct, proxy bool) {
		if !direct && !proxy {
			*flag = false
			return
		}
		if !proxy {
			*flag = false
		}
		if !direct {
			*flag = true
		}
	}
	setPathFlag(&env.YouTubeViaProxy, env.ProbeDirectAllowed["youtube"], env.ProbeProxyAllowed["youtube"])
	setPathFlag(&env.DiscordViaProxy, env.ProbeDirectAllowed["discord"], env.ProbeProxyAllowed["discord"])
	setPathFlag(&env.TelegramViaProxy, env.ProbeDirectAllowed["telegram"], env.ProbeProxyAllowed["telegram"])
	if normalizeSessionState(connStatus(st)) == SessionRunning {
		if ex := s.currentExecutor(); ex != nil {
			if x := ex.Status(); x.Running && x.Path == "verified" {
				env.ProxyAddr = x.ListenAddr
			}
		}
	}
	return env
}

// healthServiceItem — сервисный пункт без сети: zapret/tgwsproxy — из
// контроллеров механизмов; tun — P0: не подключён (P1.4).
func (s *Server) healthServiceItem(ctx context.Context, probe string) map[string]any {
	now := s.nowFunc()
	item := func(state, detail string) map[string]any {
		return map[string]any{"id": probe, "path": "local", "state": state,
			"detail": detail, "ms": 0, "at_ms": now.UnixMilli()}
	}
	if probe == "zapret" || probe == "tgwsproxy" {
		if st, err := s.store.Load(); err == nil {
			cfg := routing.SettingsFrom(st.Data)
			if probe == "zapret" && cfg.ZapretUserOff || probe == "tgwsproxy" && cfg.TgwsManualOff {
				return item("warn", "off_config")
			}
		}
	}
	switch probe {
	case "zapret":
		dpi := s.dpiController()
		if dpi == nil {
			return item("bad", "адаптер не подключён")
		}
		return observedHealth(item, dpi.Status(ctx).Observed)
	case "tgwsproxy":
		tgws := s.tgwsController()
		if tgws == nil {
			return item("bad", "адаптер не подключён")
		}
		return observedHealth(item, tgws.Status(ctx).Observed)
	case "tun":
		return item("bad", "off")
	}
	return item("warn", "проба не реализована")
}

// handleHealthGet — отчёт проб: {} или {"items":[…]} — отчёт (с фильтром
// пунктов) и fresh bool.
func (s *Server) handleHealthGet(params map[string]any) (map[string]any, *protocol.Error) {
	saved, err := s.healthStore().Load()
	if err != nil {
		return nil, protocol.InternalError("чтение отчёта здоровья")
	}
	raw, _ := saved.Data["report"].(string)
	if raw == "" {
		return map[string]any{"report": nil, "fresh": false}, nil
	}
	var report map[string]any
	if json.Unmarshal([]byte(raw), &report) != nil {
		return nil, protocol.InternalError("отчёт здоровья повреждён")
	}
	fresh := false
	if until, ok := report["fresh_until_ms"].(float64); ok {
		gen, ok := report["generation"].(float64)
		fresh = ok && s.currentHealthGeneration(int(gen)) && s.nowFunc().UnixMilli() < int64(until)
	}
	if wanted, ok := params["items"].([]any); ok {
		ids := map[string]bool{}
		for _, it := range wanted {
			if name, ok := it.(string); ok {
				ids[name] = true
			}
		}
		items, _ := report["items"].([]any)
		filtered := []any{}
		for _, it := range items {
			obj, _ := it.(map[string]any)
			if obj == nil {
				continue
			}
			if id, _ := obj["id"].(string); ids[id] {
				filtered = append(filtered, obj)
			}
		}
		report["items"] = filtered
	}
	return map[string]any{"report": report, "fresh": fresh}, nil
}

// handleHealthRun — ручной запуск цикла (длинное задание, образцовая
// проводка — checks.run): operation_id обязателен, items опционально
// (фильтр встроенных пунктов по id).
func (s *Server) handleHealthRun(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	items := policy.DefaultHealthItems()
	if wanted, ok := params["items"].([]any); ok {
		ids := map[string]bool{}
		for _, it := range wanted {
			if name, ok := it.(string); ok {
				ids[name] = true
			}
		}
		filtered := []map[string]any{}
		for _, item := range items {
			if name, _ := item["id"].(string); ids[name] {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "health.run", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "health.run", "digest": digest, "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("health", func() error { return s.journal.Append(entry) }, func(ctx context.Context, j *jobs.Job) error {
		s.runHealthCycle(ctx, items)
		j.SetResult(map[string]any{"method": "health.run"})
		return nil
	})
	if serr != nil {
		if errors.Is(serr, jobs.ErrBusy) {
			return nil, protocol.NewError(protocol.KindBusy, "очередь заданий переполнена")
		}
		return nil, protocol.InternalError("приём задания")
	}
	result := map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	return result, nil
}

func observedHealth(item func(string, string) map[string]any, observed string) map[string]any {
	switch observed {
	case "off_config":
		return item("warn", "off_config")
	case "running":
		return item("ok", "running")
	case "warn", "degraded":
		return item("warn", "degraded")
	case "stopped", "off":
		return item("bad", "stopped")
	default:
		return item("bad", "unavailable")
	}
}
func (s *Server) currentHealthGeneration(gen int) bool {
	st, err := s.store.Load()
	return err == nil && connGeneration(st) == gen
}
