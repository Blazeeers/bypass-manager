package quality

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMetricSetBasics(t *testing.T) {
	if got := MetricRTT | MetricJitter; got.Count() != 2 || !got.Has(MetricRTT) || !got.Has(MetricJitter) {
		t.Fatalf("set %v count=%d", got, got.Count())
	}
	if (MetricRTT | MetricJitter).Has(MetricRTT | MetricLoss) {
		t.Fatal("Has must require all bits")
	}
	if MetricRTT.Has(0) {
		t.Fatal("Has(0) must be false")
	}
	if allMetrics.Count() != 5 {
		t.Fatalf("allMetrics count = %d", allMetrics.Count())
	}
	if s := (MetricRTT | MetricJitter).String(); s != "rtt+jitter" {
		t.Fatalf("String = %q", s)
	}
	if s := MetricSet(0).String(); s != "none" {
		t.Fatalf("empty String = %q", s)
	}
	if s := allMetrics.String(); s != "rtt+jitter+loss+goodput+errors" {
		t.Fatalf("all String = %q", s)
	}
}

func TestDefaultProfileValidAndExact(t *testing.T) {
	p := DefaultProfile()
	if err := ValidateProfile(p); err != nil {
		t.Fatalf("DefaultProfile invalid: %v", err)
	}
	if p.Version != 1 || len(p.Classes) != 3 {
		t.Fatalf("version=%d classes=%d", p.Version, len(p.Classes))
	}
	rt, ok := ProfileClass(p, ClassRealtime)
	if !ok {
		t.Fatal("realtime missing")
	}
	if rt.WeightRTT != 40 || rt.WeightJitter != 30 || rt.WeightLoss != 30 || rt.WeightGoodput != 0 || rt.WeightErrors != 0 {
		t.Errorf("realtime weights = %+v", rt)
	}
	if rt.BadRTTMS != 160 || rt.BadJitterMS != 60 || rt.BadLoss != 0.05 || rt.BadOpenErrors != 0.2 || rt.GoodputGoalBps != 0 {
		t.Errorf("realtime thresholds = %+v", rt)
	}
	if rt.Required.MinMetrics != 2 || len(rt.Required.AnyOf) != 2 ||
		rt.Required.AnyOf[0] != MetricRTT|MetricJitter || rt.Required.AnyOf[1] != MetricRTT|MetricLoss {
		t.Errorf("realtime required = %+v", rt.Required)
	}
	bk, _ := ProfileClass(p, ClassBulk)
	if bk.WeightRTT != 10 || bk.WeightJitter != 5 || bk.WeightLoss != 15 || bk.WeightGoodput != 70 || bk.WeightErrors != 0 {
		t.Errorf("bulk weights = %+v", bk)
	}
	if bk.BadRTTMS != 300 || bk.BadJitterMS != 80 || bk.BadLoss != 0.03 || bk.GoodputGoalBps != 1<<20 {
		t.Errorf("bulk thresholds = %+v", bk)
	}
	if bk.Required.MinMetrics != 1 || len(bk.Required.AnyOf) != 1 || bk.Required.AnyOf[0] != MetricGoodput {
		t.Errorf("bulk required = %+v", bk.Required)
	}
	gn, _ := ProfileClass(p, ClassGeneral)
	if gn.WeightRTT != 30 || gn.WeightJitter != 15 || gn.WeightLoss != 25 || gn.WeightGoodput != 30 || gn.WeightErrors != 0 {
		t.Errorf("general weights = %+v", gn)
	}
	if gn.BadRTTMS != 200 || gn.BadJitterMS != 80 || gn.BadLoss != 0.05 || gn.GoodputGoalBps != 256<<10 {
		t.Errorf("general thresholds = %+v", gn)
	}
	if gn.Required.MinMetrics != 1 || len(gn.Required.AnyOf) != 0 {
		t.Errorf("general required = %+v", gn.Required)
	}
	if _, ok := ProfileClass(p, ClassVoice); ok {
		t.Error("voice must not exist in default profile")
	}
}

