package quality

import (
	"math"
	"time"
)

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func validNumber(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// Score оценивает кандидата по метрикам класса в 0..100 (больше — лучше).
//
// Каждая метрика нормируется к 0–1: min(1, X/scale). Штраф скорости —
// 1 − min(1, goodput/requiredGoodput). Итог = 100 × (1 − Σ w·штраф / Σ w по
// сравнимым метрикам): недостающие и неприменимые метрики исключаются и из
// числителя, и из знаменателя. RTTBeforeVPN не сравнивается с RTT до цели и
// игнорируется. Если требуемая скорость неизвестна (hasRequired=false) или
// вес goodput класса равен нулю, goodput-термин не участвует. Если ни одной
// сравнимой метрики нет — ok=false: отсутствие измерения не равно нулю.
func Score(candidate Metrics, requiredGoodput float64, hasRequired bool, class TrafficClass) (float64, bool) {
	p := PenaltyFor(class)
	var num, den float64

	add := func(weight, penalty float64) {
		if weight <= 0 {
			return
		}
		num += weight * clamp01(penalty)
		den += weight
	}

	if m := candidate.RTTMS; m.Valid && validNumber(m.Value) && m.Value >= 0 {
		add(p.WeightRTT, m.Value/ScaleRTTMS)
	}
	if m := candidate.JitterMS; m.Valid && validNumber(m.Value) && m.Value >= 0 {
		add(p.WeightJitter, m.Value/ScaleJitterMS)
	}
	if m := candidate.Loss; m.Valid && validNumber(m.Value) && m.Value >= 0 {
		add(p.WeightLoss, clamp01(m.Value)/ScaleLoss)
	}
	if m := candidate.Goodput; p.WeightGoodput > 0 && m.Valid && validNumber(m.Value) &&
		m.Value >= 0 && hasRequired && validNumber(requiredGoodput) && requiredGoodput > 0 {
		add(p.WeightGoodput, 1-clamp01(m.Value/requiredGoodput))
	}
	if m := candidate.OpenErrors; m.Valid && validNumber(m.Value) && m.Value >= 0 {
		add(p.WeightErrors, clamp01(m.Value)/ScaleOpenErrors)
	}
	// RTTBeforeVPN намеренно не участвует: это RTT до VPN, а не до цели.

	if den == 0 {
		return 0, false
	}
	score := 100 * (1 - num/den)
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	return score, true
}

// Candidate — кандидат рейтинга узлов: метрики одного назначения и типа
// пробы, время наблюдения и число качественных отсчётов.
type Candidate struct {
	NodeID          NodeID
	Intent          string // назначение (например, хост/сервис/класс); сравниваются только одинаковые
	ProbeKind       string // тип пробы (пассивная/активная); сравниваются только одинаковые
	ObservedAt      time.Time
	Samples         int // качественных отсчётов
	Metrics         Metrics
	Class           TrafficClass
	RequiredGoodput float64
	HasRequired     bool
	Direct          bool // кандидат — прямой выход (для PreferDirect)
	// Transport — транспорт кандидата (tcp/udp/...). При Profile != nil
	// сравниваются только кандидаты с одинаковыми целями, транспортом и классом.
	Transport string
	// WindowID — идентификатор окна измерений. При RequireWindows несколько
	// вызовов Rank с одним WindowID считаются одним наблюдением.
	WindowID string
}

// RankConfig — параметры Rank. Нулевые числовые поля заменяются значениями
// плана: свежесть 5 мин, ≥5 отсчётов, 3 последовательные оценки, выигрыш
// ≥20% и ≥5 пунктов из 100.
type RankConfig struct {
	Now               time.Time
	MaxAge            time.Duration // свежесть метрик (5 мин)
	MinSamples        int           // минимум качественных отсчётов (5)
	NeededEvaluations int           // последовательных оценок для смены (3)
	MinGainPct        float64       // относительный выигрыш, % (20)
	MinGainAbs        float64       // абсолютный выигрыш, пунктов из 100 (5)
	AllowSwitch       bool          // false — смена запрещена (switch_forbidden)
	PinnedNode        NodeID        // явно закреплённый server: автосмена и уход на direct запрещены
	PreferDirect      bool
	DirectHealthy     bool
	// SpeedCriteriaMet — подтверждены ли критерии раздела 6 для смены по
	// скорости (деградация/выигрыш ≥25%/минимальный уровень профиля).
	// Если кандидат выигрывает за счёт большей скорости и флаг false, смена
	// не выполняется (speed_not_confirmed).
	SpeedCriteriaMet bool
	// State — память гистерезиса (3 последовательные оценки). Без неё смена
	// невозможна: Rank консервативно оставляет текущий путь.
	State *RankState
	// Profile — валидируемый профиль качества (план §3 п.6). nil — прежняя
	// оценка Score/PenaltyFor; иначе сравнение через ScoreProfile на общем
	// подмножестве метрик одинаковых целей, транспорта и класса.
	Profile *QualityProfile
	// RequireWindows — смена считается по разным WindowID кандидата-
	// претендента: один и тот же WindowID — одно наблюдение.
	RequireWindows bool
	// Degraded — подтверждённое падение скорости: порог выигрыша
	// MinGainPctDegraded (по умолчанию 25%), а претендент обязан иметь
	// goodput не ниже минимума класса (ClassMinGoodput, иначе MinProfileGoodput).
	Degraded           bool
	MinGainPctDegraded float64 // 0 → 25
	ClassMinGoodput    float64 // 0 → MinProfileGoodput(класс), байт/с
}

// RankState — память последовательных оценок Rank между вызовами.
type RankState struct {
	current    NodeID
	challenger NodeID
	streak     int
	// windows — WindowID, уже учтённые для текущего претендента при
	// RequireWindows: разные окна добавляют последовательные оценки.
	windows map[string]struct{}
}

// NewRankState создаёт память гистерезиса Rank.
func NewRankState() *RankState { return &RankState{} }

// Clone returns an independent copy for read-only ranking simulations.
func (r *RankState) Clone() *RankState {
	if r == nil {
		return &RankState{}
	}
	out := &RankState{current: r.current, challenger: r.challenger, streak: r.streak}
	if len(r.windows) > 0 {
		out.windows = make(map[string]struct{}, len(r.windows))
		for k := range r.windows {
			out.windows[k] = struct{}{}
		}
	}
	return out
}

func (r *RankConfig) normalize() {
	if r.MaxAge <= 0 {
		r.MaxAge = 5 * time.Minute
	}
	if r.MinSamples <= 0 {
		r.MinSamples = 5
	}
	if r.NeededEvaluations <= 0 {
		r.NeededEvaluations = 3
	}
	if r.MinGainPct <= 0 {
		r.MinGainPct = 20
	}
	if r.MinGainAbs <= 0 {
		r.MinGainAbs = 5
	}
	if r.MinGainPctDegraded <= 0 {
		r.MinGainPctDegraded = 25
	}
}

func candidateFresh(c *Candidate, cfg *RankConfig) bool {
	if c.ObservedAt.IsZero() {
		return false
	}
	age := cfg.Now.Sub(c.ObservedAt)
	return age >= -time.Second && age <= cfg.MaxAge
}

func candidateEligible(c *Candidate, cfg *RankConfig) bool {
	return c.NodeID != "" && c.Samples >= cfg.MinSamples && candidateFresh(c, cfg)
}

func sameGroup(a, b *Candidate) bool {
	if a.Intent != b.Intent || a.ProbeKind != b.ProbeKind {
		return false
	}
	return metricSetKey(a.Metrics) == metricSetKey(b.Metrics)
}

// Rank выбирает узел для назначения.
//
// Правила (§7): сравниваются только кандидаты с общим набором метрик одного
// назначения (Intent) и типа пробы (ProbeKind), свежие (≤ MaxAge) и с не
// менее MinSamples качественными отсчётами. Неуверенность — оставить
// рабочий путь. Первый выбор — лучший по оценке, при равенстве стабильный
// порядок кандидатов (порядок среза). При равенстве с текущим — остаётся
// текущий узел. Обычная оптимизация требует NeededEvaluations (3)
// последовательных оценок и выигрыша ≥20% И ≥5 пунктов из 100. Меньший
// штраф лучше, поэтому сравниваются оценки Score (больше — лучше).
// Скорость: при HasRequired/весе goodput смена, выигранная за счёт большей
// скорости, дополнительно требует SpeedCriteriaMet.
//
// Возвращает победителя (при отказе от смены — текущий узел), признак смены
// и причину. Причины отказа: switch_forbidden, pinned, pinned_unavailable,
// prefer_direct, insufficient_confidence, not_comparable, below_threshold,
// speed_not_confirmed, hysteresis, tie, current_best.
func Rank(current NodeID, candidates []Candidate, cfg RankConfig) (NodeID, bool, string) {
	cfg.normalize()

	// Явно закреплённый узел: автоматическая замена и уход на direct запрещены.
	if cfg.PinnedNode != "" {
		if current == cfg.PinnedNode {
			return current, false, "pinned"
		}
		for i := range candidates {
			c := &candidates[i]
			if c.NodeID == cfg.PinnedNode {
				if candidateEligible(c, &cfg) {
					return cfg.PinnedNode, true, "pinned"
				}
				break
			}
		}
		return current, false, "pinned_unavailable"
	}

	if !cfg.AllowSwitch {
		return current, false, "switch_forbidden"
	}

	if cfg.Profile != nil {
		return rankWithProfile(current, candidates, &cfg)
	}

	// Первый выбор: лучший по оценке среди допустимых, равенство — порядок среза.
	if current == "" {
		var ref *Candidate
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, &cfg) {
				ref = c
				break
			}
		}
		if ref == nil {
			return "", false, "insufficient_confidence"
		}
		if cfg.PreferDirect && cfg.DirectHealthy {
			for i := range candidates {
				c := &candidates[i]
				if candidateEligible(c, &cfg) && c.Direct && sameGroup(c, ref) {
					return c.NodeID, true, "prefer_direct"
				}
			}
		}
		group := make([]*Candidate, 0, len(candidates))
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, &cfg) && sameGroup(c, ref) {
				group = append(group, c)
			}
		}
		req, hasReq := requiredFor(group, &cfg)
		bestNode := NodeID("")
		bestScore := -1.0
		for _, c := range group {
			sc, ok := Score(c.Metrics, req, hasReq, classOf(c, &cfg))
			if !ok {
				continue
			}
			if bestNode == "" || sc > bestScore {
				bestNode, bestScore = c.NodeID, sc
			}
		}
		if bestNode == "" {
			return "", false, "insufficient_confidence"
		}
		return bestNode, true, "first_choice"
	}

	// Текущий узел должен быть в кандидатах и быть уверенным.
	var cur *Candidate
	for i := range candidates {
		if candidates[i].NodeID == current {
			cur = &candidates[i]
			break
		}
	}
	if cur == nil || !candidateEligible(cur, &cfg) {
		return current, false, "insufficient_confidence"
	}

	// Предпочитать прямой выход, пока он исправен и удовлетворяет требованиям.
	if cfg.PreferDirect && cfg.DirectHealthy {
		if cur.Direct {
			return current, false, "prefer_direct"
		}
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, &cfg) && c.Direct && sameGroup(c, cur) {
				return c.NodeID, true, "prefer_direct"
			}
		}
	}

	// Сравниваем только общий набор метрик одного назначения и типа пробы.
	group := make([]*Candidate, 0, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		if candidateEligible(c, &cfg) && sameGroup(c, cur) {
			group = append(group, c)
		}
	}
	req, hasReq := requiredFor(group, &cfg)
	class := classOf(cur, &cfg)
	curScore, curOK := Score(cur.Metrics, req, hasReq, class)
	if !curOK {
		return current, false, "insufficient_confidence"
	}
	bestNode := NodeID("")
	bestScore := -1.0
	var best *Candidate
	for _, c := range group {
		sc, ok := Score(c.Metrics, req, hasReq, class)
		if !ok {
			continue
		}
		// Строго больше: при равенстве побеждает стоящий раньше в срезе,
		// а равенство с текущим ниже сохраняет текущий узел.
		if bestNode == "" || sc > bestScore {
			bestNode = c.NodeID
			bestScore = sc
			best = c
		}
	}
	if bestNode == "" {
		return current, false, "insufficient_confidence"
	}
	if bestNode == current {
		resetStreak(&cfg, current, "")
		return current, false, "current_best"
	}
	if bestScore < curScore {
		resetStreak(&cfg, current, "")
		return current, false, "current_best"
	}
	if bestScore == curScore {
		// При равенстве сохранять текущий узел.
		resetStreak(&cfg, current, "")
		return current, false, "tie"
	}

	gainAbs := bestScore - curScore
	gainPct := 100.0
	if curScore > 0 {
		gainPct = gainAbs / curScore * 100
	}
	if gainAbs < cfg.MinGainAbs || gainPct < cfg.MinGainPct {
		resetStreak(&cfg, current, "")
		return current, false, "below_threshold"
	}

	// Смена из-за скорости требует критериев раздела 6.
	p := PenaltyFor(class)
	if p.WeightGoodput > 0 && cur.Metrics.Goodput.Valid && best.Metrics.Goodput.Valid &&
		best.Metrics.Goodput.Value > cur.Metrics.Goodput.Value && !cfg.SpeedCriteriaMet {
		resetStreak(&cfg, current, "")
		return current, false, "speed_not_confirmed"
	}

	// Гистерезис: три последовательные оценки одного и того же challenger
	// (при RequireWindows — три разных WindowID).
	if !advanceStreak(&cfg, current, bestNode, best.WindowID) {
		return current, false, "hysteresis"
	}
	return bestNode, true, "optimization"
}

