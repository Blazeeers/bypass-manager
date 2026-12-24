package daemon

import (
	"fmt"
	"net"
	"slices"
	"sort"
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

// qualityCfgLocked — чтение конфигурации под qualityMu.
func (a *AdaptiveSession) qualityCfgLocked() quality.ClassifierConfig {
	if a.qualityCfgSet {
		return a.qualityCfg
	}
	return quality.DefaultClassifierConfig()
}

// qualityConfig — единая конфигурация качества сессии: заданная (стенд §4
// StarterClassifierConfig / тест) либо DefaultClassifierConfig.
func (a *AdaptiveSession) qualityConfig() quality.ClassifierConfig {
	if a == nil {
		return quality.DefaultClassifierConfig()
	}
	a.qualityMu.Lock()
	defer a.qualityMu.Unlock()
	return a.qualityCfgLocked()
}

// setQualityConfig задаёт единую конфигурацию классификатора, бюджета
// переключений и пути (quality.Rank). Допустимо до Ready (штатный путь:
// NewLabSession/LabOptions) или при выключенном фоновом цикле (qualityNoLoop
// в тестах). Если фоновый цикл оценки уже запущен (qualStop != nil), живые
// классификатор/бюджеты не подменяются (возвращается false): горутина
// evaluateQuality и обработчики сравнений читают classifier/switchBud без
// qualityMu, поэтому подмена на ходу была бы гонкой. Пока цикл не запущен
// (или после Retire, который дождался его выхода и сравнений), запись под
// qualityMu безопасна; порядок локов: qualityMu, затем nr.mu (не наоборот).
// Смена настроек боевой сессии идёт через пересоздание сессии.
func (a *AdaptiveSession) setQualityConfig(cfg quality.ClassifierConfig) bool {
	if a == nil {
		return false
	}
	a.qualityMu.Lock()
	if a.qualStop != nil {
		a.qualityMu.Unlock()
		return false
	}
	a.qualityCfg = cfg
	a.qualityCfgSet = true
	if a.tracker != nil {
		a.classifier = quality.NewClassifier(a.tracker, cfg)
		a.switchBud = quality.NewSwitchBudget(cfg)
	}
	a.qualityMu.Unlock()
	if a.nr != nil {
		a.nr.mu.Lock()
		a.nr.switchBud = quality.NewSwitchBudget(cfg)
		a.nr.mu.Unlock()
	}
	return true
}

// ensureQuality создаёт трекер, классификатор и бюджет переключений лениво.
// Создание идёт под qualityMu (согласовано с qualityConfig/setQualityConfig).
// nr.switchBud здесь не трогается: он создаётся в newAdaptiveNodeRouter и
// обновляется в setQualityConfig (до Ready) под nr.mu; брать nr.mu отсюда
// нельзя — ensureQuality вызывается из nodeRouter.confirmNode, который уже
// держит nr.mu (подтверждение узла → qualityTracker → ensureQuality).
func (a *AdaptiveSession) ensureQuality() {
	a.qonce.Do(func() {
		a.qualityMu.Lock()
		cfg := a.qualityCfgLocked()
		if a.tracker == nil {
			a.tracker = quality.NewTracker(a.now)
		}
		if a.classifier == nil {
			a.classifier = quality.NewClassifier(a.tracker, cfg)
		}
		if a.switchBud == nil {
			a.switchBud = quality.NewSwitchBudget(cfg)
		}
		a.qualityMu.Unlock()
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
	if a.nr != nil && a.nr.pinnedID() != "" {
		return "pinned"
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return "select_path_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchSwitchNode) {
		return "switch_node_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchFallback) {
		return "fallback_off"
	}
	if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() {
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
	path := ev.Key.Path
	if path == "" {
		path = "direct"
	}
	data := map[string]any{
		"type":               evType,
		"timestamp":          now.UTC().Format(time.RFC3339Nano),
		"timestamp_ms":       now.UnixMilli(),
		"reason":             reason,
		"correlation_id":     corr,
		"scope":              "adaptive",
		"old_decision":       oldDecision,
		"new_decision":       newDecision,
		"path":               path,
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
		// Шкала и единицы: скорость — байт/с, RTT/jitter — мс, потери — доля
		// 0..1 с размером выборки (loss_sample). Нет измерения — null, не 0.
		"goodput_unit": "bytes/s",
		"rtt_unit":     "ms",
		"jitter_unit":  "ms",
		"loss_unit":    "fraction",
		"window_s":     quality.WindowSeconds,
		"rtt_ms":       nil,
		"jitter_ms":    nil,
		"loss":         nil,
		"loss_sample":  0,
		"timeline":     []map[string]any{},
		"candidates":   a.qualityPathCandidates(newDecision),
	}
	if a.tracker != nil {
		obs := a.tracker.Observed(ev.Key)
		if obs.RTTValid {
			data["rtt_ms"] = obs.RTTMS
		}
		if obs.JitterValid {
			data["jitter_ms"] = obs.JitterMS
		}
		if obs.LossValid {
			data["loss"] = obs.Loss
			data["loss_sample"] = obs.LossSample
		}
		wins := a.tracker.Windows(ev.Key, now)
		if len(wins) > 6 {
			wins = wins[len(wins)-6:]
		}
		tl := make([]map[string]any, 0, len(wins))
		for _, w := range wins {
			tl = append(tl, map[string]any{
				"start_ms":         w.Start.UnixMilli(),
				"end_ms":           w.End.UnixMilli(),
				"goodput_bps":      w.Sustained[ev.Direction],
				"bytes":            w.Bytes[ev.Direction],
				"covered_s":        int(w.Covered),
				"valid":            w.Valid,
				"demand_confirmed": w.DemandConfirmed[ev.Direction],
			})
		}
		data["timeline"] = tl
	}
	for k, v := range extra {
		data[k] = v
	}
	return data
}

// qualityPathCandidates — кандидаты пути direct/proxy для события: политика
// разрешает выход и какой выбран.
func (a *AdaptiveSession) qualityPathCandidates(selected string) []map[string]any {
	out := make([]map[string]any, 0, 2)
	for _, p := range []string{"direct", "proxy"} {
		allowed := a.policy.DirectAllowed
		if p == "proxy" {
			allowed = a.policy.ProxyAllowed && !a.mainOutboundIsDirect()
		}
		out = append(out, map[string]any{"exit": p, "allowed": allowed, "selected": p == selected})
	}
	return out
}

func (a *AdaptiveSession) qualityPathCandidatesFor(host string, port int, proto, selected string) []map[string]any {
	out := a.qualityPathCandidates(selected)
	if a == nil {
		return out
	}
	udp := proto == "udp"
	target := net.JoinHostPort(host, strconv.Itoa(port))
	dec, _, ok := a.policyDecisionReserve(target, "", 0, udp, false)
	if !ok {
		return out
	}
	for _, item := range out {
		exit, _ := item["exit"].(string)
		if !slices.Contains(dec.Allowed, exit) {
			item["allowed"] = false
		}
	}
	return out
}

// altCandidatesLocked — измеренные кандидаты выхода для события смены
// (node.changed/node.recommended): выход, скорость Б/с, число отсчётов, окно.
// Вызывается под alt.mu.
func altCandidatesLocked(b *alternateState, k quality.Key, selected string) []map[string]any {
	byExit := b.samples[k]
	ids := make([]string, 0, len(byExit)+1)
	seen := map[string]bool{}
	for id := range byExit {
		ids = append(ids, string(id))
		seen[string(id)] = true
	}
	if !seen["proxy"] {
		ids = append(ids, "proxy")
	}
	sort.Strings(ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		m := map[string]any{"exit": id, "selected": id == selected}
		if sm, ok := byExit[quality.NodeID(id)]; ok {
			m["goodput_bps"] = sm.metrics.Goodput.Value
			m["goodput_measured"] = sm.metrics.Goodput.Valid
			m["samples"] = sm.samples
			m["window"] = sm.window
			m["observed_ms"] = sm.observed.UnixMilli()
		}
		out = append(out, m)
	}
	return out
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
	if blocked == "" {
		udp := ev.Key.Protocol == "udp"
		target := net.JoinHostPort(ev.Key.Host, strconv.Itoa(ev.Key.Port))
		if dec, _, ok := a.policyDecisionReserve(target, "", 0, udp, false); ok {
			switch {
			case dec.Primary == "" || dec.Primary == "direct" && !slices.Contains(dec.Allowed, "proxy"):
				blocked = "policy_forbidden"
			case dec.Primary != "direct":
				// The policy already prefers a non-direct path; degrading direct
				// does not change flow planning and must not consume budget.
				blocked = "policy_primary_not_direct"
			}
		}
	}
	if blocked == "" && a.switchBud != nil {
		if why := a.switchBud.BlockReason(now, false); why != "" {
			blocked = why
		}
	}
	corr := a.nextCorrelation(now)
	newDecision := "direct"
	choiceReason := "keep_direct"
	if blocked == "" {
		choiceReason = "quality_degraded_switch_proxy"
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
		"blocked_by":    blocked,
		"localization":  loc,
		"choice_reason": choiceReason,
		"reject_reason": blocked,
		"candidates":    a.qualityPathCandidatesFor(ev.Key.Host, ev.Key.Port, ev.Key.Protocol, newDecision),
	})
	a.publishQuality("quality.degraded", qualityDedupKey(reasonQualityDegraded, blocked, newDecision, ev.Key), data)
	if blocked == "" || blocked == "select_path_off" || blocked == "policy_forbidden" || blocked == "policy_primary_not_direct" {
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
	{
		udp := ev.Key.Protocol == "udp"
		target := net.JoinHostPort(ev.Key.Host, strconv.Itoa(ev.Key.Port))
		if dec, _, ok := a.policyDecisionReserve(target, "", 0, udp, false); ok {
			// Restore direct only when direct is the policy's actual primary;
			// merely listing it as an allowed fallback is not a transition.
			if dec.Primary != "direct" {
				return
			}
		}
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) ||
		!effectiveBool(a.switches(), automation.SwitchSwitchNode) ||
		effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return
	}
	if why := a.restoreBlockReason(now); why != "" {
		if corr == "" {
			corr = a.nextCorrelation(now)
		}
		action := a.qualityEventData("routing.action_required", reasonQualityRecovered, corr, "proxy", "proxy", *ev, now, map[string]any{
			"blocked_by":      why,
			"choice_reason":   "keep_proxy",
			"reject_reason":   why,
			"allowed_actions": []string{"restore_direct", "keep_proxy"},
			"ttl_ms":          qualityActionTTL.Milliseconds(),
			"ttl_s":           int(qualityActionTTL / time.Second),
		})
		a.publishQuality("routing.action_required", qualityDedupKey(reasonQualityRecovered, why, "proxy", ev.Key), action)
		return
	}
	if corr == "" {
		corr = a.nextCorrelation(now)
	}
	data := a.qualityEventData("quality.recovered", reasonQualityRecovered, corr, "proxy", "direct", *ev, now, map[string]any{
		"hold_ms":       qualityDegradeHold.Milliseconds(),
		"choice_reason": "quality_recovered_restore_direct",
		"reject_reason": "",
		"candidates":    a.qualityPathCandidatesFor(ev.Key.Host, ev.Key.Port, ev.Key.Protocol, "direct"),
	})
	a.qualityMu.Lock()
	delete(a.degradations, ev.Key)
	a.qualityMu.Unlock()
	if a.switchBud != nil {
		a.switchBud.RecordSwitch(now)
	}
	a.publishQuality("quality.recovered", qualityDedupKey(reasonQualityRecovered, "", "direct", ev.Key), data)
}

// restoreBlockReason — причина, по которой восстановление direct запрещено
// бюджетом/cooldown переключений ("" — можно).
func (a *AdaptiveSession) restoreBlockReason(now time.Time) string {
	if a.switchBud == nil {
		return ""
	}
	return a.switchBud.BlockReason(now, false)
}

// qualityPlanOverride — новый поток вместо деградировавшего direct идёт на
// proxy (reason=quality_degraded). Явное правило (policy_forced) не
// переопределяется: ручной выбор пути сильнее автоматики. Уже открытые
// потоки не трогаются — Plan вызывается flowproxy только на CONNECT/ASSOCIATE.
func (a *AdaptiveSession) qualityPlanOverride(why, target string, udp bool) bool {
	if why == d.ReasonPolicyForced {
		return false
	}
	if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() || !a.policy.DirectAllowed {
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
