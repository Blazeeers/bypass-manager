package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/domain/policy"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Планировщик маршрутизации (P0.6): такт оркестратора собирает вход из
// состояния/портов/отчёта здоровья, получает чистое решение
// kernel/routing.Plan и применяет его эффекты (reconfigure Xray),
// храня бюджеты в routing-хранилище.

// routingGraceMS — гистерезис stream-fallback (P0.6.1).
const routingGraceMS int64 = 45 * 1000

// routingRestartBackoffMS — пауза между reconfigure (успех и отказ).
const routingRestartBackoffMS int64 = 30 * 1000

// routingGroupsVersion — версия формата Groups в бюджете планировщика.
const routingGroupsVersion = 1

// routingPlanBudget — бюджеты планировщика в routing-хранилище
// (Data["plan"], JSON). Ревизию пользовательских настроек не двигает.
// Groups — состояние групп по стабильному ID каталога; старые поля
// Last*/MismatchSinceMS — снимок совместимости через адаптер.
type routingPlanBudget struct {
	AuditStartMS    int64                `json:"audit_start_ms"`
	AppliedSettings string               `json:"applied_settings"`
	LastYouTubeVPN  bool                 `json:"last_youtube_vpn"`
	LastDiscordVPN  bool                 `json:"last_discord_vpn"`
	LastUserYouTube bool                 `json:"last_user_youtube"`
	LastUserDiscord bool                 `json:"last_user_discord"`
	MismatchSinceMS int64                `json:"mismatch_since_ms"`
	Groups          krouting.GroupStates `json:"groups,omitempty"`
	GroupsVersion   int                  `json:"groups_version,omitempty"`
	NextAllowedMS   int64                `json:"next_allowed_ms"`
	LastChangeMS    int64                `json:"last_change_ms"`
	LastAction      string               `json:"last_action"`
	LastReason      string               `json:"last_reason"`
	// Сеть и эскалация (P1.2.2/P1.3).
	PrevNetworkKey     string   `json:"prev_network_key"`
	EscalationAttempts int      `json:"escalation_attempts"`
	EscalationFailed   []string `json:"escalation_failed"`
	LastEscalationAtMS int64    `json:"last_escalation_at_ms"`
	// Самолечение (P1.3): кулдауны автоподъёма zapret и перезапуска tgws.
	LastZapretHealMS int64 `json:"last_zapret_heal_ms"`
	LastTgwsHealMS   int64 `json:"last_tgws_heal_ms"`
}

// routingAdvisorState — последнее решение планировщика (поток: такт
// пишет, IPC-обработчики читают).
type routingAdvisorState struct {
	confirmed    *EffectiveRouting // guarded by mu
	confirmedKey string
	lastBypass   string            // guarded by routingRun
	candidate    *EffectiveRouting // guarded by operationMu
	mu           sync.Mutex
	last         krouting.Decision
	set          bool
}

func (s *Server) routingAdvisorLast() (krouting.Decision, bool) {
	s.routingAdv.mu.Lock()
	defer s.routingAdv.mu.Unlock()
	return s.routingAdv.last, s.routingAdv.set
}

func (s *Server) setRoutingAdvisor(d krouting.Decision) {
	s.routingAdv.mu.Lock()
	defer s.routingAdv.mu.Unlock()
	s.routingAdv.last, s.routingAdv.set = d, true
}

func (s *Server) confirmedRouting() (EffectiveRouting, string, bool) {
	s.routingAdv.mu.Lock()
	defer s.routingAdv.mu.Unlock()
	if s.routingAdv.confirmed == nil {
		return EffectiveRouting{}, "", false
	}
	return *s.routingAdv.confirmed, s.routingAdv.confirmedKey, true
}

func (s *Server) recordRouting(eff EffectiveRouting, key string) {
	s.routingAdv.mu.Lock()
	defer s.routingAdv.mu.Unlock()
	s.routingAdv.confirmed = &eff
	s.routingAdv.confirmedKey = key
}