// advanceStreak учитывает очередную оценку претендента. При RequireWindows
// одно и то же окно (WindowID) считается одним наблюдением: повтор того же
// окна шаг не добавляет, пустой WindowID не засчитывается. Возвращает true,
// когда накоплено NeededEvaluations наблюдений (счётчик сбрасывается).
func advanceStreak(cfg *RankConfig, current, challenger NodeID, windowID string) bool {
	if cfg.State == nil {
		return false
	}
	st := cfg.State
	if st.current != current || st.challenger != challenger {
		st.current = current
		st.challenger = challenger
		st.streak = 0
		st.windows = nil
	}
	if cfg.RequireWindows {
		if windowID == "" {
			return false
		}
		if st.windows == nil {
			st.windows = make(map[string]struct{}, cfg.NeededEvaluations)
		}
		if _, seen := st.windows[windowID]; seen {
			return false
		}
		st.windows[windowID] = struct{}{}
	}
	st.streak++
	if st.streak < cfg.NeededEvaluations {
		return false
	}
	st.challenger = ""
	st.streak = 0
	st.windows = nil
	return true
}

func resetStreak(cfg *RankConfig, current, challenger NodeID) {
	if cfg.State == nil {
		return
	}
	cfg.State.current = current
	cfg.State.challenger = challenger
	cfg.State.streak = 0
	cfg.State.windows = nil
}