func TestScoreProfileFormula(t *testing.T) {
	p := DefaultProfile()
	rt, _ := ProfileClass(p, ClassRealtime)

	// realtime: 80/160 → 50, 30/60 → 50, 0.025/0.05 → 50; веса 40/30/30 → 50.
	m := Metrics{RTTMS: Measured(80), JitterMS: Measured(30), Loss: Measured(0.025)}
	sc, ok, used := ScoreProfile(m, rt)
	if !ok || used != MetricRTT|MetricJitter|MetricLoss {
		t.Fatalf("ok=%v used=%v", ok, used)
	}
	approx(t, "realtime all", sc, 50, 1e-9)

	// RTT и потери без jitter — второе допустимое сочетание required.
	m2 := Metrics{RTTMS: Measured(80), Loss: Measured(0.025)}
	sc, ok, used = ScoreProfile(m2, rt)
	if !ok || used != MetricRTT|MetricLoss {
		t.Fatalf("rtt+loss: ok=%v used=%v", ok, used)
	}
	approx(t, "rtt+loss renormalized", sc, 50, 1e-9)

	// Только RTT — не хватает данных для realtime.
	sc, ok, used = ScoreProfile(Metrics{RTTMS: Measured(80)}, rt)
	if ok || used != MetricRTT {
		t.Fatalf("rtt only: ok=%v used=%v", ok, used)
	}
	approx(t, "rtt only score", sc, 50, 1e-9)

	// Jitter+Loss без RTT — ни одно сочетание required не выполнено.
	if _, ok, _ := ScoreProfile(Metrics{JitterMS: Measured(30), Loss: Measured(0.025)}, rt); ok {
		t.Fatal("jitter+loss must not satisfy realtime required")
	}

	// Goodput с нулевым весом не входит в used и не спасает required.
	if _, ok, used := ScoreProfile(Metrics{RTTMS: Measured(80), Goodput: Measured(1 << 20)}, rt); ok || used != MetricRTT {
		t.Fatalf("zero-weight goodput: ok=%v used=%v", ok, used)
	}
	// RTTBeforeVPN игнорируется.
	if _, _, used := ScoreProfile(Metrics{RTTMS: Measured(80), JitterMS: Measured(30), RTTBeforeVPN: Measured(1)}, rt); used != MetricRTT|MetricJitter {
		t.Fatalf("RTTBeforeVPN leaked into used: %v", used)
	}

	// bulk: 300/300 → 0, 80/80 → 0, 0/0.03 → 100, (1<<19)/(1<<20) → 50;
	// (10·0 + 5·0 + 15·100 + 70·50) / 100 = 50.
	bk, _ := ProfileClass(p, ClassBulk)
	mb := Metrics{RTTMS: Measured(300), JitterMS: Measured(80), Loss: Measured(0), Goodput: Measured(1 << 19)}
	sc, ok, used = ScoreProfile(mb, bk)
	if !ok || used != allMetrics&^MetricOpenErrors {
		t.Fatalf("bulk: ok=%v used=%v", ok, used)
	}
	approx(t, "bulk", sc, 50, 1e-9)

	// bulk без подтверждённого goodput — required не выполнен.
	if _, ok, _ := ScoreProfile(Metrics{RTTMS: Measured(0), Loss: Measured(0)}, bk); ok {
		t.Fatal("bulk without goodput must fail required")
	}
	// goodput выше цели → 100, вес RTT перенормируется на использованные.
	sc, ok, used = ScoreProfile(Metrics{Goodput: Measured(2 << 20)}, bk)
	if !ok || used != MetricGoodput {
		t.Fatalf("goodput only: ok=%v used=%v", ok, used)
	}
	approx(t, "goodput above goal", sc, 100, 1e-9)

	// general: RTT 100/200 → 50, goodput (128<<10)/(256<<10) → 50;
	// (30·50 + 30·50) / 60 = 50. Двух метрик достаточно.
	gn, _ := ProfileClass(p, ClassGeneral)
	mg := Metrics{RTTMS: Measured(100), Goodput: Measured(128 << 10)}
	sc, ok, used = ScoreProfile(mg, gn)
	if !ok || used != MetricRTT|MetricGoodput {
		t.Fatalf("general: ok=%v used=%v", ok, used)
	}
	approx(t, "general two metrics", sc, 50, 1e-9)

	// general: одной взвешенной метрики достаточно (MinMetrics 1) — TCP-замер
	// даёт только goodput; OpenErrors с весом 0 в used не попадает.
	sc, ok, used = ScoreProfile(Metrics{Goodput: Measured(256 << 10)}, gn)
	if !ok || used != MetricGoodput {
		t.Fatalf("general goodput only: ok=%v used=%v", ok, used)
	}
	approx(t, "general goodput only", sc, 100, 1e-9)
	sc, ok, used = ScoreProfile(Metrics{RTTMS: Measured(100)}, gn)
	if !ok || used != MetricRTT {
		t.Fatalf("general rtt only: ok=%v used=%v", ok, used)
	}
	approx(t, "general rtt only renormalized", sc, 50, 1e-9)
	if _, ok, used := ScoreProfile(Metrics{OpenErrors: Measured(0.5)}, gn); ok || used != 0 {
		t.Fatalf("general zero-weight errors only: ok=%v used=%v", ok, used)
	}
	if _, ok, used := ScoreProfile(Metrics{RTTMS: Measured(100), OpenErrors: Measured(0.5)}, gn); !ok || used != MetricRTT {
		t.Fatalf("general zero-weight errors: ok=%v used=%v", ok, used)
	}

	// bulk только RTT: перенормировка на вес RTT, 100·(1−40/300)=86.6667.
	sc, ok, used = ScoreProfile(Metrics{RTTMS: Measured(40)}, bk)
	if ok || used != MetricRTT {
		t.Fatalf("bulk rtt only: ok=%v used=%v", ok, used)
	}
	approx(t, "bulk rtt renormalized", sc, 100*(1-40.0/300.0), 1e-9)

	// Отрицательные/нечисловые значения — отсутствие метрики.
	if _, _, used := ScoreProfile(Metrics{RTTMS: Measured(-1), JitterMS: Measured(math.NaN()), Loss: Measured(0.025)}, rt); used != MetricLoss {
		t.Fatalf("bad numbers must be ignored: used=%v", used)
	}
	// Ошибки выше порога ограничиваются нулём качества.
	// (open errors в профиле по умолчанию веса не имеют — проверяем через bulk-копию)
	bkErr := bk
	bkErr.WeightErrors = 10
	bkErr.Required = RequiredData{AnyOf: []MetricSet{MetricGoodput | MetricOpenErrors}, MinMetrics: 2}
	sc, ok, _ = ScoreProfile(Metrics{Goodput: Measured(1 << 20), OpenErrors: Measured(0.9)}, bkErr)
	if !ok {
		t.Fatal("bulk with errors required must be ok")
	}
	approx(t, "open errors clamp", sc, 100*70.0/80.0, 1e-9)
}