func (s *Server) routingSettingsKey(st *storage.State) string {
	settings := routing.SettingsFrom(st.Data)
	keys := map[string]any{"capture_mode": settings.Capture(), "reach_mode": settings.Reachability.Mode, "udp_idle": settings.Reachability.UDPIdleSeconds, "checks": settings.Reachability.ActiveChecks, "workers": settings.Reachability.ProbeWorkers, "budget": settings.Reachability.ProbesPerMinute}
	for _, key := range []string{"xray_routes", "routing_mode", "xray_port", "xray_stats_port", "routing_catalog", "routing_active", "routing_profiles", "service_catalog", "droute_socks_port", "droute_game_enabled", "youtube_via_vpn", "discord_via"} {
		keys[key] = st.Data[key]
	}
	keys["policy_managed_unknown"] = unknownPolicyManaged(st, settings, settings.Selection)
	keys["raw_suffix_order"] = rawRouteSuffixOrder(st, settings, settings.Selection)
	if settings.Selection.ID != "" {
		zapretLegacy := s.zapretRunningLegacyForPlan() && !settings.ZapretUserOff
		zapretPolicy := s.zapretRunningForPlan() && !settings.ZapretUserOff
		layers := s.loadLayers()
		if userRoutes, uerr := s.routingUserRoutes(st, layers); uerr == nil {
			profile, ordered, preserve := s.resolveProfileRoutes(st, settings, settings.Selection, layers, userRoutes)
			keys["resolved"] = map[string]any{"routes": profile, "ordered": ordered, "preserve": preserve}
		} else {
			keys["resolved"] = settings.Selection.CompileWithOptions(layers, zapretLegacy, settings.Mode == "all" || settings.TunFull(), routing.CompileOptions{
				Dynamic: settings.Reachability.Mode != "off", SelectPath: selectPathEnabled(st.Data, settings), FallbackDisabled: !fallbackEnabled(st.Data, settings),
				ForcedVPN: legacyForcedProxyDomains(st.Data, settings), PolicyZapretAvailable: &zapretPolicy,
			})
		}
		keys["final_block"] = unknownFullTunnelPolicyBlocked(st, settings, settings.Selection)
	}
	return operations.Fingerprint(keys)
}

