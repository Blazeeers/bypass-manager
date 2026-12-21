package daemon

import (
	"fmt"
	"strconv"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// Вертикальный срез «деградация → новые потоки на резервный путь» (план §6).
// Классификатор работает только по пассивным окнам трекера: контрольная
// передача (speed_confirm) в этом срезе не выполняется, бюджет не тратится.
const (
	qualityTickInterval    = time.Second
	qualityDegradeHold     = 120 * time.Second
	qualityActionTTL       = 120 * time.Second
	qualityEventDedup      = 30 * time.Second
	qualitySharedWindow    = 60 * time.Second // окно локализации NodeWindow
	reasonQualityDegraded  = "quality_degraded"
	reasonQualityRecovered = "quality_recovered"
)

// now — время сессии качества; nil-часы и clock дают time.Now.
func (a *AdaptiveSession) now() time.Time {
	if a != nil && a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// ensureQuality создаёт трекер, классификатор и бюджет переключений лениво.
func (a *AdaptiveSession) ensureQuality() {
	a.qonce.Do(func() {
		if a.tracker == nil {
			a.tracker = quality.NewTracker(a.now)
		}
		if a.classifier == nil {
			a.classifier = quality.NewClassifier(a.tracker, quality.DefaultClassifierConfig())
		}
		if a.switchBud == nil {
			a.switchBud = quality.NewSwitchBudget(quality.DefaultClassifierConfig())
		}
	})
}

func (a *AdaptiveSession) qualityInterval() time.Duration {
	if a.qualityEvery > 0 {
		return a.qualityEvery
	}
	return qualityTickInterval
}

// startQualityLoop запускает фоновую оценку деградации (Ready).
func (a *AdaptiveSession) startQualityLoop() {
	a.ensureQuality()
	if a.qualityNoLoop {
		return
	}
	a.qualityMu.Lock()
	if a.qualStop != nil {
		a.qualityMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	a.qualStop, a.qualDone = stop, done
	every := a.qualityInterval()
	a.qualityMu.Unlock()
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				a.evaluateQuality(a.now())
			}
		}
	}()
}

// stopQualityLoop останавливает фоновую оценку и ждёт её выхода (Retire).
func (a *AdaptiveSession) stopQualityLoop() {
	a.qualityMu.Lock()
	stop, done := a.qualStop, a.qualDone
	a.qualStop, a.qualDone = nil, nil
	a.qualityMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
}

// evaluateQuality — один такт: сэмплировать живые потоки relay (байты и
// спрос), продвинуть классификатор на now и применить переходы direct
// (download) к новым потокам. Пауза, отсутствие спроса и backpressure не
// подтверждают деградацию — это решает классификатор по окнам трекера
// (DemandConfirmed).
func (a *AdaptiveSession) evaluateQuality(now time.Time) {
	if a == nil || a.owner == nil {
		return
	}
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return
	}
	a.ensureQuality()
	a.sampleQualityFlows(now)
	events := a.classifier.Evaluate(now)
	for _, ev := range events {
		if ev.Direction == quality.DirDownload && ev.Key.Path == "proxy" && ev.Kind == quality.KindDegraded {
			// Падение скорости ≥25% + минимум класса: ускоренный выбор без
			// трёх окон (Degraded=true, RequireWindows=false). UDP-ключ идёт
			// своим UDP-сравнением, TCP — HTTPS-goodput.
			a.compareVPNMode(ev.Key, true)
		}
		if ev.Direction != quality.DirDownload || ev.Key.Path != "direct" {
			continue
		}
		switch ev.Kind {
		case quality.KindDegraded:
			a.onQualityDegraded(ev, now)
		case quality.KindRecovered:
			a.onQualityRecovered(ev, now)
		}
	}
	a.qualityMu.Lock()
	var pending []quality.Key
	for k, state := range a.degradations {
		if now.Sub(state.at) > 10*time.Minute || k.StrategyGeneration != int64(a.Epoch()) {
			delete(a.degradations, k)
			continue
		}
		if state.pending {
			pending = append(pending, k)
		}
	}
	a.qualityMu.Unlock()
	for _, k := range pending {
		ev := syntheticRecoveredEvent(k, now)
		a.tryRestore(now, &ev)
	}
	if a.nr != nil {
		// Пул узлов и качественный выбор выхода: оценки, draining, переключение
		// узла по quality.Rank (если есть сравнимая история второго узла).
		a.nr.evaluateNodes(a, now)
	}
}