func TestCommonMetricsAndScoreGroup(t *testing.T) {
	if CommonMetrics(nil) != 0 {
		t.Fatal("empty list must give empty common")
	}
	a := Metrics{RTTMS: Measured(80), JitterMS: Measured(30)}
	b := Metrics{RTTMS: Measured(40), JitterMS: Measured(30), Loss: Measured(0.01)}
	if c := CommonMetrics([]Metrics{a, b}); c != MetricRTT|MetricJitter {
		t.Fatalf("common = %v", c)
	}
	bad := Metrics{RTTMS: Measured(math.NaN()), JitterMS: Measured(30)}
	if c := CommonMetrics([]Metrics{a, bad}); c != MetricJitter {
		t.Fatalf("common with NaN = %v", c)
	}

	p := DefaultProfile()
	scores, common, ok := ScoreGroup([]Metrics{a, b}, ClassRealtime, p)
	if !ok || common != MetricRTT|MetricJitter || len(scores) != 2 {
		t.Fatalf("ScoreGroup: ok=%v common=%v scores=%v", ok, common, scores)
	}
	// a: RTT 50, jitter 50 → 50.
	approx(t, "group a", scores[0], 50, 1e-9)
	// b: RTT 40/160 → 75, jitter 50 → (40·75 + 30·50)/70 = 4500/70.
	approx(t, "group b", scores[1], 4500.0/70.0, 1e-9)

	// Общее подмножество RTT (третья метрика только у одного) — realtime не
	// набирает required → несравнимо.
	onlyRTT := Metrics{RTTMS: Measured(40)}
	scores, common, ok = ScoreGroup([]Metrics{a, onlyRTT}, ClassRealtime, p)
	if ok || common != MetricRTT {
		t.Fatalf("incomparable: ok=%v common=%v", ok, common)
	}
	if len(scores) != 2 || math.Abs(scores[0]-50) > 1e-9 || math.Abs(scores[1]-75) > 1e-9 {
		t.Fatalf("incomparable scores = %v (веса перенормированы на RTT)", scores)
	}

	// Класс вне профиля / пустой список → ok=false.
	if _, _, ok := ScoreGroup([]Metrics{a}, ClassVoice, p); ok {
		t.Fatal("voice must not be scorable via default profile")
	}
	if scores, common, ok := ScoreGroup(nil, ClassRealtime, p); ok || scores != nil || common != 0 {
		t.Fatalf("empty group = %v %v %v", scores, common, ok)
	}
}