// sameProfileGroup — сравнимость кандидатов при Profile != nil: одинаковые
// назначение, тип пробы, транспорт и класс трафика (план §3 п.6).
func sameProfileGroup(a, b *Candidate, cfg *RankConfig) bool {
	if a.Intent != b.Intent || a.ProbeKind != b.ProbeKind || a.Transport != b.Transport {
		return false
	}
	return classOf(a, cfg) == classOf(b, cfg)
}

// rankWithProfile — ветка Rank при заданном Profile: сравнение через
// ScoreProfile на общем подмножестве метрик (ScoreGroup). Недостаток данных
// и несравнимость оставляют текущий выход (insufficient_confidence /
// not_comparable), равенство — tie/current_best.
func rankWithProfile(current NodeID, candidates []Candidate, cfg *RankConfig) (NodeID, bool, string) {
	if current == "" {
		var ref *Candidate
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, cfg) {
				ref = c
				break
			}
		}
		if ref == nil {
			return "", false, "insufficient_confidence"
		}
		if cfg.PreferDirect && cfg.DirectHealthy {
			for i := range candidates {
				c := &candidates[i]
				if candidateEligible(c, cfg) && c.Direct && sameProfileGroup(c, ref, cfg) {
					return c.NodeID, true, "prefer_direct"
				}
			}
		}
		class := classOf(ref, cfg)
		group := make([]*Candidate, 0, len(candidates))
		metrics := make([]Metrics, 0, len(candidates))
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, cfg) && sameProfileGroup(c, ref, cfg) {
				group = append(group, c)
				metrics = append(metrics, c.Metrics)
			}
		}
		scores, common, ok := ScoreGroup(metrics, class, *cfg.Profile)
		if common == 0 {
			return "", false, "not_comparable"
		}
		if !ok {
			return "", false, "insufficient_confidence"
		}
		bestNode := NodeID("")
		bestScore := -1.0
		for i, c := range group {
			if bestNode == "" || scores[i] > bestScore {
				bestNode, bestScore = c.NodeID, scores[i]
			}
		}
		if bestNode == "" {
			return "", false, "insufficient_confidence"
		}
		return bestNode, true, "first_choice"
	}

	var cur *Candidate
	for i := range candidates {
		if candidates[i].NodeID == current {
			cur = &candidates[i]
			break
		}
	}
	if cur == nil || !candidateEligible(cur, cfg) {
		return current, false, "insufficient_confidence"
	}

	if cfg.PreferDirect && cfg.DirectHealthy {
		if cur.Direct {
			return current, false, "prefer_direct"
		}
		for i := range candidates {
			c := &candidates[i]
			if candidateEligible(c, cfg) && c.Direct && sameProfileGroup(c, cur, cfg) {
				return c.NodeID, true, "prefer_direct"
			}
		}
	}

	class := classOf(cur, cfg)
	cp, found := ProfileClass(*cfg.Profile, class)
	if !found {
		resetStreak(cfg, current, "")
		return current, false, "not_comparable"
	}
	// Собственная достаточность текущего: иначе недостаток доказательств.
	if _, curOK, _ := ScoreProfile(cur.Metrics, cp); !curOK {
		resetStreak(cfg, current, "")
		return current, false, "insufficient_confidence"
	}
	group := make([]*Candidate, 0, len(candidates))
	metrics := make([]Metrics, 0, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		if candidateEligible(c, cfg) && sameProfileGroup(c, cur, cfg) {
			group = append(group, c)
			metrics = append(metrics, c.Metrics)
		}
	}
	if len(group) <= 1 {
		resetStreak(cfg, current, "")
		return current, false, "current_best"
	}
	scores, common, groupOK := ScoreGroup(metrics, class, *cfg.Profile)
	if common == 0 || !groupOK {
		// Общее подмножество метрик не покрывает Required класса —
		// кандидаты несравнимы, текущий выход сохраняется.
		resetStreak(cfg, current, "")
		return current, false, "not_comparable"
	}
	curScore := 0.0
	bestNode := NodeID("")
	bestScore := -1.0
	var best *Candidate
	for i, c := range group {
		if c.NodeID == current {
			curScore = scores[i]
		}
		if bestNode == "" || scores[i] > bestScore {
			bestNode, bestScore, best = c.NodeID, scores[i], c
		}
	}
	if bestNode == current || bestScore < curScore {
		resetStreak(cfg, current, "")
		return current, false, "current_best"
	}
	if bestScore == curScore {
		resetStreak(cfg, current, "")
		return current, false, "tie"
	}

	gainAbs := bestScore - curScore
	gainPct := 100.0
	if curScore > 0 {
		gainPct = gainAbs / curScore * 100
	}
	minPct := cfg.MinGainPct
	if cfg.Degraded {
		minPct = cfg.MinGainPctDegraded
	}
	if gainAbs < cfg.MinGainAbs || gainPct < minPct {
		resetStreak(cfg, current, "")
		return current, false, "below_threshold"
	}

	if cfg.Degraded {
		// Подтверждённое падение скорости: претендент обязан иметь goodput
		// не ниже минимума класса (ClassMinGoodput, иначе MinProfileGoodput).
		minGP := cfg.ClassMinGoodput
		if minGP <= 0 {
			minGP = MinProfileGoodput(class)
		}
		gp := best.Metrics.Goodput
		if !gp.Valid || !validNumber(gp.Value) || gp.Value < minGP {
			resetStreak(cfg, current, "")
			return current, false, "insufficient_confidence"
		}
	} else if cp.WeightGoodput > 0 && cur.Metrics.Goodput.Valid && best.Metrics.Goodput.Valid &&
		validNumber(cur.Metrics.Goodput.Value) && validNumber(best.Metrics.Goodput.Value) &&
		best.Metrics.Goodput.Value > cur.Metrics.Goodput.Value && !cfg.SpeedCriteriaMet {
		resetStreak(cfg, current, "")
		return current, false, "speed_not_confirmed"
	}

	if !advanceStreak(cfg, current, bestNode, best.WindowID) {
		return current, false, "hysteresis"
	}
	return bestNode, true, "optimization"
}

func classOf(c *Candidate, cfg *RankConfig) TrafficClass {
	if c.Class != "" {
		return c.Class
	}
	return ClassGeneral
}

// requiredFor вычисляет общую требуемую скорость для группы сравнения:
// явная требуемая скорость текущего кандидата, иначе лучший сопоставимый
// устойчивый goodput группы.
func requiredFor(group []*Candidate, cfg *RankConfig) (float64, bool) {
	_ = cfg
	req := 0.0
	has := false
	for _, c := range group {
		if c.HasRequired && c.RequiredGoodput > 0 && c.RequiredGoodput > req {
			req = c.RequiredGoodput
			has = true
		}
	}
	if has {
		return req, true
	}
	best := -1.0
	for _, c := range group {
		if c.Metrics.Goodput.Valid && c.Metrics.Goodput.Value > best {
			best = c.Metrics.Goodput.Value
		}
	}
	if best > 0 {
		return best, true
	}
	return 0, false
}