// routingTickPlanner — шаг планировщика такта: вход → Plan → применить
// → сверить с effective → сохранить бюджеты/состояния групп → советник.
// События: automation.action (на каждое действие), routing.changed (при
// изменении решения).
func (s *Server) routingTickPlanner(st *storage.State) {
	settings := s.plannerSettings(st.Data)
	in := s.buildKernelInput(st)
	prev, hadPrev := s.routingAdvisorLast()
	d := krouting.Plan(in)
	if _, managed := s.tgwsController().(*managedTG); managed && s.moduleRT.moduleRunning("tg-ws-proxy") && (settings.TgwsManualOff || settings.TelegramMode != "tgws") {
		d.Actions = append(d.Actions, krouting.Action{Kind: krouting.ActServiceStop, Target: "tgws", Reason: "user_off"})
	}
	if in.Trial.Active {
		d.Actions = nil
	}
	appliedKey := s.loadPlanBudget().AppliedSettings
	if _, key, ok := s.confirmedRouting(); ok {
		appliedKey = key
	}
	wantedKey := s.routingSettingsKey(st)
	settingsChanged := appliedKey != "" && appliedKey != wantedKey
	if !in.Trial.Active && settingsChanged {
		d.Actions = append(d.Actions, krouting.Action{Kind: krouting.ActReconfigureXray, Target: "xray", Reason: "settings"})
	}
	candidateGroups := reconfigureGroups(settings.ServiceCatalog, d, in.Budgets.Groups, settingsChanged)
	// Смена применяемого пути любой группы каталога — повод пересобрать
	// конфигурацию движка; несколько групп за такт объединяются в один
	// routingReconfigure. Сравнивается именно кандидат на применение, а не
	// желаемый путь: смена желания в гистерезисе (или из-за свежего отчёта
	// здоровья) не должна пересобирать движок в обход grace. Pending — не
	// смена: группа уже ждёт применения. До первого такта сравнения нет.
	if !in.Trial.Active && hadPrev && !hasReconfigure(d.Actions) {
		// A prior decision may describe a stopped generation, or a desired
		// fallback still in hysteresis. Avoid replacing an already correct run.
		confirmed, _, haveConfirmed := s.confirmedRouting()
		for _, g := range settings.ServiceCatalog.PlannedGroups() {
			prevPath := prev.Groups[g.ID]
			if path := confirmed.Groups[g.ID]; haveConfirmed && path != "" && path != "pending" && path == candidateGroups[g.ID] {
				continue
			}
			if prevPath == "pending" || prevPath == candidateGroups[g.ID] {
				continue
			}
			d.Actions = append(d.Actions, krouting.Action{Kind: krouting.ActReconfigureXray, Target: "xray", Group: g.ID, Reason: "catalog"})
			break
		}
	}
	// Советник получает новое решение до reconfigure: сборка routing
	// input в рестарте читает пути групп из последнего решения.
	s.setRoutingAdvisor(d)
	s.applyRoutingDecision(st, &d, candidateGroups)
	b := s.loadPlanBudget()
	if b.AppliedSettings == "" && b.LastReason != "restart_failed" {
		b.AppliedSettings = wantedKey
	}
	if in.Services.VPN && normalizeSessionState(connStatus(st)) == SessionRunning && b.AuditStartMS == 0 {
		b.AuditStartMS = in.Budgets.NowMS
	}
	s.savePlanBudget(b)
	if !in.Trial.Active && in.Services.VPN && !settings.TunFull() && settings.Mode != "all" && normalizeSessionState(connStatus(st)) == SessionRunning && len(settings.Selection.AuditTargets(settings.Reachability.Mode != "off")) > 0 && b.AppliedSettings == wantedKey {
		id := operations.Fingerprint(map[string]any{"profile": settings.Selection, "network": in.Budgets.NetworkKey})
		saved, err := s.routingStore().Load()
		if err == nil && saved.Data["profile_audit"] != id && !s.stopping() {
			s.startScheduledAudit(in.Budgets.NowMS, id)
		}
	}
	// Сверка с effective: применено фактом — подтверждаем; расхождение —
	// группа ждёт (pending), Applied откатывается к факту.
	eff := s.effectiveRouting(st)
	cat := settings.ServiceCatalog
	for _, g := range cat.PlannedGroups() {
		gs := d.GroupStates[g.ID]
		effPath := eff.Groups[g.ID]
		desired := d.Groups[g.ID]
		if effPath != "" && effPath != "pending" {
			if effPath == desired {
				gs.Applied = desired
				gs.LastSuccessMS = in.Budgets.NowMS
				gs.MismatchMS = 0
			} else {
				gs.Applied = effPath
				d.Groups[g.ID] = "pending"
			}
		}
		d.GroupStates[g.ID] = gs
	}
	// Старые поля решения/бюджета — снимок через адаптер от применённых
	// путей групп (pending → фактический Applied), а не от желаемых.
	applied := make(map[string]string, len(d.GroupStates))
	for id, gs := range d.GroupStates {
		applied[id] = gs.Applied
	}
	yt, dc := legacyStreamFlags(cat, applied)
	var view krouting.Decision
	krouting.LegacyView(&view, in, d.GroupStates)
	d.YouTubeViaVPN, d.DiscordViaVPN, d.MismatchSinceMS = yt, dc, view.MismatchSinceMS

	b = s.loadPlanBudget()
	b.Groups = cloneGroupStates(d.GroupStates)
	b.GroupsVersion = routingGroupsVersion
	b.LastYouTubeVPN, b.LastDiscordVPN = yt, dc
	b.LastUserYouTube, b.LastUserDiscord = legacyUserFlags(cat, d.GroupStates)
	b.MismatchSinceMS = d.MismatchSinceMS
	s.savePlanBudget(b)

	s.setRoutingAdvisor(d)
	if !hadPrev || !maps.Equal(prev.Groups, d.Groups) || prev.YouTubeViaVPN != d.YouTubeViaVPN || prev.DiscordViaVPN != d.DiscordViaVPN {
		s.bus.Publish("routing.changed", map[string]any{
			"youtube_via_vpn": d.YouTubeViaVPN,
			"discord_via_vpn": d.DiscordViaVPN,
			"groups":          d.Groups,
			"reasons":         d.Reasons,
			"group_states":    d.GroupStates,
		})
	}
}

// hasReconfigure — есть ли в списке действие пересборки движка.
func hasReconfigure(actions []krouting.Action) bool {
	for _, a := range actions {
		if a.Kind == krouting.ActReconfigureXray {
			return true
		}
	}
	return false
}

