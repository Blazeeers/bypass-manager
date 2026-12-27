package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
)

// settingQualityUDPTarget — доверенная цель UDP-проб (план §3 п.4): строка
// host:port или объект {addr, probe_id}. Пусто/некорректно — UDP-пробы
// выключены (unknown, причина no_udp_target); на игровые серверы и
// произвольные адреса пробы не идут.
const settingQualityUDPTarget = "quality_udp_target"

// settingQualityProfile — валидируемый профиль качества (JSON-объект).
const settingQualityProfile = "quality_profile"

// Причины неизвестности UDP-метрик.
const (
	reasonNoUDPTarget     = "no_udp_target"
	reasonUDPUnsupported  = "udp_unsupported"
	reasonUDPProbeFailed  = "probe_failed"
	reasonUDPBudgetBusy   = "budget_busy"
	reasonUDPBudgetDenied = "budget_exhausted"
	// Профиль качества: не задан или не разбирается — UDP-пробы не идут.
	reasonNoProfile      = "no_profile"
	reasonInvalidProfile = "invalid_profile"
)

type udpTarget struct {
	Addr    string
	ProbeID string
}

// parseQualityUDPTarget разбирает значение quality_udp_target. Пустое
// значение — выключено (target{}, nil).
func parseQualityUDPTarget(raw any) (udpTarget, error) {
	if raw == nil {
		return udpTarget{}, nil
	}
	var addr, probeID string
	switch v := raw.(type) {
	case string:
		addr = strings.TrimSpace(v)
	case map[string]any:
		s, ok := v["addr"].(string)
		if !ok {
			if _, has := v["addr"]; has {
				return udpTarget{}, errors.New("quality_udp_target: addr должен быть строкой host:port")
			}
			addr = strings.TrimSpace(optString(v["address"]))
		} else {
			addr = strings.TrimSpace(s)
		}
		probeID = strings.TrimSpace(optString(v["probe_id"]))
	default:
		return udpTarget{}, errors.New("quality_udp_target: ожидается строка host:port или объект {addr, probe_id}")
	}
	if addr == "" {
		return udpTarget{}, nil
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" {
		return udpTarget{}, fmt.Errorf("quality_udp_target: некорректный адрес %q (нужен host:port)", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return udpTarget{}, fmt.Errorf("quality_udp_target: некорректный порт в %q", addr)
	}
	return udpTarget{Addr: addr, ProbeID: probeID}, nil
}

// validateQualityUDPTargetField — валидация поля патча настроек.
func validateQualityUDPTargetField(v any) error {
	_, err := parseQualityUDPTarget(v)
	return err
}

// qualityUDPTarget читает доверенную цель из данных настроек; пусто или
// некорректно — пробы выключены.
func (a *AdaptiveSession) qualityUDPTarget() (udpTarget, bool) {
	if a == nil || a.owner == nil || a.owner.store == nil {
		return udpTarget{}, false
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return udpTarget{}, false
	}
	t, err := parseQualityUDPTarget(st.Data[settingQualityUDPTarget])
	if err != nil || t.Addr == "" {
		return udpTarget{}, false
	}
	return t, true
}

// qualityProfileStatus читает профиль качества из настроек и причину его
// отсутствия: "" — валиден; reasonNoProfile — ключ не задан;
// reasonInvalidProfile — значение не разбирается (настройка остаётся
// невалидной, settings.patch её отклоняет, а сохранённое старое значение
// не используется).
func (a *AdaptiveSession) qualityProfileStatus() (*quality.QualityProfile, string) {
	if a == nil || a.owner == nil || a.owner.store == nil {
		return nil, reasonNoProfile
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return nil, reasonNoProfile
	}
	raw, ok := st.Data[settingQualityProfile]
	if !ok || raw == nil {
		return nil, reasonNoProfile
	}
	p, perr := quality.ParseProfile(raw)
	if perr != nil {
		return nil, reasonInvalidProfile
	}
	return &p, ""
}

// qualityProfile — валидный профиль качества или nil (нет ключа/невалиден →
// старый legacy-путь TCP-сравнения; причину для unknown даёт
// qualityProfileStatus).
func (a *AdaptiveSession) qualityProfile() *quality.QualityProfile {
	p, _ := a.qualityProfileStatus()
	return p
}

// exitLockedKey — ключ наблюдения трекера для конкретного выхода сравнения
// (base — NodeID "proxy", альтернативы — их NodeID).
func exitLockedKey(k quality.Key, nodeID string) quality.Key {
	out := k
	out.NodeID = quality.NodeID(nodeID)
	if out.Path == "" {
		out.Path = "proxy"
	}
	return out
}

func (a *AdaptiveSession) udpDial() probeDial {
	b := &a.alt
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dialUDP
}

// probeUDPExit выполняет одну серию нумерованных UDP-проб к доверенной цели
// через конкретный выход. Возвращает наблюдение и причину отказа ("" — успех
// или частичные данные). Бюджет: резерв MaxBytes на пробу, коммит
// фактических BytesTx+BytesRx через общий qualityTestManager.
func (a *AdaptiveSession) probeUDPExit(ctx context.Context, tag, addr, targetHost string, dialAllowed func() bool) (udpresponder.Observation, string) {
	dial := a.udpDial()
	if dial == nil {
		a.qstats.skip(reasonUDPUnsupported)
		return udpresponder.Observation{}, reasonUDPUnsupported
	}
	// Проба идёт только на доверенный quality_udp_target; адрес назначения
	// потока (targetHost) в пробу не подставляется никогда.
	if addr == "" || addr != strings.TrimSpace(addr) {
		a.qstats.skip(reasonNoUDPTarget)
		return udpresponder.Observation{}, reasonNoUDPTarget
	}
	cfg := udpresponder.DefaultClientConfig()
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 64 << 10
	}
	s := a.owner
	m := s.qualityTestManager()
	m.mu.Lock()
	m.budget.SetLimit(automation.BudgetBytes(a.nodeAutomation().Budget))
	if m.current != nil && m.current.state == "running" || m.comparing || !m.budget.Reserve(int64(cfg.MaxBytes)) {
		m.mu.Unlock()
		if m.comparing || (m.current != nil && m.current.state == "running") {
			a.qstats.skip(reasonUDPBudgetBusy)
			return udpresponder.Observation{}, reasonUDPBudgetBusy
		}
		a.qstats.skip(reasonUDPBudgetDenied)
		return udpresponder.Observation{}, reasonUDPBudgetDenied
	}
	m.comparing = true
	m.mu.Unlock()
	finished := false
	commit := func(obs udpresponder.Observation) {
		if finished {
			return
		}
		finished = true
		m.mu.Lock()
		m.budget.Commit(int64(obs.BytesTx + obs.BytesRx))
		m.comparing = false
		m.mu.Unlock()
		m.persistBudget()
	}
	timed, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	a.qstats.attempt()
	obs := udpresponder.Probe(timed, func(c context.Context, network, addr string) (net.Conn, error) {
		if dialAllowed != nil && !dialAllowed() {
			return nil, errors.New("policy_revoked")
		}
		return dial(c, tag, addr)
	}, addr, cfg)
	commit(obs)
	if obs.Err != "" {
		a.qstats.udpResult(true, int64(obs.BytesTx+obs.BytesRx), int64(obs.Sent+obs.Received))
		return obs, reasonUDPProbeFailed
	}
	if obs.Pairs <= 0 && obs.Received <= 0 {
		a.qstats.udpResult(true, int64(obs.BytesTx+obs.BytesRx), int64(obs.Sent+obs.Received))
		return obs, reasonUDPProbeFailed
	}
	a.qstats.udpResult(false, int64(obs.BytesTx+obs.BytesRx), int64(obs.Sent+obs.Received))
	return obs, ""
}

