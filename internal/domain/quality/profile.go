package quality

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// MetricSet — битовый набор достоверных метрик наблюдения. Биты совпадают с
// metricSetKey: RTT, jitter, потери, goodput, ошибки открытия. RTTBeforeVPN
// в набор не входит: он не сопоставим с RTT до цели.
type MetricSet uint8

const (
	MetricRTT MetricSet = 1 << iota
	MetricJitter
	MetricLoss
	MetricGoodput
	MetricOpenErrors

	allMetrics = MetricRTT | MetricJitter | MetricLoss | MetricGoodput | MetricOpenErrors
)

var metricNames = []struct {
	bit  MetricSet
	name string
}{
	{MetricRTT, "rtt"},
	{MetricJitter, "jitter"},
	{MetricLoss, "loss"},
	{MetricGoodput, "goodput"},
	{MetricOpenErrors, "errors"},
}

// Has сообщает, что в наборе присутствуют все биты m. Пустое m → false.
func (s MetricSet) Has(m MetricSet) bool {
	return m != 0 && s&m == m
}

// Count — число метрик в наборе.
func (s MetricSet) Count() int {
	n := 0
	for b := MetricSet(1); b != 0 && b <= MetricOpenErrors; b <<= 1 {
		if s&b != 0 {
			n++
		}
	}
	return n
}

// String — канонические имена метрик через «+» (пустой набор — "none").
func (s MetricSet) String() string {
	if s == 0 {
		return "none"
	}
	parts := make([]string, 0, len(metricNames))
	for _, mn := range metricNames {
		if s&mn.bit != 0 {
			parts = append(parts, mn.name)
		}
	}
	return strings.Join(parts, "+")
}

func parseMetricName(name string) (MetricSet, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "rtt":
		return MetricRTT, true
	case "jitter":
		return MetricJitter, true
	case "loss":
		return MetricLoss, true
	case "goodput":
		return MetricGoodput, true
	case "errors", "open_errors", "openerrors":
		return MetricOpenErrors, true
	default:
		return 0, false
	}
}

// RequiredData — требование к набору достоверных метрик класса (план §3 п.6).
// Каждый набор из AnyOf должен присутствовать целиком (достаточно любого из
// них, если список не пуст); MinMetrics — минимум метрик в наборе.
type RequiredData struct {
	AnyOf      []MetricSet
	MinMetrics int
}

// satisfied проверяет, что набор used удовлетворяет требованию.
func (r RequiredData) satisfied(used MetricSet) bool {
	if used == 0 {
		return false
	}
	if len(r.AnyOf) > 0 {
		any := false
		for _, s := range r.AnyOf {
			if used.Has(s) {
				any = true
				break
			}
		}
		if !any {
			return false
		}
	}
	if r.MinMetrics > 0 && used.Count() < r.MinMetrics {
		return false
	}
	return true
}

// ClassProfile — веса и плохие пороги одной метрики класса трафика.
// Оценка метрики: 100 × clamp(1 − значение / плохой порог, 0, 1), для
// goodput — 100 × min(1, goodput / GoodputGoalBps). Вес 0 исключает метрику.
type ClassProfile struct {
	Class          TrafficClass
	WeightRTT      float64
	WeightJitter   float64
	WeightLoss     float64
	WeightGoodput  float64
	WeightErrors   float64
	BadRTTMS       float64
	BadJitterMS    float64
	BadLoss        float64
	BadOpenErrors  float64
	GoodputGoalBps float64
	Required       RequiredData
}

// QualityProfile — валидируемый профиль качества по классам трафика.
type QualityProfile struct {
	Version int
	Classes map[TrafficClass]ClassProfile
}

// DefaultProfile — профиль по умолчанию (план §3 п.6, утверждаемые пороги).
func DefaultProfile() QualityProfile {
	return QualityProfile{
		Version: 1,
		Classes: map[TrafficClass]ClassProfile{
			ClassRealtime: {
				Class:          ClassRealtime,
				WeightRTT:      40,
				WeightJitter:   30,
				WeightLoss:     30,
				BadRTTMS:       160,
				BadJitterMS:    60,
				BadLoss:        0.05,
				BadOpenErrors:  0.2,
				GoodputGoalBps: 0,
				Required: RequiredData{
					AnyOf:      []MetricSet{MetricRTT | MetricJitter, MetricRTT | MetricLoss},
					MinMetrics: 2,
				},
			},
			ClassBulk: {
				Class:          ClassBulk,
				WeightRTT:      10,
				WeightJitter:   5,
				WeightLoss:     15,
				WeightGoodput:  70,
				BadRTTMS:       300,
				BadJitterMS:    80,
				BadLoss:        0.03,
				BadOpenErrors:  0.2,
				GoodputGoalBps: 1 << 20,
				Required: RequiredData{
					AnyOf:      []MetricSet{MetricGoodput},
					MinMetrics: 1,
				},
			},
			ClassGeneral: {
				Class:          ClassGeneral,
				WeightRTT:      30,
				WeightJitter:   15,
				WeightLoss:     25,
				WeightGoodput:  30,
				BadRTTMS:       200,
				BadJitterMS:    80,
				BadLoss:        0.05,
				BadOpenErrors:  0.2,
				GoodputGoalBps: 256 << 10,
				// Общий класс — сводная оценка: достаточно хотя бы одной
				// достоверной взвешенной метрики (например, TCP-замер даёт
				// только goodput); веса перенормируются на used.
				Required: RequiredData{
					MinMetrics: 1,
				},
			},
		},
	}
}

