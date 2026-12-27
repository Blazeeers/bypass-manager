package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/probe"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// zapret.sweep/set_strategy/restart + trial-маркер (P1.2.3). Sweep —
// долгая операция (рвёт трафик): в тестах только фейки; живой запуск —
// только по явному разрешению пользователя.

const (
	sweepTrialTTL     = 10 * time.Minute
	sweepProbeTimeout = 20 * time.Second
)

// sweepWait — пауза после LaunchTrial перед замером (шов тестов).
var sweepWait = 3500 * time.Millisecond

// sweepBaselineURL is the direct control target for zapret.sweep.
var sweepBaselineURL = "https://ya.ru/"

func sweepBaselineHost() string {
	u, err := url.Parse(sweepBaselineURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

// StreamProbe — пробы YouTube/Discord и контрольная цель для sweep
// (шов тестов; по умолчанию — internal/probe).
type StreamProbe interface {
	Baseline(ctx context.Context) (ok bool, ms int)
	YouTube(ctx context.Context, viaProxy bool) (state string, ms int)
	Discord(ctx context.Context, viaProxy bool) (state string, ms int)
}

type defaultStreamProbe struct {
	allowHost func(string, bool) bool
	allowAddr func(string, string, bool) bool
}

func (p defaultStreamProbe) withHostAllowed(fn func(string, bool) bool) StreamProbe {
	p.allowHost = fn
	return p
}

func (p defaultStreamProbe) withPolicy(allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) StreamProbe {
	p.allowHost = allowHost
	p.allowAddr = allowAddr
	return p
}

func (p defaultStreamProbe) Baseline(ctx context.Context) (bool, int) {
	start := time.Now()
	if p.allowHost != nil && !p.allowHost(sweepBaselineHost(), false) {
		return false, int(time.Since(start).Milliseconds())
	}
	client := probe.HTTPClient("", sweepProbeTimeout)
	if p.allowHost != nil || p.allowAddr != nil {
		client = probe.HTTPClientWithPolicy("", sweepProbeTimeout, false, p.allowHost, p.allowAddr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sweepBaselineURL, nil)
	if err != nil {
		return false, 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, int(time.Since(start).Milliseconds())
	}
	defer resp.Body.Close()
	return resp.StatusCode < 600, int(time.Since(start).Milliseconds())
}

func (p defaultStreamProbe) YouTube(ctx context.Context, viaProxy bool) (string, int) {
	var r probe.Result
	if p.allowAddr != nil {
		r = probe.CheckYouTubeWithPolicy(ctx, "", viaProxy, sweepProbeTimeout, p.allowHost, p.allowAddr)
	} else if p.allowHost != nil {
		r = probe.CheckYouTubeWithHostPolicy(ctx, "", viaProxy, sweepProbeTimeout, p.allowHost)
	} else {
		r = probe.CheckYouTube(ctx, "", viaProxy, sweepProbeTimeout)
	}
	return r.State, r.MS
}

func (p defaultStreamProbe) Discord(ctx context.Context, viaProxy bool) (string, int) {
	var r probe.Result
	if p.allowAddr != nil {
		r = probe.CheckDiscordWithPolicy(ctx, "", viaProxy, sweepProbeTimeout, p.allowHost, p.allowAddr)
	} else if p.allowHost != nil {
		r = probe.CheckDiscordWithHostPolicy(ctx, "", viaProxy, sweepProbeTimeout, p.allowHost)
	} else {
		r = probe.CheckDiscord(ctx, "", viaProxy, sweepProbeTimeout)
	}
	return r.State, r.MS
}

func (s *Server) SetStreamProbe(p StreamProbe) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.streamProbe = p
}

func (s *Server) streamProbePort() StreamProbe {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.streamProbe != nil {
		return s.streamProbe
	}
	return defaultStreamProbe{}
}

// ---- trial-маркер (routing-хранилище) ----

func (s *Server) saveTrial(untilMS int64) {
	raw, _ := json.Marshal(map[string]int64{"until_ms": untilMS})
	_, _ = s.routingStore().Save(func(st *storage.State) { st.Data["trial"] = string(raw) })
}

func (s *Server) clearTrial() {
	_, _ = s.routingStore().Save(func(st *storage.State) { delete(st.Data, "trial") })
}

func (s *Server) trialUntil() int64 {
	saved, err := s.routingStore().Load()
	if err != nil {
		return 0
	}
	raw, ok := saved.Data["trial"].(string)
	if !ok || raw == "" {
		return 0
	}
	var marker struct {
		UntilMS int64 `json:"until_ms"`
	}
	if json.Unmarshal([]byte(raw), &marker) != nil {
		return 0
	}
	return marker.UntilMS
}

func (s *Server) trialActive() bool {
	return s.nowFunc().UnixMilli() < s.trialUntil()
}

// ---- обработчики ----

// handleZapretSweep — перебор стратегий (длинное задание).
func (s *Server) handleZapretSweep(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	if s.dpiController() == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер zapret не подключён")
	}
	var bats []string
	if list, ok := params["bats"].([]any); ok {
		for _, it := range list {
			if name, ok := it.(string); ok && name != "" {
				bats = append(bats, name)
			}
		}
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "zapret.sweep", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "zapret.sweep", "digest": digest, "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("zapret", func() error { return s.journal.Append(entry) }, func(ctx context.Context, j *jobs.Job) error {
		result, rerr := s.runZapretSweep(ctx, bats, j)
		if rerr != nil {
			return rerr
		}
		j.SetResult(result)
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

// sweepCandidate — замер одной стратегии.
type sweepCandidate struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	MS   int    `json:"ms"`
}

// runZapretSweep — тело задания: trial-маркер, замер кандидатов,
// рейтинг, победитель (или восстановление прежней стратегии).
func (s *Server) runZapretSweep(ctx context.Context, bats []string, j *jobs.Job) (map[string]any, *protocol.Error) {
	dpi := s.dpiController()
	if dpi == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер zapret не подключён")
	}
	if _, serr := s.store.Load(); serr != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	directAllowed := func() bool {
		_, _, current, _, err := s.auditProbeState(ctx)
		if err != nil {
			return false
		}
		ytDirect, _ := current.permissionsMainOnly("youtube")
		dcDirect, _ := current.permissionsMainOnly("discord")
		baselineHost := sweepBaselineHost()
		return ytDirect && dcDirect && baselineHost != "" && current.routeAllowedMainOnly(baselineHost, false)
	}
	if !directAllowed() {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "zapret sweep: прямой путь запрещён политикой")
	}
	names := bats
	if len(names) == 0 {
		list, err := dpi.Strategies(ctx)
		if err != nil || len(list) == 0 {
			return nil, protocol.InternalError("стратегии недоступны")
		}
		names = list
	}
	s.saveTrial(s.nowFunc().Add(sweepTrialTTL).UnixMilli())
	defer s.clearTrial()
	previous := dpi.Status(ctx).Strategy
	candidates := make([]sweepCandidate, 0, len(names))
	probePort := s.streamProbePort()
	allowHost := func(host string, via bool) bool {
		if ctx.Err() != nil {
			return false
		}
		cur, ok := s.liveHealthProbePolicy()
		return ok && cur.routeAllowedMainOnly(host, via)
	}
	allowAddr := func(host, addr string, via bool) bool {
		if ctx.Err() != nil {
			return false
		}
		cur, ok := s.liveHealthProbePolicy()
		return ok && cur.routeAllowedResolvedMainOnly(host, addr, via)
	}
	if sp, ok := probePort.(interface {
		withPolicy(func(string, bool) bool, func(string, string, bool) bool) StreamProbe
	}); ok {
		probePort = sp.withPolicy(allowHost, allowAddr)
	} else if sp, ok := probePort.(interface {
		withHostAllowed(func(string, bool) bool) StreamProbe
	}); ok {
		probePort = sp.withHostAllowed(allowHost)
	}
	// Контрольный замер (напрямую): показывает, что проблема в zapret,
	// а не в сети целиком.
	if !directAllowed() {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "zapret sweep: прямой путь запрещён политикой")
	}
	baselineOK, baselineMS := probePort.Baseline(ctx)
	for i, name := range names {
		if ctx.Err() != nil {
			break
		}
		if !directAllowed() {
			return nil, protocol.NewError(protocol.KindFeatureUnavailable, "zapret sweep: прямой путь запрещён политикой")
		}
		cand := sweepCandidate{Name: name}
		stop, err := dpi.LaunchTrial(ctx, name)
		if err == nil {
			if sweepWait > 0 {
				select {
				case <-ctx.Done():
				case <-time.After(sweepWait):
				}
			}
			if !directAllowed() {
				stop()
				return nil, protocol.NewError(protocol.KindFeatureUnavailable, "zapret sweep: прямой путь запрещён политикой")
			}
			ytState, ytMS := probePort.YouTube(ctx, false)
			if !directAllowed() {
				stop()
				return nil, protocol.NewError(protocol.KindFeatureUnavailable, "zapret sweep: прямой путь запрещён политикой")
			}
			dcState, _ := probePort.Discord(ctx, false)
			cand.OK = ytState == "ok" && dcState == "ok"
			cand.MS = ytMS
			stop()
		}
		candidates = append(candidates, cand)
		j.ReportProgress(i+1, len(names))
		s.bus.Publish("zapret.sweep.progress", map[string]any{
			"name": name, "ok": cand.OK, "ms": cand.MS, "done": i + 1, "total": len(names),
		})
	}
	// Рейтинг: ok-кандидаты по скорости (меньше мс — лучше), затем остальные.
	ranked := make([]sweepCandidate, len(candidates))
	copy(ranked, candidates)
	sort.SliceStable(ranked, func(a, b int) bool {
		if ranked[a].OK != ranked[b].OK {
			return ranked[a].OK
		}
		return ranked[a].MS < ranked[b].MS
	})
	winner := ""
	restored := false
	if ctx.Err() == nil && len(ranked) > 0 && ranked[0].OK {
		winner = ranked[0].Name
		if err := dpi.SetStrategy(ctx, winner); err != nil {
			return nil, protocol.InternalError(err.Error())
		} else {
			s.rememberNetwork(s.currentNetworkKey(), routing.Remembered{Strategy: winner, AtMS: s.nowFunc().UnixMilli()})
			s.bus.Publish("zapret.changed", map[string]any{"strategy": winner, "sweep": true})
		}
	} else if previous != "" {
		restored = dpi.SetStrategy(ctx, previous) == nil
	}
	s.bus.Publish("automation.action", map[string]any{
		"action": "zapret_sweep", "target": winner, "source": "sweep",
		"reason": fmt.Sprintf("candidates=%d", len(candidates)), "ok": winner != "",
	})
	return map[string]any{
		"winner":     winner,
		"candidates": candidates,
		"restored":   restored,
		"baseline":   map[string]any{"ok": baselineOK, "ms": baselineMS},
	}, nil
}