// sharedNetwork — общая проблема: классификатор локализовал её как
// shared_network_problem и при этом наблюдалась медленная альтернатива
// (не-direct). Localize считает shared и при единственном активном direct,
// поэтому для отказа от переключения нужна реально медленная альтернатива:
// иначе деградация одного direct никогда не приводила бы к переключению.
func (a *AdaptiveSession) sharedNetwork(now time.Time) bool {
	if a.classifier == nil || a.tracker == nil {
		return false
	}
	if a.classifier.Localize(now).Result != quality.LocalSharedNetwork {
		return false
	}
	for _, k := range a.tracker.Keys() {
		if k.Path == "direct" {
			continue
		}
		seen, ok := a.tracker.LastSeen(k, now)
		if !ok || now.Sub(seen) > qualitySharedWindow {
			continue
		}
		switch a.classifier.Snapshot(k, quality.DirDownload).State {
		case quality.StateSuspect, quality.StateDegraded, quality.StateRecovering:
			return true
		}
	}
	return false
}

// qualityBlockedBy — политика, запрещающая автоматическое переключение путей.
// Пустой результат — переключать можно. Ручные запреты (block) и VPN-only
// сюда не попадают: они обрабатываются в Plan/route и не обходятся.
func (a *AdaptiveSession) qualityBlockedBy(now time.Time) string {
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return "select_path_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchSwitchNode) {
		return "switch_node_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchFallback) {
		return "fallback_off"
	}
	if !a.policy.ProxyAllowed {
		return "proxy_forbidden"
	}
	if effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return "ask_before_switch"
	}
	if a.sharedNetwork(now) {
		return "shared_network_problem"
	}
	return ""
}

func (a *AdaptiveSession) nextCorrelation(now time.Time) string {
	return fmt.Sprintf("quality-%d-%d", now.Unix(), a.corrSeq.Add(1))
}

// publishQuality публикует событие в общую шину сервера с дедупликацией:
// не чаще раза в qualityEventDedup на ту же тему/причину/цель.
func (a *AdaptiveSession) publishQuality(topic, dedupKey string, data map[string]any) bool {
	if a == nil || a.owner == nil || a.owner.bus == nil {
		return false
	}
	now := a.now()
	a.qualityMu.Lock()
	if a.lastEvents == nil {
		a.lastEvents = make(map[string]time.Time)
	}
	key := topic + "|" + dedupKey
	if prev, ok := a.lastEvents[key]; ok && now.Sub(prev) < qualityEventDedup {
		a.qualityMu.Unlock()
		return false
	}
	a.lastEvents[key] = now
	a.qualityMu.Unlock()
	a.owner.bus.Publish(topic, data)
	return true
}

// qualityEventData — тело события качества: тип, время, причина,
// correlation_id, старая/новая decision и числовые доказательства без
// полного адреса назначения (host маскирован).
func (a *AdaptiveSession) qualityEventData(evType, reason, corr, oldDecision, newDecision string, ev quality.Event, now time.Time, extra map[string]any) map[string]any {
	data := map[string]any{
		"type":               evType,
		"timestamp":          now.UTC().Format(time.RFC3339Nano),
		"timestamp_ms":       now.UnixMilli(),
		"reason":             reason,
		"correlation_id":     corr,
		"scope":              "adaptive",
		"old_decision":       oldDecision,
		"new_decision":       newDecision,
		"path":               "direct",
		"direction":          ev.Direction.String(),
		"host":               maskHost(ev.Key.Host),
		"port":               ev.Key.Port,
		"protocol":           ev.Key.Protocol,
		"confidence":         ev.Confidence,
		"classifier_reason":  ev.Reason,
		"window_goodput_bps": ev.Evidence.WindowGoodput,
		"baseline_bps":       ev.Evidence.Baseline,
		"drop":               ev.Evidence.Drop,
		"slow_windows":       ev.Evidence.SlowWindows,
		"slow_duration_ms":   ev.Evidence.SlowDuration.Milliseconds(),
	}
	for k, v := range extra {
		data[k] = v
	}
	return data
}

func qualityDedupKey(reason, blocked, decision string, key quality.Key) string {
	return reason + "|" + blocked + "|" + decision + "|" + maskHost(key.Host) + "|" + strconv.Itoa(key.Port) + "|" + key.Protocol
}

type degradation struct {
	at      time.Time
	corr    string
	pending bool
}

