package daemon

import (
	"context"
	"strconv"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// handleRoutingState — снимок желаемого и наблюдаемого состояния
// маршрутизации (P0.2.3). Форма P0: без групп и автоматики (появятся
// в P0.6); наблюдаемые значения — из портов, когда они подключены
// (P0.4+), иначе "unavailable"/"unknown" (unknown != ok).
func (s *Server) handleRoutingState(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	snapshot := s.routingSnapshot(st)
	snapshot["event_seq"] = s.bus.LatestSeq()
	return snapshot, nil
}

// routingSnapshot — форма снимка (P0): mode из настроек, desired по
// vpn из статуса сеанса, system_proxy.desired из xray_system_proxy;
// группы/автоматика — пустые/«unknown» до P0.6.
func (s *Server) routingSnapshot(st *storage.State) map[string]any {
	settings := s.plannerSettings(st.Data)
	vpnDesired := "stopped"
	if normalizeSessionState(connStatus(st)) == SessionRunning {
		vpnDesired = "up"
	}
	systemProxy := map[string]any{
		"desired":  settings.SystemProxy,
		"observed": "unknown",
	}
	// Причина подавления повторов (Foreign/Denied, P0.4.3) видна клиенту.
	if reason := s.sysproxyBlockReasonText(); reason != "" {
		systemProxy["reason"] = reason
	}
	// TUN (P1.4): desired — настройка, observed — статус исполнителя.
	tunObserved := "unavailable"
	if ex := s.currentExecutor(); ex != nil {
		tunObserved = "off"
		if ex.Status().TUN {
			tunObserved = "on"
		}
	}
	layers := s.loadLayers()
	var resolved []config.ProfileRoute
	if selection, serr := routing.ResolveProfiles(st.Data); serr == nil {
		if userRoutes, uerr := s.routingUserRoutes(st, layers); uerr == nil {
			resolved, _, _ = s.resolveProfileRoutes(st, settings, selection, layers, userRoutes)
		}
	}
	paths := map[string]any{}
	games := map[string]any{}
	for _, entry := range resolved {
		entryPath := entry.Path
		if entryPath == "proxy" && (entry.RequiresVPN || entry.FallbackDirect) && s.outboundIsDirect(entry.Server) {
			switch {
			case entry.RequiresVPN:
				entryPath = "block"
			case entry.FallbackDirect:
				entryPath = "direct"
			}
		}
		if entry.Process != "" {
			if _, exists := games[entry.Process]; !exists {
				games[entry.Process] = entryPath
			}
		} else if entry.GamePort != 0 {
			key := strconv.Itoa(entry.GamePort)
			if _, exists := games[key]; !exists {
				games[key] = entryPath
			}
		} else {
			if _, exists := paths[entry.Target]; !exists {
				paths[entry.Target] = entryPath
			}
		}
	}
	eff := s.effectiveRouting(st)
	userCount := len(settings.UserRoutes)
	for domain := range layers.User {
		if _, ok := settings.UserRoutes[domain]; !ok {
			userCount++
		}
	}
	suppressed := 0
	if settings.TunFull() {
		for _, v := range settings.UserRoutes {
			if v == "direct" {
				suppressed++
			}
		}
	}
	reach, _ := s.handleReachabilityStatus(nil)
	return map[string]any{"reachability": reach,
		"routing_active":        settings.Selection.ID,
		"profile_routes":        paths,
		"game_routes":           games,
		"profile_pending":       settings.Selection.ID != "" && s.loadPlanBudget().AppliedSettings != s.routingSettingsKey(st),
		"tun_suppressed_direct": suppressed,
		"effective":             map[string]any{"youtube_via_vpn": eff.YouTubeViaVPN, "discord_via_vpn": eff.DiscordViaVPN},
		"mode":                  settings.Mode,
		"tun": map[string]any{
			"desired":  settings.TunEnabled,
			"observed": tunObserved,
		},
		"system_proxy": systemProxy,
		"services":     s.servicesSnapshot(vpnDesired, zapretDesired(settings), tgwsDesired(settings), drouteDesired(settings)),
		"groups":       s.groupsSnapshot(),
		"overrides": map[string]any{
			"user":       userCount,
			"audit":      len(layers.Audit),
			"escalation": len(layers.Escalation),
			"zapret_off": len(layers.ZapretOff),
		},
		"automation":     s.automationSnapshot(st),
		"profile_policy": settings.Selection.PolicyView(),
		"pool":           s.poolStateSnapshot(),
	}
}

// groupsSnapshot — группы эффективного каталога из последнего решения
// планировщика (P0.6); до первого такта — "unknown" (unknown != ok).
func (s *Server) groupsSnapshot() map[string]any {
	groups := map[string]any{}
	for _, g := range s.serviceCatalog().PlannedGroups() {
		groups[g.ID] = "unknown"
	}
	if d, ok := s.routingAdvisorLast(); ok {
		for id := range groups {
			if v, ok := d.Groups[id]; ok {
				groups[id] = v
			}
		}
	}
	return groups
}

// automationSnapshot — состояние автоматики: последнее действие и его
// время из бюджетов планировщика (routing-хранилище) и эффективная
// политика из настроек automation (preset, custom, effective).
func (s *Server) automationSnapshot(st *storage.State) map[string]any {
	b := s.loadPlanBudget()
	state := "idle"
	if b.LastAction != "" {
		state = "active"
	}
	autoSettings := automation.FromLegacy(st.Data)
	return map[string]any{
		"state":              state,
		"last_action":        b.LastAction,
		"next_allowed_at_ms": b.NextAllowedMS,
		"last_change_ms":     b.LastChangeMS,
		"last_reason":        b.LastReason,
		"preset":             string(autoSettings.Preset),
		"custom":             autoSettings.Custom,
		"effective":          automationEffectiveView(autoSettings.Effective()),
		"budget_bytes":       automation.BudgetBytes(autoSettings.Budget),
	}
}

// zapretDesired — желание тумблера zapret (P1.2.1): выключен пользователем
// — off; TUN в P0 всегда false (P1.4).
func zapretDesired(settings routing.Settings) string {
	if settings.ZapretUserOff {
		return "off"
	}
	return "on"
}

// servicesSnapshot — сервисы: vpn из статуса сеанса; zapret/tgws — из
// контроллеров механизмов, если подключены (P0.5.3), иначе "unavailable".
func (s *Server) servicesSnapshot(vpnDesired, zapretDesired, tgwsDesired, drouteDesired string) map[string]any {
	observed := func(observed string) string {
		if observed == "" {
			return "unavailable"
		}
		return observed
	}
	services := map[string]any{
		"vpn":    map[string]any{"desired": vpnDesired, "observed": "stopped"},
		"zapret": map[string]any{"desired": zapretDesired, "observed": "unavailable"},
		"tgws":   map[string]any{"desired": tgwsDesired, "observed": "unavailable"},
		"droute": map[string]any{"desired": drouteDesired, "observed": "unavailable"},
	}
	if ex := s.currentExecutor(); ex != nil {
		status := ex.Status()
		if status.Running {
			services["vpn"] = map[string]any{"desired": vpnDesired, "observed": status.Path}
		}
	}
	if dpi := s.dpiController(); dpi != nil {
		services["zapret"] = map[string]any{"desired": zapretDesired, "observed": observed(dpi.Status(context.Background()).Observed)}
	}
	if tgws := s.tgwsController(); tgws != nil {
		status := tgws.Status(context.Background())
		services["tgws"] = map[string]any{"desired": tgwsDesired, "observed": observed(status.Observed), "endpoint": status.Endpoint}
	}
	if dr := s.drouteController(); dr != nil {
		services["droute"] = map[string]any{"desired": drouteDesired, "observed": observed(dr.Status(context.Background()).Observed)}
	}
	return services
}

// tgwsDesired — желание tg-ws-proxy (P1.5.1): режим tgws и не выключен
// вручную — on; иначе off.
func tgwsDesired(settings routing.Settings) string {
	if settings.TelegramMode == "tgws" && !settings.TgwsManualOff {
		return "on"
	}
	return "off"
}

// drouteDesired — желание Droute (P1.5.2): droute_enabled — on; иначе off.
func drouteDesired(settings routing.Settings) string {
	if settings.DRouteEnabled {
		return "on"
	}
	return "off"
}