func TestParseProfilePartialDefaultsAndErrors(t *testing.T) {
	src := map[string]any{
		"version": 1,
		"classes": map[string]any{
			"realtime": map[string]any{
				"bad_rtt_ms":  200,
				"weight_loss": 20,
				"required": map[string]any{
					"any_of":      []any{"rtt|jitter", []any{"rtt", "loss"}},
					"min_metrics": 2,
				},
			},
		},
	}
	p, err := ParseProfile(src)
	if err != nil {
		t.Fatalf("ParseProfile: %v", err)
	}
	rt, _ := ProfileClass(p, ClassRealtime)
	if rt.BadRTTMS != 200 || rt.WeightLoss != 20 || rt.WeightRTT != 40 || rt.WeightJitter != 30 || rt.BadJitterMS != 60 {
		t.Fatalf("realtime override = %+v", rt)
	}
	if rt.Required.MinMetrics != 2 || len(rt.Required.AnyOf) != 2 ||
		rt.Required.AnyOf[0] != MetricRTT|MetricJitter || rt.Required.AnyOf[1] != MetricRTT|MetricLoss {
		t.Fatalf("realtime required = %+v", rt.Required)
	}
	def := DefaultProfile()
	if bk, _ := ProfileClass(p, ClassBulk); !reflect.DeepEqual(bk, def.Classes[ClassBulk]) {
		t.Fatalf("bulk must stay default: %+v", bk)
	}
	if gn, _ := ProfileClass(p, ClassGeneral); !reflect.DeepEqual(gn, def.Classes[ClassGeneral]) {
		t.Fatalf("general must stay default: %+v", gn)
	}

	// nil → профиль по умолчанию.
	if got, err := ParseProfile(nil); err != nil || !reflect.DeepEqual(got, def) {
		t.Fatalf("nil profile = %+v, %v", got, err)
	}
	// JSON строкой/байтами — тот же результат.
	if got, err := ParseProfile([]byte(`{"classes":{"bulk":{"goodput_goal_bps":2097152}}}`)); err != nil {
		t.Fatalf("bytes: %v", err)
	} else if bk, _ := ProfileClass(got, ClassBulk); bk.GoodputGoalBps != 2<<20 || bk.WeightGoodput != 70 {
		t.Fatalf("bytes override = %+v", bk)
	}

	bad := []struct {
		name string
		raw  any
	}{
		{"not an object", "just a string that is not json"},
		{"version 2", map[string]any{"version": 2}},
		{"version not integer", map[string]any{"version": 1.5}},
		{"unknown class", map[string]any{"classes": map[string]any{"gaming": map[string]any{}}}},
		{"negative weight", map[string]any{"classes": map[string]any{"bulk": map[string]any{"weight_rtt": -1}}}},
		{"zero sum weights", map[string]any{"classes": map[string]any{"bulk": map[string]any{
			"weight_rtt": 0, "weight_jitter": 0, "weight_loss": 0, "weight_goodput": 0, "weight_errors": 0,
		}}}},
		{"bad threshold zero", map[string]any{"classes": map[string]any{"bulk": map[string]any{"bad_rtt_ms": 0}}}},
		{"goodput goal zero with weight", map[string]any{"classes": map[string]any{"bulk": map[string]any{"goodput_goal_bps": 0}}}},
		{"non numeric", map[string]any{"classes": map[string]any{"bulk": map[string]any{"bad_loss": "abc"}}}},
		{"required empty", map[string]any{"classes": map[string]any{"bulk": map[string]any{
			"required": map[string]any{"any_of": []any{}, "min_metrics": 0},
		}}}},
		{"required references zero weight", map[string]any{"classes": map[string]any{"realtime": map[string]any{
			"required": map[string]any{"any_of": []any{"goodput"}, "min_metrics": 1},
		}}}},
		{"unknown metric name", map[string]any{"classes": map[string]any{"realtime": map[string]any{
			"required": map[string]any{"any_of": []any{"rtt|throughput"}, "min_metrics": 1},
		}}}},
		{"min_metrics negative", map[string]any{"classes": map[string]any{"realtime": map[string]any{
			"required": map[string]any{"min_metrics": -1},
		}}}},
	}
	for _, tc := range bad {
		if _, err := ParseProfile(tc.raw); err == nil {
			t.Errorf("%s: expected error", tc.name)
		} else if !strings.Contains(err.Error(), "profile") {
			t.Errorf("%s: error without context: %v", tc.name, err)
		}
	}
}