// udpObservationFromProbe переводит наблюдение пробы в доменный формат трекера.
func udpObservationFromProbe(obs udpresponder.Observation) quality.UDPObservation {
	out := quality.UDPObservation{
		Pairs: obs.Pairs, Sent: obs.Sent, Received: obs.Received,
		Reordered: obs.Reordered, Duplicated: obs.Duplicated,
	}
	if obs.RTTMS.Valid {
		out.RTTMS = obs.RTTMS.Value
	}
	if obs.JitterMS.Valid {
		out.JitterMS = obs.JitterMS.Value
	}
	if obs.Loss.Valid {
		out.Loss = obs.Loss.Value
	}
	return out
}

// compareUDPExits — UDP-сравнение выходов для ключа k (транспорт udp):
// только кандидаты реестра с UDP, проба через выход к qualityUDPTarget(),
// OnUDPObservation в трекер, выбор через quality.Rank по профилю. TCP-only
// выход не участвует и выиграть UDP-сравнение не может. Без цели/при
// технической невозможности UDP через выход — unknown с причиной.
func (a *AdaptiveSession) compareUDPExits(ctx context.Context, k quality.Key, degraded bool) {
	if !a.comparisonAllowed() {
		a.qstats.skip("not_compare_possible")
		return
	}
	b := &a.alt
	unknown := func(reason string) {
		b.mu.Lock()
		if b.unknown == nil {
			b.unknown = map[quality.Key]string{}
		}
		b.unknown[k] = reason
		b.mu.Unlock()
	}
	if a.udpDial() == nil {
		a.qstats.skip(reasonUDPUnsupported)
		unknown(reasonUDPUnsupported)
		return
	}
	target, ok := a.qualityUDPTarget()
	if !ok {
		a.qstats.skip(reasonNoUDPTarget)
		unknown(reasonNoUDPTarget)
		return
	}
	if k.Protocol != "udp" {
		a.qstats.skip("not_udp")
		return
	}
	// Без валидного профиля UDP-сравнение не проводим: пробы и бюджет не
	// тратятся, причина неизвестности фиксируется сразу.
	profile, profileReason := a.qualityProfileStatus()
	if profile == nil {
		a.qstats.skip(profileReason)
		unknown(profileReason)
		return
	}
	startSt, stErr := a.owner.store.Load()
	if stErr != nil || startSt == nil {
		a.qstats.skip("path_forbidden")
		unknown("path_forbidden")
		return
	}
	startRev := startSt.Revision
	host, portStr, splitErr := net.SplitHostPort(target.Addr)
	udpPort, portErr := strconv.Atoi(portStr)
	if splitErr != nil || portErr != nil {
		a.qstats.skip("path_forbidden")
		unknown("path_forbidden")
		return
	}
	allowedTags, pinned, authorized := a.authorizeComparisonTarget(ctx, host, udpPort, true, true, target.Addr)
	if !authorized || (allowedTags != nil && !allowedTags["proxy"]) {
		a.qstats.skip("path_forbidden")
		unknown("path_forbidden")
		return
	}
	probeAddr := net.JoinHostPort(pinned.String(), strconv.Itoa(udpPort))
	snap := a.altSnapshot()
	s := a.owner

	b.mu.Lock()
	gen := b.gen
	b.mu.Unlock()

	valid := func() bool {
		if ctx.Err() != nil || a.owner.liveReach.Load() != a || a.Epoch() != uint64(k.StrategyGeneration) || a.networkID() != k.NetworkID {
			return false
		}
		if effectiveBool(a.switches(), automation.SwitchRespectMetered) && s.qualityTestMeteredNow() {
			return false
		}
		if cur, err := s.store.Load(); err != nil || cur == nil || cur.Revision != startRev {
			return false
		}
		b.mu.Lock()
		same := b.gen == gen
		b.mu.Unlock()
		return same
	}
	revalidate := func(tag string) (map[string]bool, bool) {
		tags, ok := a.currentComparisonAuthorization(host, nil, pinned, udpPort, true, true, target.Addr)
		if !ok || (tags != nil && !tags[tag]) {
			return nil, false
		}
		return tags, true
	}

	now := a.now()
	reg := a.exitRegistry(now)
	pool := a.nodeAutomation().Pool
	allowedExit := func(c ExitCandidate) bool {
		if c.Explicit || a.isExplicitNode(c.NodeID) {
			return false
		}
		if !c.Usable(now) || !c.SupportsUDP() || c.Tag == "" {
			return false
		}
		if allowedTags != nil && !allowedTags[c.Tag] {
			return false
		}
		if len(pool.Allow) > 0 && !slicesContains(pool.Allow, c.NodeID) {
			return false
		}
		return true
	}
	type probeTarget struct {
		nodeID string
		tag    string
		exit   AlternateExit
	}
	authorizedBaseline := func(nodeID, tag string, exit AlternateExit) bool {
		if nodeID == "proxy" || tag == "proxy" {
			return allowedTags == nil || allowedTags["proxy"]
		}
		for _, c := range reg {
			if c.NodeID == nodeID || (tag != "" && c.Tag == tag) {
				return allowedExit(c)
			}
		}
		if a.isExplicitNode(nodeID) || !a.permitsExit(exit, now) || tag == "" {
			return false
		}
		if allowedTags != nil && !allowedTags[tag] {
			return false
		}
		if len(pool.Allow) > 0 && !slicesContains(pool.Allow, exit.ID) {
			return false
		}
		if len(exit.Protocols) > 0 && !slicesContains(exit.Protocols, "udp") {
			return false
		}
		return true
	}
	// Текущий выход: применённый выбор для этого ключа, иначе базовый proxy.
	// Cached choices are reauthorized against current policy/expiry/capability
	// before any budget reservation or UDP dial.
	base := probeTarget{nodeID: "proxy", tag: "proxy"}
	b.mu.Lock()
	if c, found := b.choices[k]; found && now.Before(c.until) {
		if authorizedBaseline(c.exit.ID, c.exit.Tag, c.exit) {
			base = probeTarget{nodeID: c.exit.ID, tag: c.exit.Tag, exit: c.exit}
		}
	}
	b.mu.Unlock()
	var alts []probeTarget
	limit := a.nodeAutomation().Pool.MaxReady - 1
	if limit < 1 {
		limit = 1
	}
	for _, c := range reg {
		if !allowedExit(c) || c.NodeID == base.nodeID || c.NodeID == a.nr.engine {
			continue
		}
		var ex AlternateExit
		for _, x := range snap.candidates {
			if x.ID == c.NodeID {
				ex = x
				break
			}
		}
		if ex.Tag == "" {
			ex = AlternateExit{ID: c.NodeID, Tag: c.Tag, Alias: c.Alias, Protocols: c.Transports}
		}
		alts = append(alts, probeTarget{nodeID: c.NodeID, tag: ex.Tag, exit: ex})
		if len(alts) >= limit {
			break
		}
	}
	if len(alts) == 0 {
		a.qstats.skip("no_candidates")
		return
	}

	tr := a.qualityTracker()
	cycle := a.nextCompareCycle(k)
	generation := "g"
	if len(reg) > 0 {
		generation = reg[0].Generation
	}
	windowID := fmt.Sprintf("%s-%d", generation, cycle)

	type sample struct {
		nodeID   string
		exit     AlternateExit
		metrics  quality.Metrics
		observed time.Time
		samples  int
	}
	var got []sample
	run := func(t probeTarget) (sample, bool) {
		freshTags, ok := revalidate(t.tag)
		if !ok || !valid() || (freshTags != nil && !freshTags[t.tag]) {
			return sample{}, false
		}
		obs, reason := a.probeUDPExit(ctx, t.tag, probeAddr, k.Host, func() bool {
			tags, ok := revalidate(t.tag)
			return ok && valid() && (tags == nil || tags[t.tag])
		})
		if reason != "" {
			if reason == reasonUDPUnsupported || reason == reasonUDPBudgetDenied || reason == reasonUDPBudgetBusy {
				unknown(reason)
			}
			return sample{}, false
		}
		if !valid() {
			return sample{}, false
		}
		exitKey := exitLockedKey(k, t.nodeID)
		tr.OnUDPObservation(exitKey, udpObservationFromProbe(obs))
		metrics, mok := tr.Quality(exitKey, a.now())
		if !mok {
			unknown(reasonUDPProbeFailed)
			return sample{}, false
		}
		n := obs.Pairs
		if n <= 0 {
			n = obs.Sent
		}
		if n <= 0 {
			n = 1
		}
		return sample{nodeID: t.nodeID, exit: t.exit, metrics: metrics, observed: a.now(), samples: n}, true
	}

	baseSample, baseOK := run(base)
	if !baseOK {
		return
	}
	got = append(got, baseSample)
	for _, t := range alts {
		if !valid() {
			return
		}
		if sm, ok := run(t); ok {
			got = append(got, sm)
		}
	}
	if len(got) < 2 || !valid() {
		return
	}

	// Накопление образцов по ключу/выходу: окно — один полный цикл.
	b.mu.Lock()
	if b.gen != gen {
		b.mu.Unlock()
		return
	}
	if b.samples == nil {
		b.samples = map[quality.Key]map[quality.NodeID]exitSample{}
	}
	byExit := b.samples[k]
	if byExit == nil {
		byExit = map[quality.NodeID]exitSample{}
		b.samples[k] = byExit
	}
	var cands []quality.Candidate
	for _, sm := range got {
		prev := byExit[quality.NodeID(sm.nodeID)]
		cur := exitSample{metrics: sm.metrics, observed: sm.observed, window: windowID, samples: prev.samples + sm.samples}
		byExit[quality.NodeID(sm.nodeID)] = cur
		cands = append(cands, quality.Candidate{
			NodeID: quality.NodeID(sm.nodeID), Intent: "udp.proxy", ProbeKind: "active-udp",
			Transport: "udp", WindowID: windowID, Class: quality.ClassGeneral,
			ObservedAt: cur.observed, Samples: cur.samples, Metrics: cur.metrics,
		})
	}
	if b.states == nil {
		b.states = map[quality.Key]*quality.RankState{}
	}
	state := b.states[k]
	if state == nil {
		state = quality.NewRankState()
		b.states[k] = state
	}
	b.mu.Unlock()

	current := quality.NodeID(base.nodeID)
	switchAllowed := a.switchApplyAllowed()
	needed := 3
	if degraded {
		needed = 1
	}
	cfg := quality.RankConfig{
		Now: a.now(), Profile: profile, RequireWindows: !degraded, MaxAge: 5 * time.Minute,
		MinSamples: 5, NeededEvaluations: needed, MinGainPct: 20, MinGainAbs: 5,
		AllowSwitch: true, Degraded: degraded, MinGainPctDegraded: 25,
		SpeedCriteriaMet: true,
		ClassMinGoodput:  quality.MinProfileGoodput(quality.ClassGeneral), State: state,
	}
	winner, changed, why := quality.Rank(current, cands, cfg)
	if !changed || winner == current {
		return
	}
	var win sample
	for _, sm := range got {
		if sm.nodeID == string(winner) {
			win = sm
		}
	}
	if win.nodeID == "" {
		return
	}
	pre := func() bool {
		return ctx.Err() == nil && a.owner.liveReach.Load() == a && a.Epoch() == uint64(k.StrategyGeneration) && a.networkID() == k.NetworkID &&
			!(effectiveBool(a.switches(), automation.SwitchRespectMetered) && s.qualityTestMeteredNow())
	}
	a.resolveExitDecision(ctx, k, gen, pre, switchAllowed, base.exit, win.exit, "confirmed_udp", why, degraded, false,
		map[string]any{"transport": "udp", "probe_id": target.ProbeID})
}