// reconfigureGroups — пути групп для очередного reconfigure. Желаемый
// путь пишется, только если переход разрешён ядром (user/forced/
// stream_fallback) или это прямое следствие смены настроек/каталога в
// этом такте; группа в уже идущем гистерезисе сохраняет Applied, чтобы
// отдельная пересборка не обходила grace. Группы без reconfigure-действия
// в d.Actions свой применённый путь не меняют.
func reconfigureGroups(cat servicecatalog.Catalog, d krouting.Decision, prev krouting.GroupStates, settingsChanged bool) map[string]string {
	authorized := map[string]bool{}
	for _, a := range d.Actions {
		if a.Kind != krouting.ActReconfigureXray || a.Group == "" {
			continue
		}
		if a.Reason == "user" || a.Reason == "forced" || a.Reason == "stream_fallback" {
			authorized[a.Group] = true
		}
	}
	out := make(map[string]string, len(d.Groups))
	for _, g := range cat.PlannedGroups() {
		desired := d.Groups[g.ID]
		gs := d.GroupStates[g.ID]
		switch {
		case authorized[g.ID]:
			out[g.ID] = desired
		case desired == "" || desired == gs.Applied:
			out[g.ID] = desired
		case settingsChanged && prev[g.ID].MismatchMS == 0:
			out[g.ID] = desired
		default:
			out[g.ID] = gs.Applied
		}
	}
	return out
}

// buildKernelInput — вход планировщика: настройки из state.Data, сервисы
// из портов/сессии, здоровье из отчёта, слои оверрайдов, бюджеты из
// routing-хранилища (P1.3: Overrides/Broken/метки самолечения). Бюджет
// старого формата (без Groups) переводится адаптером при первом такте;
// группы (если есть) заменяют старые Last*-поля выбором.
func (s *Server) buildKernelInput(st *storage.State) krouting.Input {
	settings := s.plannerSettings(st.Data)
	b := s.loadPlanBudget()
	now := s.nowFunc().UnixMilli()
	lastAudit := s.lastAuditMS()
	if lastAudit == 0 {
		lastAudit = b.AuditStartMS
	}
	budgets := krouting.Budgets{
		NowMS:              now,
		GraceMS:            routingGraceMS,
		MismatchSinceMS:    b.MismatchSinceMS,
		LastAppliedYouTube: b.LastYouTubeVPN,
		LastAppliedDiscord: b.LastDiscordVPN,
		LastUserYouTube:    b.LastUserYouTube,
		LastUserDiscord:    b.LastUserDiscord,
		NextAllowedMS:      b.NextAllowedMS,
		LastChangeMS:       b.LastChangeMS,
		PrevNetworkKey:     b.PrevNetworkKey,
		EscalationAttempts: b.EscalationAttempts,
		EscalationFailed:   b.EscalationFailed,
		NetworkKey:         s.currentNetworkKey(),
		LastEscalationAtMS: b.LastEscalationAtMS,
		LastAuditMS:        lastAudit,
		LastZapretHealMS:   b.LastZapretHealMS,
		LastTgwsHealMS:     b.LastTgwsHealMS,
	}
	if len(b.Groups) > 0 {
		budgets.Groups = cloneGroupStates(b.Groups)
	}
	if eff, _, ok := s.confirmedRouting(); ok {
		eff = s.normalizeEffective(st, eff)
		if len(budgets.Groups) > 0 {
			for id, path := range eff.Groups {
				if path == "" || path == "pending" {
					continue
				}
				if gs, exists := budgets.Groups[id]; exists {
					gs.Applied = path
					budgets.Groups[id] = gs
				}
			}
		} else {
			budgets.LastAppliedYouTube, budgets.LastAppliedDiscord = eff.YouTubeViaVPN, eff.DiscordViaVPN
		}
	}
	in := krouting.Input{
		Settings: krouting.Settings{
			Mode:              settings.Mode,
			YouTubeViaVPN:     settings.YouTubeViaVPN,
			DiscordVia:        settings.DiscordVia,
			StreamFallback:    settings.StreamFallback,
			ZapretUserOff:     settings.ZapretUserOff,
			TelegramMode:      settings.TelegramMode,
			RouteAuditMinutes: settings.RouteAuditMinutes,
			TgwsManualOff:     settings.TgwsManualOff,
			TunEnabled:        settings.TunEnabled, TunSplit: settings.TunSplit(),
		},
		Services:  s.servicesForPlan(),
		Health:    s.healthEvidence(now),
		Overrides: s.loadLayers(),
		Broken:    s.brokenServices(),
		Trial:     krouting.Trial{Active: s.trialActive(), UntilMS: s.trialUntil()},
		Catalog:   settings.ServiceCatalog,
		Budgets:   budgets,
	}
	if len(b.Groups) == 0 {
		// C3: бюджет старого формата (только Last*/MismatchSinceMS)
		// переводится адаптером в GroupStates при первом такте.
		in.Budgets.Groups = krouting.MigrateLegacyGroups(in)
	}
	return in
}