func TestValidateProfileErrors(t *testing.T) {
	base := func() QualityProfile {
		p := DefaultProfile()
		p.Classes = map[TrafficClass]ClassProfile{
			ClassRealtime: p.Classes[ClassRealtime],
			ClassBulk:     p.Classes[ClassBulk],
			ClassGeneral:  p.Classes[ClassGeneral],
		}
		return p
	}
	if err := ValidateProfile(base()); err != nil {
		t.Fatalf("base invalid: %v", err)
	}
	cases := []struct {
		name string
		mod  func(p *QualityProfile)
	}{
		{"version", func(p *QualityProfile) { p.Version = 0 }},
		{"no classes", func(p *QualityProfile) { p.Classes = nil }},
		{"unknown class", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.Class = ""
			p.Classes[ClassVoice] = cp
		}},
		{"mismatched class", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.Class = ClassGeneral
			p.Classes[ClassBulk] = cp
		}},
		{"NaN weight", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.WeightRTT = math.NaN()
			p.Classes[ClassBulk] = cp
		}},
		{"negative weight", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.WeightLoss = -1
			p.Classes[ClassBulk] = cp
		}},
		{"zero weights", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.WeightRTT, cp.WeightJitter, cp.WeightLoss, cp.WeightGoodput, cp.WeightErrors = 0, 0, 0, 0, 0
			p.Classes[ClassBulk] = cp
		}},
		{"bad rtt zero", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.BadRTTMS = 0
			p.Classes[ClassGeneral] = cp
		}},
		{"bad jitter inf", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.BadJitterMS = math.Inf(1)
			p.Classes[ClassGeneral] = cp
		}},
		{"bad loss negative", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.BadLoss = -0.1
			p.Classes[ClassGeneral] = cp
		}},
		{"bad open errors zero", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.BadOpenErrors = 0
			p.Classes[ClassGeneral] = cp
		}},
		{"goodput weight without goal", func(p *QualityProfile) {
			cp := p.Classes[ClassBulk]
			cp.GoodputGoalBps = 0
			p.Classes[ClassBulk] = cp
		}},
		{"negative goal without weight", func(p *QualityProfile) {
			cp := p.Classes[ClassRealtime]
			cp.GoodputGoalBps = -1
			p.Classes[ClassRealtime] = cp
		}},
		{"required empty", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.Required = RequiredData{}
			p.Classes[ClassGeneral] = cp
		}},
		{"required zero set", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.Required = RequiredData{AnyOf: []MetricSet{0}, MinMetrics: 1}
			p.Classes[ClassGeneral] = cp
		}},
		{"required zero weight metric", func(p *QualityProfile) {
			cp := p.Classes[ClassRealtime]
			cp.Required = RequiredData{AnyOf: []MetricSet{MetricRTT | MetricGoodput}, MinMetrics: 2}
			p.Classes[ClassRealtime] = cp
		}},
		{"min metrics negative", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.Required.MinMetrics = -1
			p.Classes[ClassGeneral] = cp
		}},
		{"min metrics too large", func(p *QualityProfile) {
			cp := p.Classes[ClassGeneral]
			cp.Required.MinMetrics = 5
			p.Classes[ClassGeneral] = cp
		}},
	}
	for _, tc := range cases {
		p := base()
		tc.mod(&p)
		if err := ValidateProfile(p); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}

// --- Rank с профилем и окнами ---

func profileCand(node NodeID, window string, transport string, m Metrics, class TrafficClass, now time.Time) Candidate {
	return Candidate{
		NodeID: node, Intent: "game:udp", ProbeKind: "active", Transport: transport,
		WindowID: window, ObservedAt: now, Samples: 5, Metrics: m, Class: class,
	}
}

func realtimeMetrics(rtt float64) Metrics {
	return Metrics{RTTMS: Measured(rtt), JitterMS: Measured(30), Loss: Measured(0.025)}
}