// handleZapretSetStrategy — установка стратегии (mutate, operation_id).
func (s *Server) handleZapretSetStrategy(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	name, _ := params["name"].(string)
	if id == "" || name == "" {
		return nil, protocol.InvalidParams("нужны operation_id и name")
	}
	dpi := s.dpiController()
	if dpi == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер zapret не подключён")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "zapret.set_strategy", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if err := dpi.SetStrategy(context.Background(), name); err != nil {
		return nil, protocol.InternalError("установка стратегии: " + err.Error())
	}
	s.rememberNetwork(s.currentNetworkKey(), routing.Remembered{Strategy: name, AtMS: s.nowFunc().UnixMilli()})
	entry := map[string]any{"operation_id": id, "method": "zapret.set_strategy", "digest": digest, "status": "completed",
		"result": map[string]any{"strategy": name}}
	_ = s.journal.Append(entry)
	s.bus.Publish("zapret.changed", map[string]any{"strategy": name})
	return map[string]any{"strategy": name}, nil
}

// handleZapretRestart — перезапуск zapret (mutate, operation_id).
func (s *Server) handleZapretRestart(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	dpi := s.dpiController()
	if dpi == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер zapret не подключён")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "zapret.restart", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if err := dpi.Restart(context.Background()); err != nil {
		return nil, protocol.InternalError("перезапуск zapret: " + err.Error())
	}
	entry := map[string]any{"operation_id": id, "method": "zapret.restart", "digest": digest, "status": "completed", "result": map[string]any{"restarted": true}}
	_ = s.journal.Append(entry)
	s.bus.Publish("zapret.changed", map[string]any{"restarted": true})
	return map[string]any{"restarted": true}, nil
}
