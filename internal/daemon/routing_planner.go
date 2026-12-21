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

// routingPlanBudget — бюджеты планировщика в routing-хранилище
// (Data["plan"], JSON). Ревизию пользовательских настроек не двигает.
type routingPlanBudget struct {
	AuditStartMS    int64  `json:"audit_start_ms"`
	AppliedSettings string `json:"applied_settings"`
	LastYouTubeVPN  bool   `json:"last_youtube_vpn"`
	LastDiscordVPN  bool   `json:"last_discord_vpn"`
	LastUserYouTube bool   `json:"last_user_youtube"`
	LastUserDiscord bool   `json:"last_user_discord"`
	MismatchSinceMS int64  `json:"mismatch_since_ms"`
	NextAllowedMS   int64  `json:"next_allowed_ms"`
	LastChangeMS    int64  `json:"last_change_ms"`
	LastAction      string `json:"last_action"`
	LastReason      string `json:"last_reason"`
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
	keys := map[string]any{"reach_mode": settings.Reachability.Mode, "udp_idle": settings.Reachability.UDPIdleSeconds, "checks": settings.Reachability.ActiveChecks, "workers": settings.Reachability.ProbeWorkers, "budget": settings.Reachability.ProbesPerMinute}
	for _, key := range []string{"xray_routes", "routing_mode", "xray_stats_port", "routing_catalog", "routing_active", "routing_profiles", "service_catalog", "droute_socks_port", "droute_game_enabled"} {
		keys[key] = st.Data[key]
	}
	if settings.Selection.ID != "" {
		keys["resolved"] = settings.Selection.Compile(s.loadLayers(), s.servicesForPlan().Zapret && !settings.ZapretUserOff, settings.Mode == "all" || settings.TunEnabled, settings.Reachability.Mode != "off")
	}
	return operations.Fingerprint(keys)
}

// routingTickPlanner — шаг планировщика такта: вход → Plan → применить
// → сохранить бюджеты → советник. События: automation.action (на каждое
// действие), routing.changed (при изменении решения).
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
	if !in.Trial.Active && appliedKey != "" && appliedKey != wantedKey {
		d.Actions = append(d.Actions, krouting.Action{Kind: krouting.ActReconfigureXray, Target: "xray", Reason: "settings"})
	}
	// Смена пути группы каталога (demo_media/пользовательские) — повод
	// пересобрать конфигурацию движка; до первого такта без сравнения.
	if !in.Trial.Active && hadPrev {
		for _, g := range settings.ServiceCatalog.PlannedGroups() {
			if g.Class != "stream" || g.Legacy != servicecatalog.LegacyNone {
				continue
			}
			if prev.Groups[g.ID] != d.Groups[g.ID] {
				d.Actions = append(d.Actions, krouting.Action{Kind: krouting.ActReconfigureXray, Target: "xray", Reason: "catalog"})
				break
			}
		}
	}
	// Советник получает новое решение до reconfigure: сборка routing
	// input в рестарте читает пути групп из последнего решения.
	s.setRoutingAdvisor(d)
	s.applyRoutingDecision(st, d)
	// Намерение пользователя текущего такта — в бюджет (сравнение
	// «пользователь изменил намерение» на следующий такт).
	b := s.loadPlanBudget()
	if b.AppliedSettings == "" && b.LastReason != "restart_failed" {
		b.AppliedSettings = s.routingSettingsKey(st)
	}
	if in.Services.VPN && normalizeSessionState(connStatus(st)) == SessionRunning && b.AuditStartMS == 0 {
		b.AuditStartMS = in.Budgets.NowMS
	}
	// Keep pending user intent actionable across restart cooldown and failure.
	if b.LastYouTubeVPN == d.YouTubeViaVPN {
		b.LastUserYouTube = settings.YouTubeViaVPN || settings.Mode == "all" || settings.TunEnabled
	}
	if b.LastDiscordVPN == d.DiscordViaVPN {
		b.LastUserDiscord = settings.DiscordVia == "vpn" || settings.Mode == "all" || settings.TunEnabled
	}
	s.savePlanBudget(b)
	if !in.Trial.Active && in.Services.VPN && !settings.TunEnabled && settings.Mode != "all" && normalizeSessionState(connStatus(st)) == SessionRunning && len(settings.Selection.AuditTargets(settings.Reachability.Mode != "off")) > 0 && b.AppliedSettings == wantedKey {
		id := operations.Fingerprint(map[string]any{"profile": settings.Selection, "network": in.Budgets.NetworkKey})
		saved, err := s.routingStore().Load()
		if err == nil && saved.Data["profile_audit"] != id && !s.stopping() {
			s.startScheduledAudit(in.Budgets.NowMS, id)
		}
	}
	eff := s.effectiveRouting(st)
	for _, g := range settings.ServiceCatalog.PlannedGroups() {
		switch g.Legacy {
		case servicecatalog.LegacyStreamA:
			if eff.YouTubeViaVPN != d.YouTubeViaVPN {
				d.Groups[g.ID] = "pending"
				d.YouTubeViaVPN = eff.YouTubeViaVPN
			}
		case servicecatalog.LegacyStreamB:
			if eff.DiscordViaVPN != d.DiscordViaVPN {
				d.Groups[g.ID] = "pending"
				d.DiscordViaVPN = eff.DiscordViaVPN
			}
		}
	}
	s.setRoutingAdvisor(d)
	if !hadPrev || !maps.Equal(prev.Groups, d.Groups) || prev.YouTubeViaVPN != d.YouTubeViaVPN || prev.DiscordViaVPN != d.DiscordViaVPN {
		s.bus.Publish("routing.changed", map[string]any{
			"youtube_via_vpn": d.YouTubeViaVPN,
			"discord_via_vpn": d.DiscordViaVPN,
			"groups":          d.Groups,
			"reasons":         d.Reasons,
		})
	}
}