func TestRankProfileCompareTransportClassIntent(t *testing.T) {
	now := baseTime()
	p := DefaultProfile()
	// A: 50 баллов; B: RTT 16 → 90, jitter 50, loss 50 → 66.
	a := profileCand("A", "w", "udp", realtimeMetrics(80), ClassRealtime, now)
	b := profileCand("B", "w", "udp", realtimeMetrics(16), ClassRealtime, now)
	cfg := RankConfig{Now: now, AllowSwitch: true, Profile: &p, State: NewRankState()}

	// Разный транспорт не сравнивается.
	other := b
	other.Transport = "tcp"
	if w, ch, why := Rank("A", []Candidate{a, other}, cfg); w != "A" || ch || why != "current_best" {
		t.Fatalf("other transport compared: %s %v %s", w, ch, why)
	}
	// Другой класс не сравнивается (и не входит в группу).
	other = b
	other.Class = ClassGeneral
	if w, ch, why := Rank("A", []Candidate{a, other}, cfg); w != "A" || ch || why != "current_best" {
		t.Fatalf("other class compared: %s %v %s", w, ch, why)
	}
	// Другое назначение / тип пробы не сравниваются.
	other = b
	other.Intent = "video:udp"
	if w, ch, why := Rank("A", []Candidate{a, other}, cfg); w != "A" || ch || why != "current_best" {
		t.Fatalf("other intent compared: %s %v %s", w, ch, why)
	}
	other = b
	other.ProbeKind = "passive"
	if w, ch, why := Rank("A", []Candidate{a, other}, cfg); w != "A" || ch || why != "current_best" {
		t.Fatalf("other probe compared: %s %v %s", w, ch, why)
	}

	// Свой Transport+Class+Intent: обычный гистерезис 3 оценки → смена.
	for i := 1; i <= 2; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("call %d: %s %v %s", i, w, ch, why)
		}
	}
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("third call: %s %v %s", w, ch, why)
	}
	// Первый выбор с профилем — лучший по ScoreProfile.
	cfg.State = NewRankState()
	if w, ch, why := Rank("", []Candidate{a, b}, cfg); w != "B" || !ch || why != "first_choice" {
		t.Fatalf("first choice: %s %v %s", w, ch, why)
	}
}

func TestRankProfileCommonSubsetAndReasons(t *testing.T) {
	now := baseTime()
	p := DefaultProfile()
	cfg := RankConfig{Now: now, AllowSwitch: true, Profile: &p, State: NewRankState()}

	// Текущий без достаточного набора (только RTT) — недостаток доказательств.
	curThin := profileCand("A", "w", "udp", Metrics{RTTMS: Measured(80)}, ClassRealtime, now)
	full := profileCand("B", "w", "udp", realtimeMetrics(16), ClassRealtime, now)
	if w, ch, why := Rank("A", []Candidate{curThin, full}, cfg); w != "A" || ch || why != "insufficient_confidence" {
		t.Fatalf("thin current: %s %v %s", w, ch, why)
	}

	// Текущий полный, претендент только с RTT: общее подмножество RTT не
	// покрывает required realtime → несравнимо.
	cur := profileCand("A", "w", "udp", realtimeMetrics(80), ClassRealtime, now)
	chall := profileCand("B", "w", "udp", Metrics{RTTMS: Measured(1)}, ClassRealtime, now)
	if w, ch, why := Rank("A", []Candidate{cur, chall}, cfg); w != "A" || ch || why != "not_comparable" {
		t.Fatalf("common subset too small: %s %v %s", w, ch, why)
	}

	// Общее подмножество RTT+Jitter (у претендента нет Loss) покрывает
	// первое сочетание required → сравнение идёт по общим метрикам.
	chall2 := profileCand("B", "w", "udp", Metrics{RTTMS: Measured(16), JitterMS: Measured(30)}, ClassRealtime, now)
	for i := 1; i <= 2; i++ {
		if w, ch, why := Rank("A", []Candidate{cur, chall2}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("common rtt+jitter call %d: %s %v %s", i, w, ch, why)
		}
	}
	if w, ch, why := Rank("A", []Candidate{cur, chall2}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("common rtt+jitter switch: %s %v %s", w, ch, why)
	}

	// Равенство — текущий (tie), даже если претендент раньше в срезе.
	cfg.State = NewRankState()
	same := profileCand("B", "w", "udp", realtimeMetrics(80), ClassRealtime, now)
	for i := 0; i < 4; i++ {
		if w, ch, why := Rank("A", []Candidate{same, cur}, cfg); w != "A" || ch || (why != "tie" && why != "current_best") {
			t.Fatalf("tie: %s %v %s", w, ch, why)
		}
	}
	// Худший претендент — current_best.
	worse := profileCand("B", "w", "udp", realtimeMetrics(150), ClassRealtime, now)
	if w, ch, why := Rank("A", []Candidate{cur, worse}, cfg); w != "A" || ch || why != "current_best" {
		t.Fatalf("worse: %s %v %s", w, ch, why)
	}
	// Pinned и AllowSwitch=false — раньше сравнения по профилю.
	pinned := cfg
	pinned.PinnedNode = "A"
	if w, ch, why := Rank("A", []Candidate{cur, chall2}, pinned); w != "A" || ch || why != "pinned" {
		t.Fatalf("pinned: %s %v %s", w, ch, why)
	}
	pinned.PinnedNode = "B"
	if w, ch, why := Rank("A", []Candidate{cur, chall2}, pinned); w != "B" || !ch || why != "pinned" {
		t.Fatalf("pinned assign: %s %v %s", w, ch, why)
	}
	forbidden := cfg
	forbidden.AllowSwitch = false
	if w, ch, why := Rank("A", []Candidate{cur, chall2}, forbidden); w != "A" || ch || why != "switch_forbidden" {
		t.Fatalf("forbidden: %s %v %s", w, ch, why)
	}
}