// brokenServices — сломанные сервисы из отчёта здоровья (policy.
// BrokenServices): эскалация уводит их через VPN.
func (s *Server) brokenServices() []string {
	saved, err := s.healthStore().Load()
	if err != nil {
		return nil
	}
	raw, ok := saved.Data["report"].(string)
	if !ok || raw == "" {
		return nil
	}
	var report map[string]any
	if json.Unmarshal([]byte(raw), &report) != nil {
		return nil
	}
	until, _ := report["fresh_until_ms"].(float64)
	gen, tagged := report["generation"].(float64)
	if tagged && !s.currentHealthGeneration(int(gen)) || int64(until) <= s.nowFunc().UnixMilli() || report["trial"] == true {
		return nil
	}
	return policy.BrokenServices(report)
}

// serviceCatalog — эффективный каталог сервисов из текущих настроек
// (встроенный + пользовательский слой service_catalog).
func (s *Server) serviceCatalog() servicecatalog.Catalog {
	if st, err := s.store.Load(); err == nil {
		return routing.SettingsFrom(st.Data).ServiceCatalog
	}
	return servicecatalog.Builtin()
}

// servicesForPlan — механизмы: VPN из сеанса/исполнителя (running +
// verified); zapret/tgws из контроллеров, если подключены (нет адаптера —
// механизм не считается работающим).
func (s *Server) servicesForPlan() krouting.Services {
	svc := krouting.Services{}
	if ex := s.currentExecutor(); ex != nil {
		x := ex.Status()
		if x.Running && x.Path == "verified" {
			svc.VPN = true
		}
		svc.Tun = x.TUN
	}
	if dpi := s.dpiController(); dpi != nil {
		svc.Zapret = dpi.Status(context.Background()).Observed == "running"
	}
	if tgws := s.tgwsController(); tgws != nil {
		svc.Tgws = tgws.Status(context.Background()).Observed == "running"
	}
	return svc
}

// zapretRunningLegacyForPlan preserves the historical readiness used by
// policy-free legacy zapret rules and service summaries.
func (s *Server) zapretRunningLegacyForPlan() bool {
	if m, ok := s.dpiController().(*managedDPI); ok && m.installed() {
		return m.s.moduleRT.moduleRunning(m.id)
	}
	if dpi := s.dpiController(); dpi != nil {
		return dpi.Status(context.Background()).Observed == "running"
	}
	return false
}

// zapretRunningForPlan checks only the DPI mechanism, avoiding unrelated
// module readiness sockets in route-input/settings-key construction. Managed
// modules are ready for policy capabilities only in strict running state
// (degraded is treated as unavailable).
func (s *Server) zapretRunningForPlan() bool {
	if s == nil {
		return false
	}
	dpi := s.dpiController()
	if dpi == nil {
		return false
	}
	if m, managed := dpi.(*managedDPI); managed {
		if m != nil && m.s != nil && m.s.moduleStore != nil {
			if _, err := m.s.moduleStore.Get(m.id); err == nil {
				return s.moduleRunningStrict(m.id)
			}
		}
		if m != nil && m.external != nil {
			st := m.external.Status(context.Background())
			return st.Observed == "running" && !st.UserOff
		}
		return false
	}
	st := dpi.Status(context.Background())
	return st.Observed == "running" && !st.UserOff
}

// moduleRunningStrict reports only an observed running module (not degraded)
// without invoking adapter readiness probes or sockets.
func (s *Server) moduleRunningStrict(id string) bool {
	if s == nil || s.moduleRT == nil {
		return false
	}
	s.moduleRT.mu.Lock()
	defer s.moduleRT.mu.Unlock()
	st := s.moduleRT.states[id]
	return st != nil && st.observed == ModRTRunning
}