// ProfileClass возвращает профиль класса; отсутствующий класс → false.
func ProfileClass(p QualityProfile, c TrafficClass) (ClassProfile, bool) {
	cp, ok := p.Classes[c]
	return cp, ok
}

func classWeightedCount(cp ClassProfile) int {
	n := 0
	for _, w := range []float64{cp.WeightRTT, cp.WeightJitter, cp.WeightLoss, cp.WeightGoodput, cp.WeightErrors} {
		if w > 0 {
			n++
		}
	}
	return n
}

func classWeightSet(cp ClassProfile) MetricSet {
	var s MetricSet
	if cp.WeightRTT > 0 {
		s |= MetricRTT
	}
	if cp.WeightJitter > 0 {
		s |= MetricJitter
	}
	if cp.WeightLoss > 0 {
		s |= MetricLoss
	}
	if cp.WeightGoodput > 0 {
		s |= MetricGoodput
	}
	if cp.WeightErrors > 0 {
		s |= MetricOpenErrors
	}
	return s
}

// ValidateProfile проверяет профиль: версия 1, классы известны, веса
// конечны и неотрицательны, при весе > 0 порог > 0 (и цель goodput > 0),
// сумма весов > 0, Required непуст и ссылается только на метрики с весом > 0.
func ValidateProfile(p QualityProfile) error {
	if p.Version != 1 {
		return fmt.Errorf("quality profile: unsupported version %d", p.Version)
	}
	if len(p.Classes) == 0 {
		return errors.New("quality profile: no classes")
	}
	def := DefaultProfile()
	for class, cp := range p.Classes {
		if _, known := def.Classes[class]; !known {
			return fmt.Errorf("quality profile: unknown class %q", class)
		}
		if cp.Class != "" && cp.Class != class {
			return fmt.Errorf("quality profile: class %q has mismatched Class %q", class, cp.Class)
		}
		weights := []struct {
			name string
			w    float64
		}{
			{"rtt", cp.WeightRTT}, {"jitter", cp.WeightJitter}, {"loss", cp.WeightLoss},
			{"goodput", cp.WeightGoodput}, {"errors", cp.WeightErrors},
		}
		sum := 0.0
		for _, it := range weights {
			if !validNumber(it.w) || it.w < 0 {
				return fmt.Errorf("quality profile: class %q: invalid weight %s=%v", class, it.name, it.w)
			}
			sum += it.w
		}
		if sum <= 0 {
			return fmt.Errorf("quality profile: class %q: sum of weights must be > 0", class)
		}
		bads := []struct {
			name string
			v    float64
		}{
			{"bad_rtt_ms", cp.BadRTTMS}, {"bad_jitter_ms", cp.BadJitterMS},
			{"bad_loss", cp.BadLoss}, {"bad_open_errors", cp.BadOpenErrors},
		}
		for _, b := range bads {
			if !validNumber(b.v) || b.v <= 0 {
				return fmt.Errorf("quality profile: class %q: %s must be > 0", class, b.name)
			}
		}
		if !validNumber(cp.GoodputGoalBps) || cp.GoodputGoalBps < 0 {
			return fmt.Errorf("quality profile: class %q: invalid goodput_goal_bps %v", class, cp.GoodputGoalBps)
		}
		if cp.WeightGoodput > 0 && cp.GoodputGoalBps <= 0 {
			return fmt.Errorf("quality profile: class %q: goodput_goal_bps must be > 0 when goodput has weight", class)
		}
		req := cp.Required
		if len(req.AnyOf) == 0 && req.MinMetrics <= 0 {
			return fmt.Errorf("quality profile: class %q: required is empty", class)
		}
		if req.MinMetrics < 0 {
			return fmt.Errorf("quality profile: class %q: min_metrics must be >= 0", class)
		}
		if req.MinMetrics > classWeightedCount(cp) {
			return fmt.Errorf("quality profile: class %q: min_metrics %d exceeds weighted metrics", class, req.MinMetrics)
		}
		weighted := classWeightSet(cp)
		for _, s := range req.AnyOf {
			if s == 0 {
				return fmt.Errorf("quality profile: class %q: required any_of contains empty set", class)
			}
			if s&^weighted != 0 {
				return fmt.Errorf("quality profile: class %q: required set %s uses metric without weight", class, s)
			}
		}
	}
	return nil
}