func TestRankRequireWindowsDistinctObservations(t *testing.T) {
	now := baseTime()
	p := DefaultProfile()
	a := profileCand("A", "w1", "udp", realtimeMetrics(80), ClassRealtime, now)
	b := profileCand("B", "w1", "udp", realtimeMetrics(16), ClassRealtime, now)
	cfg := RankConfig{Now: now, AllowSwitch: true, Profile: &p, RequireWindows: true, State: NewRankState()}

	// Одно и то же окно трижды — одно наблюдение.
	for i := 0; i < 3; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("same window call %d: %s %v %s", i, w, ch, why)
		}
	}
	// Второе окно: первый раз — шаг, повтор — нет.
	b.WindowID, a.WindowID = "w2", "w2"
	a.WindowID = "w2"
	for i := 0; i < 2; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("window w2 call %d: %s %v %s", i, w, ch, why)
		}
	}
	// Повтор уже учтённого окна w1 не добавляет наблюдение.
	a.WindowID, b.WindowID = "w1", "w1"
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
		t.Fatalf("repeat w1: %s %v %s", w, ch, why)
	}
	// Третье РАЗНОЕ окно — смена.
	a.WindowID, b.WindowID = "w3", "w3"
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("third distinct window: %s %v %s", w, ch, why)
	}
	// Пустой WindowID не засчитывается как окно.
	cfg.State = NewRankState()
	a.WindowID, b.WindowID = "", ""
	for i := 0; i < 4; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("empty window call %d: %s %v %s", i, w, ch, why)
		}
	}
	// Смена challenger сбрасывает набранные окна.
	cfg.State = NewRankState()
	a.WindowID, b.WindowID = "w1", "w1"
	Rank("A", []Candidate{a, b}, cfg) // streak 1 для B
	a.WindowID, b.WindowID = "w2", "w2"
	Rank("A", []Candidate{a, b}, cfg) // streak 2 для B
	c := profileCand("C", "w3", "udp", realtimeMetrics(1), ClassRealtime, now)
	Rank("A", []Candidate{a, b, c}, cfg) // challenger C — streak 1, окна сброшены
	b.WindowID, a.WindowID = "w4", "w4"
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
		t.Fatalf("challenger reset: %s %v %s", w, ch, why)
	}
}

func TestRankRequireWindowsLegacyPath(t *testing.T) {
	now := baseTime()
	a := rankCand("A", 150, now) // 50
	b := rankCand("B", 3, now)   // 99
	a.WindowID, b.WindowID = "w1", "w1"
	cfg := RankConfig{Now: now, AllowSwitch: true, RequireWindows: true, State: NewRankState()}
	for i := 0; i < 3; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("legacy same window %d: %s %v %s", i, w, ch, why)
		}
	}
	for i := 0; i < 2; i++ {
		a.WindowID, b.WindowID = "w2", "w2"
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("legacy w2: %s %v %s", w, ch, why)
		}
	}
	a.WindowID, b.WindowID = "w3", "w3"
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("legacy third window: %s %v %s", w, ch, why)
	}
}