func (a *AdaptiveSession) onQualityDegraded(ev quality.Event, now time.Time) {
	a.qualityMu.Lock()
	_, exists := a.degradations[ev.Key]
	a.qualityMu.Unlock()
	if exists {
		return
	}
	blocked := a.qualityBlockedBy(now)
	if blocked == "" && a.switchBud != nil && !a.switchBud.AllowSwitch(now, false) {
		blocked = "switch_budget_exhausted"
	}
	corr := a.nextCorrelation(now)
	newDecision := "direct"
	if blocked == "" {
		newDecision = "proxy"
		a.qualityMu.Lock()
		if a.degradations == nil {
			a.degradations = make(map[quality.Key]degradation)
		}
		if _, exists := a.degradations[ev.Key]; exists || len(a.degradations) >= 1024 {
			a.qualityMu.Unlock()
			return
		}
		a.degradations[ev.Key] = degradation{at: now, corr: corr}
		a.qualityMu.Unlock()
		if a.switchBud != nil {
			a.switchBud.RecordSwitch(now)
		}
	}
	loc := ""
	if a.classifier != nil {
		loc = string(a.classifier.Localize(now).Result)
	}
	data := a.qualityEventData("quality.degraded", reasonQualityDegraded, corr, "direct", newDecision, ev, now, map[string]any{
		"blocked_by":   blocked,
		"localization": loc,
	})
	a.publishQuality("quality.degraded", qualityDedupKey(reasonQualityDegraded, blocked, newDecision, ev.Key), data)
	if blocked == "" || blocked == "select_path_off" {
		return
	}
	// routing.action_required: дедупликация 10 минут и одноразовый токен
	// подтверждения для мягкого ограничения (routing_respond.go).
	a.publishActionRequired(ev, now, blocked, corr, "direct", newDecision)
}

func (a *AdaptiveSession) onQualityRecovered(ev quality.Event, now time.Time) {
	a.tryRestore(now, &ev)
}

func syntheticRecoveredEvent(key quality.Key, now time.Time) quality.Event {
	return quality.Event{
		Key: key, Time: now, Kind: quality.KindRecovered, Reason: "recovered",
		Direction: quality.DirDownload, State: quality.StateHealthy,
	}
}

// tryRestore возвращает новые потоки на direct: только после удержания
// qualityDegradeHold (120 с), при разрешённом direct (не VPN-only) и
// разрешённой политикой автосмене путей; переход учитывается в бюджете.
func (a *AdaptiveSession) tryRestore(now time.Time, ev *quality.Event) {
	a.qualityMu.Lock()
	state, exists := a.degradations[ev.Key]
	if !exists {
		a.qualityMu.Unlock()
		return
	}
	state.pending = true
	a.degradations[ev.Key] = state
	a.qualityMu.Unlock()
	corr := state.corr
	if now.Sub(state.at) < qualityDegradeHold {
		return
	}
	// VPN-only: direct не возвращаем и не предлагаем.
	if !a.policy.DirectAllowed {
		return
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) ||
		!effectiveBool(a.switches(), automation.SwitchSwitchNode) ||
		effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return
	}
	if a.switchBud != nil && !a.switchBud.AllowSwitch(now, false) {
		if corr == "" {
			corr = a.nextCorrelation(now)
		}
		action := a.qualityEventData("routing.action_required", reasonQualityRecovered, corr, "proxy", "proxy", *ev, now, map[string]any{
			"blocked_by":      "switch_budget_exhausted",
			"allowed_actions": []string{"restore_direct", "keep_proxy"},
			"ttl_ms":          qualityActionTTL.Milliseconds(),
			"ttl_s":           int(qualityActionTTL / time.Second),
		})
		a.publishQuality("routing.action_required", qualityDedupKey(reasonQualityRecovered, "switch_budget_exhausted", "proxy", ev.Key), action)
		return
	}
	if corr == "" {
		corr = a.nextCorrelation(now)
	}
	data := a.qualityEventData("quality.recovered", reasonQualityRecovered, corr, "proxy", "direct", *ev, now, map[string]any{
		"hold_ms": qualityDegradeHold.Milliseconds(),
	})
	a.qualityMu.Lock()
	delete(a.degradations, ev.Key)
	a.qualityMu.Unlock()
	if a.switchBud != nil {
		a.switchBud.RecordSwitch(now)
	}
	a.publishQuality("quality.recovered", qualityDedupKey(reasonQualityRecovered, "", "direct", ev.Key), data)
}

// qualityPlanOverride — новый поток вместо деградировавшего direct идёт на
// proxy (reason=quality_degraded). Явное правило (policy_forced) не
// переопределяется: ручной выбор пути сильнее автоматики. Уже открытые
// потоки не трогаются — Plan вызывается flowproxy только на CONNECT/ASSOCIATE.
func (a *AdaptiveSession) qualityPlanOverride(why, target string, udp bool) bool {
	if why == d.ReasonPolicyForced {
		return false
	}
	if !a.policy.ProxyAllowed || !a.policy.DirectAllowed {
		return false
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) ||
		!effectiveBool(a.switches(), automation.SwitchSwitchNode) ||
		!effectiveBool(a.switches(), automation.SwitchFallback) ||
		effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return false
	}
	a.qualityMu.Lock()
	defer a.qualityMu.Unlock()
	if len(a.degradations) == 0 {
		return false
	}
	k, ok := a.qualityKey(target, "direct", udp)
	_, exists := a.degradations[k]
	return ok && exists
}