// ParseProfile разбирает профиль из JSON-настроек (map[string]any; также
// принимает []byte/string/json.RawMessage). Отсутствующие поля и классы
// берутся из DefaultProfile; неизвестный класс или версия — ошибка.
//
// Имена полей класса: weight_rtt, weight_jitter, weight_loss,
// weight_goodput, weight_errors, bad_rtt_ms, bad_jitter_ms, bad_loss,
// bad_open_errors, goodput_goal_bps, required{any_of, min_metrics};
// допускаются и Go-имена (WeightRTT, BadRTTMS, ...). Элемент any_of —
// строка «rtt|jitter» (разделители | + , пробел), список имён или маска.
func ParseProfile(raw any) (QualityProfile, error) {
	def := DefaultProfile()
	if raw == nil {
		return def, nil
	}
	switch v := raw.(type) {
	case []byte:
		var m any
		if err := json.Unmarshal(v, &m); err != nil {
			return QualityProfile{}, fmt.Errorf("quality profile: %w", err)
		}
		return ParseProfile(m)
	case json.RawMessage:
		return ParseProfile([]byte(v))
	case string:
		return ParseProfile([]byte(v))
	case QualityProfile:
		return v, ValidateProfile(v)
	}
	root, ok := raw.(map[string]any)
	if !ok {
		return QualityProfile{}, fmt.Errorf("quality profile: expected object, got %T", raw)
	}
	out := QualityProfile{Version: 1, Classes: map[TrafficClass]ClassProfile{}}
	for k, v := range def.Classes {
		out.Classes[k] = cloneClassProfile(v)
	}
	if v, ok := pickField(root, "version", "Version"); ok && v != nil {
		f, ok := toFloat(v)
		if !ok || f != math.Trunc(f) {
			return QualityProfile{}, fmt.Errorf("quality profile: invalid version %v", v)
		}
		if int(f) != 1 {
			return QualityProfile{}, fmt.Errorf("quality profile: unsupported version %v", v)
		}
	}
	if v, ok := pickField(root, "classes", "Classes"); ok && v != nil {
		classes, ok := v.(map[string]any)
		if !ok {
			return QualityProfile{}, fmt.Errorf("quality profile: classes must be object, got %T", v)
		}
		for name, cv := range classes {
			class := TrafficClass(strings.ToLower(strings.TrimSpace(name)))
			base, known := def.Classes[class]
			if !known {
				return QualityProfile{}, fmt.Errorf("quality profile: unknown class %q", name)
			}
			cm, ok := cv.(map[string]any)
			if !ok {
				return QualityProfile{}, fmt.Errorf("quality profile: class %q must be object, got %T", name, cv)
			}
			cp, err := parseClassProfile(class, base, cm)
			if err != nil {
				return QualityProfile{}, err
			}
			out.Classes[class] = cp
		}
	}
	if err := ValidateProfile(out); err != nil {
		return QualityProfile{}, err
	}
	return out, nil
}

func cloneClassProfile(cp ClassProfile) ClassProfile {
	cp.Required.AnyOf = append([]MetricSet(nil), cp.Required.AnyOf...)
	return cp
}