func TestRankProfileDegradedThresholds(t *testing.T) {
	now := baseTime()
	p := DefaultProfile()
	mk := func(node NodeID, gp float64) Candidate {
		return Candidate{
			NodeID: node, Intent: "bulk", ProbeKind: "passive", Transport: "tcp",
			WindowID: "w", ObservedAt: now, Samples: 5, Class: ClassBulk,
			Metrics: Metrics{RTTMS: Measured(0), Loss: Measured(0), Goodput: Measured(gp)},
		}
	}
	// Выигрыш между 20% и 25%: 0.75 МиБ → 1 МиБ при цели 1 МиБ.
	a := mk("A", 786432)
	b := mk("B", 1<<20)
	bp, _ := ProfileClass(p, ClassBulk)
	sa, oka, _ := ScoreProfile(a.Metrics, bp)
	sb, okb, _ := ScoreProfile(b.Metrics, bp)
	if !oka || !okb {
		t.Fatal("fixture scores must be valid")
	}
	gainPct := (sb - sa) / sa * 100
	if gainPct < 20 || gainPct >= 25 {
		t.Fatalf("fixture gainPct = %v, want [20,25)", gainPct)
	}

	// Обычный режим: порог 20% пройден → смена после 3 оценок (критерии
	// скорости подтверждены, иначе сработал бы speed_not_confirmed).
	cfg := RankConfig{Now: now, AllowSwitch: true, Profile: &p, SpeedCriteriaMet: true, State: NewRankState()}
	for i := 1; i <= 2; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("normal call %d: %s %v %s", i, w, ch, why)
		}
	}
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("normal switch: %s %v %s", w, ch, why)
	}

	// Degraded: порог 25% (по умолчанию) → below_threshold, счётчик сброшен.
	cfgD := cfg
	cfgD.Degraded = true
	cfgD.State = NewRankState()
	for i := 0; i < 4; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "A" || ch || why != "below_threshold" {
			t.Fatalf("degraded threshold call %d: %s %v %s", i, w, ch, why)
		}
	}

	// Degraded с пониженным порогом 10%: выигрыш достаточен, goodput
	// претендента (1 МиБ) ≥ MinProfileGoodput(bulk)=64 КиБ → смена.
	cfgD.MinGainPctDegraded = 10
	cfgD.State = NewRankState()
	for i := 1; i <= 2; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("degraded pass call %d: %s %v %s", i, w, ch, why)
		}
	}
	if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "B" || !ch || why != "optimization" {
		t.Fatalf("degraded switch: %s %v %s", w, ch, why)
	}

	// Минимум класса не подтверждён (ClassMinGoodput=2 МиБ > 1 МиБ) — отказ.
	cfgD.State = NewRankState()
	cfgD.ClassMinGoodput = 2 << 20
	for i := 0; i < 3; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "A" || ch || why != "insufficient_confidence" {
			t.Fatalf("degraded class min call %d: %s %v %s", i, w, ch, why)
		}
	}

	// Degraded + RequireWindows: смена по трём разным окнам.
	cfgD.ClassMinGoodput = 0
	cfgD.State = NewRankState()
	cfgD.RequireWindows = true
	for i, wnd := range []string{"w1", "w1", "w1", "w2", "w2"} {
		a.WindowID, b.WindowID = wnd, wnd
		if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("degraded windows call %d (%s): %s %v %s", i, wnd, w, ch, why)
		}
	}
	a.WindowID, b.WindowID = "w3", "w3"
	if w, ch, why := Rank("A", []Candidate{a, b}, cfgD); w != "B" || !ch || why != "optimization" {
		t.Fatalf("degraded third window: %s %v %s", w, ch, why)
	}
}

func TestRankProfileGoodputSpeedCriteria(t *testing.T) {
	now := baseTime()
	p := DefaultProfile()
	mk := func(node NodeID, gp float64) Candidate {
		return Candidate{
			NodeID: node, Intent: "bulk", ProbeKind: "passive", Transport: "tcp",
			ObservedAt: now, Samples: 5, Class: ClassBulk,
			Metrics: Metrics{RTTMS: Measured(0), Loss: Measured(0), Goodput: Measured(gp)},
		}
	}
	a, b := mk("A", 65536), mk("B", 1<<20)
	cfg := RankConfig{Now: now, AllowSwitch: true, Profile: &p, SpeedCriteriaMet: false, State: NewRankState()}
	for i := 0; i < 4; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "speed_not_confirmed" {
			t.Fatalf("speed gating: %s %v %s", w, ch, why)
		}
	}
	cfg.SpeedCriteriaMet = true
	cfg.State = NewRankState()
	for i := 1; i <= 2; i++ {
		if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "A" || ch || why != "hysteresis" {
			t.Fatalf("speed confirmed call %d: %s %v %s", i, w, ch, why)
		}
	}
	if w, ch, why := Rank("A", []Candidate{a, b}, cfg); w != "B" || !ch || why != "optimization" {
		t.Fatalf("speed confirmed switch: %s %v %s", w, ch, why)
	}
}