// buildKernelInput — вход планировщика: настройки из state.Data, сервисы
// из портов/сессии, здоровье из отчёта, слои оверрайдов, бюджеты из
// routing-хранилища (P1.3: Overrides/Broken/метки самолечения).
func (s *Server) buildKernelInput(st *storage.State) krouting.Input {
	settings := s.plannerSettings(st.Data)
	b := s.loadPlanBudget()
	now := s.nowFunc().UnixMilli()
	if eff, _, ok := s.confirmedRouting(); ok {
		b.LastYouTubeVPN, b.LastDiscordVPN = eff.YouTubeViaVPN, eff.DiscordViaVPN
	}
	lastAudit := s.lastAuditMS()
	if lastAudit == 0 {
		lastAudit = b.AuditStartMS
	}
	return krouting.Input{
		Settings: krouting.Settings{
			Mode:              settings.Mode,
			YouTubeViaVPN:     settings.YouTubeViaVPN,
			DiscordVia:        settings.DiscordVia,
			StreamFallback:    settings.StreamFallback,
			ZapretUserOff:     settings.ZapretUserOff,
			TelegramMode:      settings.TelegramMode,
			RouteAuditMinutes: settings.RouteAuditMinutes,
			TgwsManualOff:     settings.TgwsManualOff,
			TunEnabled:        settings.TunEnabled,
		},
		Services:  s.servicesForPlan(),
		Health:    s.healthEvidence(now),
		Overrides: s.loadLayers(),
		Broken:    s.brokenServices(),
		Trial:     krouting.Trial{Active: s.trialActive(), UntilMS: s.trialUntil()},
		Catalog:   settings.ServiceCatalog,
		Budgets: krouting.Budgets{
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
		},
	}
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
	if int64(until) <= s.nowFunc().UnixMilli() || report["trial"] == true {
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
		FreshUntilMS int64    `json:"fresh_until_ms"`
		Recovery     []sample `json:"recovery"`
		Items        []sample `json:"items"`
	}
	if json.Unmarshal([]byte(raw), &report) != nil {
		return nil
	}
	fresh := !report.Trial && now < report.FreshUntilMS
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
// без события: такт повторяется, пока задание не запущено).
func (s *Server) applyRoutingDecision(st *storage.State, d krouting.Decision) {
	b := s.loadPlanBudget()
	if eff, key, ok := s.confirmedRouting(); ok {
		b.LastYouTubeVPN, b.LastDiscordVPN, b.AppliedSettings = eff.YouTubeViaVPN, eff.DiscordViaVPN, key
	}
	b.MismatchSinceMS = d.MismatchSinceMS
	now := s.nowFunc().UnixMilli()
	layers := s.loadLayers()
	layersChanged := false
	reconfigure, reconfigureReason := false, ""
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
			ok = s.routingServiceAction(a)
			if a.Reason == "zapret_heal" {
				b.LastZapretHealMS = now
			}
			if a.Reason == "tgws_heal" {
				b.LastTgwsHealMS = now
			}
		case krouting.ActAuditRoutes:
			settings := routing.SettingsFrom(st.Data)
			if settings.TunEnabled || settings.Mode == "all" || normalizeSessionState(connStatus(st)) != SessionRunning ||
				!s.servicesForPlan().VPN || !s.startScheduledAudit(now, "") {
				continue // аудит уже запущен: событие не дублируем
			}
			ok = true
		case krouting.ActReconfigureXray:
			if !reconfigure {
				reconfigure, reconfigureReason = true, a.Reason
			}
		case krouting.ActTunStart, krouting.ActTunStop:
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
			"reason": a.Reason, "ok": ok,
		})
	}
	if layersChanged {
		s.saveLayers(layers)
	}
	if reconfigure {
		if d.MismatchSinceMS != 0 {
			// A separate reconfiguration must not bypass stream grace.
			d.YouTubeViaVPN = b.LastYouTubeVPN
			d.DiscordViaVPN = b.LastDiscordVPN
		}
		ok := s.routingReconfigure(st, d, &b, now)
		s.bus.Publish("automation.action", map[string]any{
			"action": string(krouting.ActReconfigureXray), "target": "xray", "source": "",
			"reason": reconfigureReason, "ok": ok,
		})
	}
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

// routingReconfigure — пересборка Xray через connection.restart; при
// отказе — причина restart_failed и пауза; при успехе — применённые
// флаги и пауза.
func (s *Server) routingReconfigure(st *storage.State, d krouting.Decision, b *routingPlanBudget, now int64) bool {
	if normalizeSessionState(connStatus(st)) != SessionRunning || now < b.NextAllowedMS {
		return false
	}
	id := fmt.Sprintf("routing-%d-%d-%d", st.Revision, connGeneration(st), now)
	rev := json.Number(strconv.Itoa(st.Revision))
	params := map[string]any{"operation_id": id, "expected_config_rev": rev}
	candidate := EffectiveRouting{YouTubeViaVPN: d.YouTubeViaVPN, DiscordViaVPN: d.DiscordViaVPN}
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
	b.LastYouTubeVPN, b.LastDiscordVPN = d.YouTubeViaVPN, d.DiscordViaVPN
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