// resolveExitDecision применяет выбор выхода или фиксирует рекомендацию.
// При запрете автосмены (switchAllowed=false, pinned) choices не меняются:
// публикуется только рекомендация (node.recommended), без node.changed.
// pre — проверки без захвата alt.mu (живость сессии/поколения стратегии).
// degraded — подтверждённая деградация скорости (ускоренный выбор, но НЕ
// обходит лимит ротации); urgent — подтверждённый отказ/обрыв узла
// (аварийная замена без лимита). Degraded сюда не передаёт urgent=true.
func (a *AdaptiveSession) resolveExitDecision(ctx context.Context, k quality.Key, gen uint64, pre func() bool, switchAllowed bool,
	oldExit, winner AlternateExit, reason, why string, degraded, urgent bool, extra map[string]any) {
	b := &a.alt
	now := a.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil || b.gen != gen || (pre != nil && !pre()) {
		return
	}
	cands := altCandidatesLocked(b, k, winner.ID)
	if !switchAllowed {
		if b.recommend == nil {
			b.recommend = map[quality.Key]ExitRecommendation{}
		}
		b.recommend[k] = ExitRecommendation{Exit: winner, At: now, Reason: reason, Why: why, Degraded: degraded}
		data := map[string]any{"scope": "endpoint", "old": oldExit.ID, "new": winner.ID, "reason": reason, "why": why, "recommended": true, "applied": false,
			"choice_reason": "recommended_" + reason, "reject_reason": "auto_switch_forbidden", "candidates": cands, "goodput_unit": "bytes/s"}
		for kk, vv := range extra {
			data[kk] = vv
		}
		a.owner.bus.Publish("node.recommended", data)
		return
	}
	if whyBlock := a.switchBud.NodeRotationBlockReason(now, urgent); whyBlock != "" {
		if b.recommend == nil {
			b.recommend = map[quality.Key]ExitRecommendation{}
		}
		b.recommend[k] = ExitRecommendation{Exit: winner, At: now, Reason: reason, Why: why, Degraded: degraded}
		data := map[string]any{"scope": "endpoint", "old": oldExit.ID, "new": winner.ID, "reason": reason, "why": why, "recommended": true, "applied": false,
			"blocked_by": whyBlock, "choice_reason": "recommended_" + reason, "reject_reason": whyBlock, "candidates": cands, "goodput_unit": "bytes/s"}
		for kk, vv := range extra {
			data[kk] = vv
		}
		a.owner.bus.Publish("node.recommended", data)
		return
	}
	if b.choices == nil {
		b.choices = map[quality.Key]alternateChoice{}
	}
	for key, c := range b.choices {
		if !now.Before(c.until) {
			delete(b.choices, key)
		}
	}
	if winner.ID == "proxy" {
		delete(b.choices, k)
	} else {
		b.choices[k] = alternateChoice{winner, now.Add(10 * time.Minute)}
	}
	a.switchBud.RecordNodeRotation(now)
	data := map[string]any{"scope": "endpoint", "old": oldExit.ID, "new": winner.ID, "reason": reason, "why": why, "recommended": true, "applied": true,
		"choice_reason": "applied_" + reason, "reject_reason": "", "candidates": altCandidatesLocked(b, k, winner.ID), "goodput_unit": "bytes/s"}
	for kk, vv := range extra {
		data[kk] = vv
	}
	a.owner.bus.Publish("node.changed", data)
}

// UDPUnknownReason — причина, по которой UDP-метрики ключа неизвестны
// (no_udp_target, udp_unsupported, ...); "" — причина не зафиксирована.
func (a *AdaptiveSession) UDPUnknownReason(k quality.Key) string {
	if a == nil {
		return ""
	}
	a.alt.mu.Lock()
	defer a.alt.mu.Unlock()
	return a.alt.unknown[k]
}
