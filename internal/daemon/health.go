package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/policy"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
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
				AtMS int64 `json:"at_ms"`
			}
			if json.Unmarshal([]byte(raw), &rep) == nil {
				if s.nowFunc().UnixMilli() < rep.AtMS+s.healthCycleMS(st) {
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

// runHealthCycle — цикл проб (P0.5.3): сетевые пункты — через порт проб;
// сервисные (zapret/tgwsproxy/tun) — из контроллеров механизмов; отчёт
// сохраняется в health-хранилище; публикуется health.updated.
func (s *Server) runHealthCycle(ctx context.Context, items []map[string]any) {
	prober := s.healthProberPort()
	if prober == nil {
		return
	}
	env := s.healthEnv()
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
	outItems := []map[string]any{}
	for _, r := range prober.Run(ctx, env, proberItems) {
		outItems = append(outItems, map[string]any{
			"id": r.ID, "path": r.Path, "state": r.State, "detail": r.Detail,
			"ms": r.MS, "at_ms": r.AtMS,
		})
	}
	// Проверяем восстановление основного пути отдельно от состояния VPN.
	// Не посылаем прямые пробы при явном выборе VPN.
	var recovery []map[string]any
	if st, err := s.store.Load(); err == nil && env.ProxyAddr != "" && !trial {
		settings := routing.SettingsFrom(st.Data)
		if settings.StreamFallback && !settings.TunEnabled && settings.Mode != "all" && !settings.ZapretUserOff {
			cat := settings.ServiceCatalog
			decision, hasDecision := s.routingAdvisorLast()
			var retry []string
			for _, id := range proberItems {
				g, ok := cat.Group(id)
				if !ok || g.Class != "stream" {
					continue
				}
				var viaProxy bool
				if hasDecision {
					path := decision.Groups[g.ID]
					reason := decision.Reasons[g.ID]
					viaProxy = (path == "vpn" || path == "proxy" || path == "xray") &&
						reason != "user" && reason != "mode_all"
				} else if g.Legacy == servicecatalog.LegacyStreamA {
					viaProxy = env.YouTubeViaProxy && !settings.YouTubeViaVPN
				} else if g.Legacy == servicecatalog.LegacyStreamB {
					viaProxy = env.DiscordViaProxy && settings.DiscordVia != "vpn"
				} else {
					path := ""
					if len(g.OrderedPaths) > 0 {
						path = g.OrderedPaths[0]
					}
					viaProxy = path == "vpn" || path == "proxy" || path == "xray"
				}
				if !viaProxy {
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
				direct := env
				direct.YouTubeViaProxy, direct.DiscordViaProxy = false, false
				for _, r := range prober.Run(ctx, direct, retry) {
					if r.Path == "direct" {
						recovery = append(recovery, map[string]any{"id": r.ID, "path": r.Path, "state": r.State, "at_ms": r.AtMS})
					}
				}
			}
		}
	}
	for _, probe := range serviceItems {
		outItems = append(outItems, s.healthServiceItem(ctx, probe))
	}
	if ctx.Err() != nil || s.stopping() {
		return
	}
	now := s.nowFunc()
	st, _ := s.store.Load()
	verdict := policy.Verdict(outItems)
	level := policy.Level(outItems, policy.HealthCriticalBuiltins)
	report := map[string]any{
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
		"verdict": verdict, "level": level, "at_ms": now.UnixMilli(),
	})
}

// healthEnv — окружение проб: адрес локального прокси (если сеанс running
// и путь verified; иначе пусто — VPN-проба вернёт bad) и эффективные флаги
// маршрутизации из последнего решения планировщика (P0.6).
func (s *Server) healthEnv() HealthEnv {
	env := HealthEnv{TelegramViaProxy: true}
	st, err := s.store.Load()
	if err != nil {
		return env
	}
	eff := s.effectiveRouting(st)
	env.YouTubeViaProxy = eff.YouTubeViaVPN || initialRouting(st).YouTubeViaVPN
	env.DiscordViaProxy = eff.DiscordViaVPN || initialRouting(st).DiscordViaVPN
	settings := routing.SettingsFrom(st.Data)
	decision, hasDecision := s.routingAdvisorLast()
	for _, g := range settings.ServiceCatalog.PlannedGroups() {
		if g.Class != "stream" {
			continue
		}
		forced := false
		for _, domain := range settings.ServiceCatalog.Domains(g.ID) {
			if settings.UserRoutes[domain] == "proxy" {
				forced = true
			}
		}
		viaProxy := forced
		if hasDecision {
			path := decision.Groups[g.ID]
			if path == "vpn" || path == "proxy" || path == "xray" {
				viaProxy = true
			}
		}
		if !viaProxy {
			continue
		}
		// Старые поля HealthEnv — адаптер совместимости для проб youtube/discord.
		switch g.Legacy {
		case servicecatalog.LegacyStreamA:
			env.YouTubeViaProxy = true
		case servicecatalog.LegacyStreamB:
			env.DiscordViaProxy = true
		}
	}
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
	switch probe {
	case "zapret":
		dpi := s.dpiController()
		if dpi == nil {
			return item("bad", "адаптер не подключён")
		}
		if st := dpi.Status(ctx); st.Observed == "running" {
			return item("ok", "running")
		}
		return item("bad", "off")
	case "tgwsproxy":
		tgws := s.tgwsController()
		if tgws == nil {
			return item("bad", "адаптер не подключён")
		}
		if st := tgws.Status(ctx); st.Observed == "running" {
			return item("ok", "running")
		}
		return item("bad", "off")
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
		fresh = s.nowFunc().UnixMilli() < int64(until)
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