// healthEvidence — измерения youtube/discord из отчёта здоровья: путь
// пробы сохраняется (prober мерит «direct» мимо VPN и «proxy» через
// VPN); Fresh — отчёт не устарел.
func (s *Server) healthEvidence(now int64) []krouting.Evidence {
	saved, err := s.healthStore().Load()
	if err != nil {
		return nil
	}
	raw, _ := saved.Data["report"].(string)
	if raw == "" {
		return nil
	}
	type sample struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		State string `json:"state"`
		AtMS  int64  `json:"at_ms"`
	}
	var report struct {
		Trial        bool     `json:"trial"`
		Generation   *int     `json:"generation"`
		FreshUntilMS int64    `json:"fresh_until_ms"`
		Recovery     []sample `json:"recovery"`
		Items        []sample `json:"items"`
	}
	if json.Unmarshal([]byte(raw), &report) != nil {
		return nil
	}
	fresh := (report.Generation == nil || s.currentHealthGeneration(*report.Generation)) && !report.Trial && now < report.FreshUntilMS
	out := []krouting.Evidence{}
	cat := s.serviceCatalog()
	for _, it := range append(report.Items, report.Recovery...) {
		if !cat.HasEvidenceItem(it.ID) {
			continue
		}
		state := krouting.HUnknown
		switch it.State {
		case "ok":
			state = krouting.HOK
		case "warn":
			state = krouting.HWarn
		case "bad":
			state = krouting.HBad
		}
		out = append(out, krouting.Evidence{Item: it.ID, Path: it.Path, State: state, AtMS: it.AtMS, Fresh: fresh})
	}
	return out
}

// applyRoutingDecision — эффекты решения: оверрайды и жизненный цикл
// сервисов применяются в порядке списка, reconfigure — один раз на
// решение (оверрайды применяются ДО него); аудит запускается заданием.
// Событие automation.action на каждое действие (пропущенный аудит —
// без события: такт повторяется, пока задание не запущено). Пути групп
// для reconfigure берутся из GroupStates (Applied) через candidateGroups:
// группа без разрешённого перехода сохраняет применённый путь.
func (s *Server) applyRoutingDecision(st *storage.State, d *krouting.Decision, candidateGroups map[string]string) {
	b := s.loadPlanBudget()
	if eff, key, ok := s.confirmedRouting(); ok {
		b.LastYouTubeVPN, b.LastDiscordVPN, b.AppliedSettings = eff.YouTubeViaVPN, eff.DiscordViaVPN, key
	}
	b.MismatchSinceMS = d.MismatchSinceMS
	now := s.nowFunc().UnixMilli()
	layers := s.loadLayers()
	layersChanged := false
	reconfigure, reconfigureReason := false, ""
	groupChangesOnly := true
	for _, a := range d.Actions {
		ok := false
		switch a.Kind {
		case krouting.ActEnableOverrides:
			source := routing.Source(a.Source)
			layers = routing.EnableServiceProxy(layers, a.Target, source, routing.ServiceDomains(a.Target), now)
			layersChanged = true
			if source == routing.SourceEscalation {
				b.EscalationAttempts++
				b.EscalationFailed = appendUnique(b.EscalationFailed, a.Target)
				b.LastEscalationAtMS = now
			}
			ok = true
		case krouting.ActRemoveOverrides:
			source := routing.Source(a.Source)
			layers = routing.RemoveBySource(layers, source)
			layersChanged = true
			if source == routing.SourceEscalation {
				b.EscalationAttempts = 0
				b.EscalationFailed = nil
				b.LastEscalationAtMS = 0
			}
			ok = true
		case krouting.ActServiceStart, krouting.ActServiceStop, krouting.ActServiceRestart:
			if a.Reason == "zapret_heal" {
				dpi := s.dpiController()
				if dpi == nil {
					continue
				}
				if m, ok := dpi.(*managedDPI); ok && !m.installed() {
					continue
				}
			}
			ok = s.routingServiceAction(a)
			if a.Reason == "zapret_heal" {
				b.LastZapretHealMS = now
			}
			if a.Reason == "tgws_heal" {
				b.LastTgwsHealMS = now
			}
		case krouting.ActAuditRoutes:
			settings := routing.SettingsFrom(st.Data)
			if settings.TunFull() || settings.Mode == "all" || normalizeSessionState(connStatus(st)) != SessionRunning ||
				!s.servicesForPlan().VPN || !s.startScheduledAudit(now, "") {
				continue // аудит уже запущен: событие не дублируем
			}
			ok = true
		case krouting.ActReconfigureXray:
			if a.Group == "" {
				groupChangesOnly = false
			}
			if !reconfigure {
				reconfigure, reconfigureReason = true, a.Reason
			}
		case krouting.ActTunStart, krouting.ActTunStop:
			groupChangesOnly = false
			// TUN применяется через reconfigure: исполнитель
			// перезапускается с FullTunnel из настроек (P1.4).
			if !reconfigure {
				reconfigure, reconfigureReason = true, a.Reason
			}
		}
		if a.Kind == krouting.ActReconfigureXray {
			continue
		}
		s.bus.Publish("automation.action", map[string]any{
			"action": string(a.Kind), "target": a.Target, "source": a.Source,
			"reason": a.Reason, "group": a.Group, "ok": ok,
		})
	}
	if layersChanged {
		s.saveLayers(layers)
	}
	// Never tear down a live TUN just because a failed health probe changed
	// the service catalogue. A replacement cannot pass its startup probe
	// during this outage. A settings change still takes precedence.
	if reconfigure && b.AppliedSettings != "" && b.AppliedSettings == s.routingSettingsKey(st) {
		if ex := s.currentExecutor(); ex != nil {
			x := ex.Status()
			settings := routing.SettingsFrom(st.Data)
			if groupChangesOnly && x.Running && x.TUN && settings.TunEnabled && (settings.Mode == "all" || settings.TunFull()) {
				// Group fallback cannot alter the all-proxy data path.
				// Capture and explicit settings changes use a new fingerprint.
				reconfigure = false
			}
			if reconfigure && x.Running && x.TUN && x.Path != "verified" && settings.TunEnabled {
				b.LastReason = "waiting_for_tunnel_health"
				s.savePlanBudget(b)
				return
			}
		}
	}
	if reconfigure {
		cat := routing.SettingsFrom(st.Data).ServiceCatalog
		candidate := EffectiveRouting{Groups: candidateGroups}
		candidate.YouTubeViaVPN, candidate.DiscordViaVPN = legacyStreamFlags(cat, candidateGroups)
		ok := s.routingReconfigure(st, candidate, &b, now)
		s.bus.Publish("automation.action", map[string]any{
			"action": string(krouting.ActReconfigureXray), "target": "xray", "source": "",
			"reason": reconfigureReason, "detail": b.LastReason, "ok": ok,
		})
	}
	b.Groups = cloneGroupStates(d.GroupStates)
	b.GroupsVersion = routingGroupsVersion
	s.savePlanBudget(b)
}