func parseClassProfile(class TrafficClass, base ClassProfile, m map[string]any) (ClassProfile, error) {
	cp := cloneClassProfile(base)
	cp.Class = class
	weights := []struct {
		keys []string
		dst  *float64
		name string
	}{
		{[]string{"weight_rtt", "WeightRTT"}, &cp.WeightRTT, "weight_rtt"},
		{[]string{"weight_jitter", "WeightJitter"}, &cp.WeightJitter, "weight_jitter"},
		{[]string{"weight_loss", "WeightLoss"}, &cp.WeightLoss, "weight_loss"},
		{[]string{"weight_goodput", "WeightGoodput"}, &cp.WeightGoodput, "weight_goodput"},
		{[]string{"weight_errors", "WeightErrors"}, &cp.WeightErrors, "weight_errors"},
		{[]string{"bad_rtt_ms", "BadRTTMS"}, &cp.BadRTTMS, "bad_rtt_ms"},
		{[]string{"bad_jitter_ms", "BadJitterMS"}, &cp.BadJitterMS, "bad_jitter_ms"},
		{[]string{"bad_loss", "BadLoss"}, &cp.BadLoss, "bad_loss"},
		{[]string{"bad_open_errors", "BadOpenErrors"}, &cp.BadOpenErrors, "bad_open_errors"},
		{[]string{"goodput_goal_bps", "GoodputGoalBps"}, &cp.GoodputGoalBps, "goodput_goal_bps"},
	}
	for _, w := range weights {
		v, ok := pickField(m, w.keys...)
		if !ok || v == nil {
			continue
		}
		f, ok := toFloat(v)
		if !ok {
			return ClassProfile{}, fmt.Errorf("quality profile: class %q: %s must be a number, got %T", class, w.name, v)
		}
		*w.dst = f
	}
	if v, ok := pickField(m, "required", "Required"); ok && v != nil {
		rm, ok := v.(map[string]any)
		if !ok {
			return ClassProfile{}, fmt.Errorf("quality profile: class %q: required must be object, got %T", class, v)
		}
		if av, ok := pickField(rm, "any_of", "AnyOf"); ok && av != nil {
			sets, err := parseAnyOf(class, av)
			if err != nil {
				return ClassProfile{}, err
			}
			cp.Required.AnyOf = sets
		}
		if mv, ok := pickField(rm, "min_metrics", "MinMetrics"); ok && mv != nil {
			f, ok := toFloat(mv)
			if !ok || f != math.Trunc(f) {
				return ClassProfile{}, fmt.Errorf("quality profile: class %q: invalid min_metrics %v", class, mv)
			}
			cp.Required.MinMetrics = int(f)
		}
	}
	return cp, nil
}

func parseAnyOf(class TrafficClass, v any) ([]MetricSet, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("quality profile: class %q: required.any_of must be array, got %T", class, v)
	}
	out := make([]MetricSet, 0, len(list))
	for _, item := range list {
		s, err := parseMetricSet(class, item)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func parseMetricSet(class TrafficClass, item any) (MetricSet, error) {
	switch v := item.(type) {
	case string:
		var s MetricSet
		fields := strings.FieldsFunc(v, func(r rune) bool {
			return r == '|' || r == '+' || r == ',' || r == ' ' || r == '\t'
		})
		if len(fields) == 0 {
			return 0, fmt.Errorf("quality profile: class %q: empty required metric set", class)
		}
		for _, f := range fields {
			bit, ok := parseMetricName(f)
			if !ok {
				return 0, fmt.Errorf("quality profile: class %q: unknown metric %q", class, f)
			}
			s |= bit
		}
		return s, nil
	case []any:
		var s MetricSet
		if len(v) == 0 {
			return 0, fmt.Errorf("quality profile: class %q: empty required metric set", class)
		}
		for _, it := range v {
			bit, err := parseMetricSet(class, it)
			if err != nil {
				return 0, err
			}
			s |= bit
		}
		return s, nil
	default:
		if f, ok := toFloat(item); ok {
			if f <= 0 || f != math.Trunc(f) || f > float64(allMetrics) {
				return 0, fmt.Errorf("quality profile: class %q: invalid required metric mask %v", class, item)
			}
			return MetricSet(int(f)), nil
		}
		return 0, fmt.Errorf("quality profile: class %q: invalid required metric set %T", class, item)
	}
}

func pickField(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

func toFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case int32:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint64:
		f = float64(n)
	case uint32:
		f = float64(n)
	case json.Number:
		g, err := n.Float64()
		if err != nil {
			return 0, false
		}
		f = g
	default:
		return 0, false
	}
	if !validNumber(f) {
		return 0, false
	}
	return f, true
}

// metricValueOK — значение метрики пригодно для оценки: измерено, конечно,
// неотрицательно. RTTBeforeVPN не рассматривается.
func metricValueOK(m Metric) bool {
	return m.Valid && validNumber(m.Value) && m.Value >= 0
}

func validMetricSet(m Metrics) MetricSet {
	var s MetricSet
	if metricValueOK(m.RTTMS) {
		s |= MetricRTT
	}
	if metricValueOK(m.JitterMS) {
		s |= MetricJitter
	}
	if metricValueOK(m.Loss) {
		s |= MetricLoss
	}
	if metricValueOK(m.Goodput) {
		s |= MetricGoodput
	}
	if metricValueOK(m.OpenErrors) {
		s |= MetricOpenErrors
	}
	return s
}

