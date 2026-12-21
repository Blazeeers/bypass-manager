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
}

// RankState — память последовательных оценок Rank между вызовами.
type RankState struct {
	current    NodeID
	challenger NodeID
	streak     int
}

// NewRankState создаёт память гистерезиса Rank.
func NewRankState() *RankState { return &RankState{} }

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

	// Гистерезис: три последовательные оценки одного и того же challenger.
	if cfg.State == nil {
		return current, false, "hysteresis"
	}
	st := cfg.State
	if st.current != current || st.challenger != bestNode {
		st.current = current
		st.challenger = bestNode
		st.streak = 0
	}
	st.streak++
	if st.streak < cfg.NeededEvaluations {
		return current, false, "hysteresis"
	}
	st.challenger = ""
	st.streak = 0
	return bestNode, true, "optimization"
}

func resetStreak(cfg *RankConfig, current, challenger NodeID) {
	if cfg.State == nil {
		return
	}
	cfg.State.current = current
	cfg.State.challenger = challenger
	cfg.State.streak = 0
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