// appendUnique — дописать значение, если его ещё нет.
func appendUnique(list []string, value string) []string {
	for _, x := range list {
		if x == value {
			return list
		}
	}
	return append(list, value)
}

// routingReconfigure — пересборка движка через connection.restart; при
// отказе — причина restart_failed и пауза; при успехе — применённые
// пути групп (кандидат), пауза и подтверждение effective.
func (s *Server) routingReconfigure(st *storage.State, candidate EffectiveRouting, b *routingPlanBudget, now int64) bool {
	if normalizeSessionState(connStatus(st)) != SessionRunning {
		b.LastReason = "session_not_running"
		return false
	}
	if now < b.NextAllowedMS {
		b.LastReason = "cooldown"
		return false
	}
	// A missing TUN after a child crash is not a user request to enable
	// capture. Only explicit recovery may start a dead session.
	if ex := s.currentExecutor(); ex != nil {
		if x := ex.Status(); !x.Running && x.Engine != "" {
			b.LastReason = "executor_unavailable"
			return false
		}
	}
	id := fmt.Sprintf("routing-%d-%d-%d", st.Revision, connGeneration(st), now)
	rev := json.Number(strconv.Itoa(st.Revision))
	params := map[string]any{"operation_id": id, "expected_config_rev": rev}
	var perr *protocol.Error
	if s.routingRestartFn != nil {
		_, perr = s.routingRestartFn(params)
	} else {
		_, perr = s.restartWithRouting(params, &candidate)
	}
	if perr != nil {
		b.LastReason = "restart_failed"
		b.NextAllowedMS = now + routingRestartBackoffMS
		return false
	}
	b.LastYouTubeVPN, b.LastDiscordVPN = candidate.YouTubeViaVPN, candidate.DiscordViaVPN
	b.AppliedSettings = s.routingSettingsKey(st)
	if s.routingRestartFn != nil {
		s.recordRouting(candidate, b.AppliedSettings)
	}
	b.LastChangeMS = now
	b.NextAllowedMS = now + routingRestartBackoffMS
	b.LastAction = string(krouting.ActReconfigureXray)
	b.LastReason = "applied"
	return true
}