func classWeight(cp ClassProfile, bit MetricSet) float64 {
	switch bit {
	case MetricRTT:
		return cp.WeightRTT
	case MetricJitter:
		return cp.WeightJitter
	case MetricLoss:
		return cp.WeightLoss
	case MetricGoodput:
		return cp.WeightGoodput
	case MetricOpenErrors:
		return cp.WeightErrors
	}
	return 0
}

// metricQuality — оценка метрики 0..100 по формуле плана: goodput —
// 100 × min(1, goodput / цель); остальные — 100 × clamp(1 − значение / плохой
// порог, 0, 1). ok=false, если метрика непригодна или порог не положителен.
func metricQuality(cp ClassProfile, bit MetricSet, m Metrics) (float64, bool) {
	var val, bad float64
	switch bit {
	case MetricRTT:
		if !metricValueOK(m.RTTMS) || cp.BadRTTMS <= 0 {
			return 0, false
		}
		val, bad = m.RTTMS.Value, cp.BadRTTMS
	case MetricJitter:
		if !metricValueOK(m.JitterMS) || cp.BadJitterMS <= 0 {
			return 0, false
		}
		val, bad = m.JitterMS.Value, cp.BadJitterMS
	case MetricLoss:
		if !metricValueOK(m.Loss) || cp.BadLoss <= 0 {
			return 0, false
		}
		val, bad = m.Loss.Value, cp.BadLoss
	case MetricOpenErrors:
		if !metricValueOK(m.OpenErrors) || cp.BadOpenErrors <= 0 {
			return 0, false
		}
		val, bad = m.OpenErrors.Value, cp.BadOpenErrors
	case MetricGoodput:
		if !metricValueOK(m.Goodput) || cp.GoodputGoalBps <= 0 {
			return 0, false
		}
		return 100 * math.Min(1, m.Goodput.Value/cp.GoodputGoalBps), true
	default:
		return 0, false
	}
	return 100 * clamp01(1-val/bad), true
}

// scoreOver считает взвешенную оценку по метрикам из маски allow с весами
// > 0; веса перенормируются на фактически использованные метрики (used).
func scoreOver(m Metrics, cp ClassProfile, allow MetricSet) (float64, MetricSet) {
	var num, den float64
	var used MetricSet
	for bit := MetricSet(1); bit != 0 && bit <= MetricOpenErrors; bit <<= 1 {
		if allow&bit == 0 {
			continue
		}
		w := classWeight(cp, bit)
		if w <= 0 {
			continue
		}
		q, ok := metricQuality(cp, bit, m)
		if !ok {
			continue
		}
		used |= bit
		num += w * q
		den += w
	}
	if den <= 0 {
		return 0, used
	}
	return num / den, used
}

// ScoreProfile оценивает метрики по профилю класса (план §3 п.6): каждая
// метрика нормируется в 0..100, итог — взвешенное среднее с перенормировкой
// весов на использованные достоверные метрики (used). ok=false, если used не
// удовлетворяет cp.Required (недостаток или несравнимость данных).
func ScoreProfile(m Metrics, cp ClassProfile) (score float64, ok bool, used MetricSet) {
	score, used = scoreOver(m, cp, allMetrics)
	return score, cp.Required.satisfied(used), used
}

// CommonMetrics — пересечение наборов достоверных метрик кандидатов: только
// метрики, измеренные у всех. Пустой список → пустой набор.
func CommonMetrics(cands []Metrics) MetricSet {
	if len(cands) == 0 {
		return 0
	}
	common := validMetricSet(cands[0])
	for _, c := range cands[1:] {
		common &= validMetricSet(c)
	}
	return common
}

// ScoreGroup оценивает кандидатов одного класса на общем подмножестве
// достоверных метрик (CommonMetrics) с весами профиля. scores[i] — оценка
// cands[i] в 0..100; ok=true, только если общее подмножество (с учётом
// положительных весов) удовлетворяет Required класса. If профиль не содержит
// класс или кандидатов нет — ok=false.
func ScoreGroup(cands []Metrics, class TrafficClass, p QualityProfile) (scores []float64, common MetricSet, ok bool) {
	cp, found := ProfileClass(p, class)
	if !found || len(cands) == 0 {
		return nil, 0, false
	}
	common = CommonMetrics(cands)
	if common == 0 {
		return nil, 0, false
	}
	scores = make([]float64, len(cands))
	var used MetricSet
	for i, c := range cands {
		scores[i], used = scoreOver(c, cp, common)
	}
	return scores, common, cp.Required.satisfied(used)
}
