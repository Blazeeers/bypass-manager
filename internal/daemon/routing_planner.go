package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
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
}

// routingAdvisorState — последнее решение планировщика (поток: такт
// пишет, IPC-обработчики читают).
type routingAdvisorState struct {
	mu   sync.Mutex
	last krouting.Decision
	set  bool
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

// routingTickPlanner — шаг планировщика такта: вход → Plan → применить
// → сохранить бюджеты → советник. События: automation.action (на каждое
// действие), routing.changed (при изменении решения).
func (s *Server) routingTickPlanner(st *storage.State) {
	settings := routing.SettingsFrom(st.Data)
	in := s.buildKernelInput(st)
	prev, hadPrev := s.routingAdvisorLast()
	d := krouting.Plan(in)
	s.applyRoutingDecision(st, d)
	// Намерение пользователя текущего такта — в бюджет (сравнение
	// «пользователь изменил намерение» на следующий такт).
	b := s.loadPlanBudget()
	b.LastUserYouTube = settings.YouTubeViaVPN || settings.Mode == "all"
	b.LastUserDiscord = settings.DiscordVia == "vpn" || settings.Mode == "all"
	s.savePlanBudget(b)
	if !hadPrev || prev.YouTubeViaVPN != d.YouTubeViaVPN || prev.DiscordViaVPN != d.DiscordViaVPN {
		s.bus.Publish("routing.changed", map[string]any{
			"youtube_via_vpn": d.YouTubeViaVPN,
			"discord_via_vpn": d.DiscordViaVPN,
			"groups":          d.Groups,
			"reasons":         d.Reasons,
		})
	}
	s.setRoutingAdvisor(d)
}

// buildKernelInput — вход планировщика: настройки из state.Data, сервисы
// из портов/сессии, здоровье из отчёта, бюджеты из routing-хранилища.
// Trial пока неактивен (P1.2); TelegramMode в настройках P0 нет.
func (s *Server) buildKernelInput(st *storage.State) krouting.Input {
	settings := routing.SettingsFrom(st.Data)
	b := s.loadPlanBudget()
	now := s.nowFunc().UnixMilli()
	return krouting.Input{
		Settings: krouting.Settings{
			Mode:           settings.Mode,
			YouTubeViaVPN:  settings.YouTubeViaVPN,
			DiscordVia:     settings.DiscordVia,
			StreamFallback: settings.StreamFallback,
			ZapretUserOff:  settings.ZapretUserOff,
		},
		Services: s.servicesForPlan(),
		Health:   s.healthEvidence(now),
		Trial:    krouting.Trial{Active: s.trialActive(), UntilMS: s.trialUntil()},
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
		},
	}
}

// servicesForPlan — механизмы: VPN из сеанса/исполнителя (running +
// verified); zapret/tgws из контроллеров, если подключены (нет адаптера —
// механизм не считается работающим).
func (s *Server) servicesForPlan() krouting.Services {
	svc := krouting.Services{}
	if ex := s.currentExecutor(); ex != nil {
		if x := ex.Status(); x.Running && x.Path == "verified" {
			svc.VPN = true
		}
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
	var report struct {
		FreshUntilMS int64 `json:"fresh_until_ms"`
		Items        []struct {
			ID    string `json:"id"`
			Path  string `json:"path"`
			State string `json:"state"`
			AtMS  int64  `json:"at_ms"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(raw), &report) != nil {
		return nil
	}
	fresh := now < report.FreshUntilMS
	out := []krouting.Evidence{}
	for _, it := range report.Items {
		if it.ID != "youtube" && it.ID != "discord" {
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

// applyRoutingDecision — эффекты решения: reconfigure Xray (с паузой
// NextAllowedMS), событие automation.action на каждое действие.
func (s *Server) applyRoutingDecision(st *storage.State, d krouting.Decision) {
	b := s.loadPlanBudget()
	b.MismatchSinceMS = d.MismatchSinceMS
	now := s.nowFunc().UnixMilli()
	for _, a := range d.Actions {
		ok := false
		switch a.Kind {
		case krouting.ActReconfigureXray:
			ok = s.routingReconfigure(st, d, &b, now)
		case krouting.ActServiceStart, krouting.ActServiceStop, krouting.ActServiceRestart:
			ok = s.routingServiceAction(a.Kind)
		}
		s.bus.Publish("automation.action", map[string]any{
			"action": string(a.Kind), "target": a.Target, "source": a.Source,
			"reason": a.Reason, "ok": ok,
		})
	}
	s.savePlanBudget(b)
}

// routingReconfigure — пересборка Xray через connection.restart; при
// отказе — причина restart_failed и пауза; при успехе — применённые
// флаги и пауза.
func (s *Server) routingReconfigure(st *storage.State, d krouting.Decision, b *routingPlanBudget, now int64) bool {
	if now < b.NextAllowedMS {
		return false
	}
	id := fmt.Sprintf("routing-%d-%d-%d", st.Revision, connGeneration(st), now)
	rev := json.Number(strconv.Itoa(st.Revision))
	if _, perr := s.restartSession(map[string]any{"operation_id": id, "expected_config_rev": rev}); perr != nil {
		b.LastReason = "restart_failed"
		b.NextAllowedMS = now + routingRestartBackoffMS
		return false
	}
	b.LastYouTubeVPN, b.LastDiscordVPN = d.YouTubeViaVPN, d.DiscordViaVPN
	b.LastChangeMS = now
	b.NextAllowedMS = now + routingRestartBackoffMS
	b.LastAction = string(krouting.ActReconfigureXray)
	b.LastReason = "applied"
	return true
}

// routingServiceAction — действие жизненного цикла zapret через порт
// DPIController (P1.2.1); адаптер не подключён — отказ.
func (s *Server) routingServiceAction(kind krouting.ActionKind) bool {
	dpi := s.dpiController()
	if dpi == nil {
		return false
	}
	ctx := context.Background()
	var err error
	switch kind {
	case krouting.ActServiceStart:
		err = dpi.Start(ctx)
	case krouting.ActServiceStop:
		err = dpi.Stop(ctx)
	case krouting.ActServiceRestart:
		err = dpi.Restart(ctx)
	}
	return err == nil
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