// routingServiceAction — действие жизненного цикла сервиса: zapret —
// через DPIController (P1.2.1), tgws — через TgwsController (P1.3 heal);
// адаптер не подключён — отказ.
func (s *Server) routingServiceAction(a krouting.Action) bool {
	ctx := context.Background()
	if a.Target == "zapret" {
		if _, managed := s.dpiController().(*managedDPI); managed {
			if s.trialActive() {
				return false
			}
			if a.Kind == krouting.ActServiceStart {
				fields, _ := s.moduleRT.settings.Get("zapret2")
				if fields["launch_policy"] != "on" {
					return false
				}
			}
		}
	}
	var err error
	if a.Target == "tgws" {
		if _, managed := s.tgwsController().(*managedTG); managed && a.Kind != krouting.ActServiceStop {
			st, err := s.store.Load()
			if err != nil || normalizeSessionState(connStatus(st)) != SessionRunning {
				return false
			}
		}
		tgws := s.tgwsController()
		if tgws == nil {
			return false
		}
		switch a.Kind {
		case krouting.ActServiceStart:
			err = tgws.Start(ctx)
		case krouting.ActServiceStop:
			err = tgws.Stop(ctx)
		case krouting.ActServiceRestart:
			err = tgws.Restart(ctx)
		}
		return err == nil
	}
	dpi := s.dpiController()
	if dpi == nil {
		return false
	}
	switch a.Kind {
	case krouting.ActServiceStart:
		err = dpi.Start(ctx)
	case krouting.ActServiceStop:
		err = dpi.Stop(ctx)
	case krouting.ActServiceRestart:
		err = dpi.Restart(ctx)
	}
	return err == nil
}

// startScheduledAudit — плановый запуск аудита (P1.3 heal): задание
// класса "routes" (лимит 1), флаг auditPending — не более одного
// активного аудита; операция в журнале.
func (s *Server) startScheduledAudit(now int64, profile string) bool {
	s.healthMu.Lock()
	if s.auditPending {
		s.healthMu.Unlock()
		return false
	}
	s.auditPending = true
	s.healthMu.Unlock()
	id := fmt.Sprintf("routing-audit-%d", now)
	if profile != "" {
		id = "profile-" + id
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	entry := map[string]any{"operation_id": id, "method": "routes.audit", "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("routes",
		func() error { return s.journal.Append(entry) },
		func(ctx context.Context, j *jobs.Job) error {
			defer s.setAuditPending(false)
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				select {
				case <-s.stopCh:
					cancel()
				case <-ctx.Done():
				}
			}()
			result, rerr := s.runRoutesAudit(ctx, id, false, false)
			if rerr != nil {
				return rerr
			}
			if profile != "" && result["reason"] == nil && !s.stopping() {
				_, _ = s.routingStore().Save(func(st *storage.State) { st.Data["profile_audit"] = profile })
			}
			j.SetResult(result)
			return nil
		})
	if serr != nil {
		s.setAuditPending(false)
		return false
	}
	entry["status"] = "completed"
	entry["result"] = map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	_ = s.journal.Append(entry)
	return true
}

func (s *Server) setAuditPending(v bool) {
	s.healthMu.Lock()
	s.auditPending = v
	s.healthMu.Unlock()
}

// loadPlanBudget/savePlanBudget — бюджеты в routing-хранилище.
func (s *Server) loadPlanBudget() routingPlanBudget {
	saved, err := s.routingStore().Load()
	if err != nil {
		return routingPlanBudget{}
	}
	raw, ok := saved.Data["plan"].(string)
	if !ok || raw == "" {
		return routingPlanBudget{}
	}
	var b routingPlanBudget
	if json.Unmarshal([]byte(raw), &b) != nil {
		return routingPlanBudget{}
	}
	return b
}

func (s *Server) savePlanBudget(b routingPlanBudget) {
	raw, err := json.Marshal(b)
	if err != nil {
		return
	}
	db := s.routingStore()
	saved, err := db.Load()
	if err != nil {
		return
	}
	if saved.Data["plan"] == string(raw) {
		return
	}
	_, _ = db.Save(func(st *storage.State) { st.Data["plan"] = string(raw) })
}
