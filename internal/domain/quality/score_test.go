package quality

import (
	"math"
	"testing"
	"time"
)

func fullMetrics(rtt, jitter, loss, goodput, openErr float64) Metrics {
	return Metrics{
		RTTMS: Measured(rtt), JitterMS: Measured(jitter), Loss: Measured(loss),
		Goodput: Measured(goodput), OpenErrors: Measured(openErr),
	}
}

func TestScoreAllClassesExact(t *testing.T) {
	cases := []struct {
		name  string
		class TrafficClass
		m     Metrics
		req   float64
		want  float64
	}{
		{
			// 35*.5 + 25*.5 + 30*.5 + 0 + 10*.5 = 50 из 100 весов
			"realtime", ClassRealtime,
			fullMetrics(150, 40, 0.025, 500, 0.10), 1000, 50,
		},
		{
			// 20*.5 + 35*.5 + 35*.5 + 0 + 10*.5 = 50 из 100
			"voice", ClassVoice,
			fullMetrics(150, 40, 0.025, 500, 0.10), 1000, 50,
		},
		{
			// 5 + 10 + 10 + 60*.75 + 15 = 85 → 15
			"video", ClassVideo,
			fullMetrics(300, 80, 0.05, 250, 0.20), 1000, 15,
		},
		{
			// jitter вес 0 игнорируется: 5*.2 + 5*.2 + 75*.5 + 15*.2 = 42.5 → 57.5
			"bulk", ClassBulk,
			fullMetrics(60, 40, 0.01, 500, 0.04), 1000, 57.5,
		},
		{
			// все штрафы 0.5, веса 30+10+10+30+20 = 100 → 50
			"general", ClassGeneral,
			fullMetrics(150, 40, 0.025, 500, 0.10), 1000, 50,
		},
	}
	for _, tc := range cases {
		got, ok := Score(tc.m, tc.req, true, tc.class)
		if !ok {
			t.Fatalf("%s: ok=false", tc.name)
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: Score = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestScoreMissingMetricsNull(t *testing.T) {
	// Недостающие метрики исключаются из числителя и знаменателя.
	got, ok := Score(Metrics{RTTMS: Measured(150)}, 1000, true, ClassGeneral)
	if !ok {
		t.Fatal("rtt-only must be scorable")
	}
	approx(t, "rtt-only general", got, 50, 1e-9) // 30*0.5 / 30

	// Отсутствие измерения — не ноль: пустой набор не даёт 100 баллов.
	if _, ok := Score(Metrics{}, 1000, true, ClassGeneral); ok {
		t.Fatal("empty metrics must not be scorable")
	}
	// RTT до VPN — не измерение до цели.
	if _, ok := Score(Metrics{RTTBeforeVPN: Measured(10)}, 1000, true, ClassGeneral); ok {
		t.Fatal("RTTBeforeVPN alone must not be scorable")
	}
	// RTTBeforeVPN не влияет на итог.
	base, _ := Score(fullMetrics(150, 40, 0.025, 500, 0.10), 1000, true, ClassGeneral)
	withVPN := fullMetrics(150, 40, 0.025, 500, 0.10)
	withVPN.RTTBeforeVPN = Measured(900)
	got, _ = Score(withVPN, 1000, true, ClassGeneral)
	approx(t, "RTTBeforeVPN ignored", got, base, 1e-12)

	// Только ошибки: 0.2 → штраф 1 → 0 баллов, но это измерение.
	got, ok = Score(Metrics{OpenErrors: Measured(0.2)}, 0, false, ClassGeneral)
	if !ok {
		t.Fatal("errors-only must be scorable")
	}
	approx(t, "errors-only", got, 0, 1e-9)

	// RTT + ошибки: 30*.5 + 20*.5 = 25 из 50 → 50.
	got, _ = Score(Metrics{RTTMS: Measured(150), OpenErrors: Measured(0.1)}, 0, false, ClassGeneral)
	approx(t, "rtt+errors", got, 50, 1e-9)

	// Неизвестная требуемая скорость (hasRequired=false): goodput-термин
	// не участвует, даже если метрика есть.
	got, ok = Score(Metrics{Goodput: Measured(300)}, 1000, false, ClassGeneral)
	if ok {
		t.Fatalf("goodput without required speed must be excluded, got %v", got)
	}
	got, ok = Score(Metrics{RTTMS: Measured(150), Goodput: Measured(300)}, 1000, false, ClassGeneral)
	if !ok {
		t.Fatal("rtt+goodput without required must be scorable")
	}
	approx(t, "goodput excluded", got, 50, 1e-9)

	// Только goodput с требуемой скоростью: 1 - 300/1000 = 0.7 → 30 баллов.
	got, ok = Score(Metrics{Goodput: Measured(300)}, 1000, true, ClassGeneral)
	if !ok {
		t.Fatal("goodput-only must be scorable")
	}
	approx(t, "goodput-only", got, 30, 1e-9)

	// Неизвестный класс трактуется как general.
	got, _ = Score(fullMetrics(150, 40, 0.025, 500, 0.10), 1000, true, "")
	approx(t, "unknown class", got, 50, 1e-9)
}

func TestScoreClamps(t *testing.T) {
	// RTT сверх масштаба → штраф 1.
	got, ok := Score(Metrics{RTTMS: Measured(1000)}, 0, false, ClassRealtime)
	if !ok {
		t.Fatal("not ok")
	}
	approx(t, "rtt clamp", got, 0, 1e-9)

	// Отрицательные и нечисловые значения — отсутствие измерения.
	if _, ok := Score(Metrics{RTTMS: Measured(-5)}, 0, false, ClassRealtime); ok {
		t.Fatal("negative RTT must be ignored")
	}
	if got, ok := Score(Metrics{RTTMS: Measured(math.NaN()), JitterMS: Measured(40)}, 0, false, ClassRealtime); !ok {
		t.Fatal("jitter should remain")
	} else {
		// 25*(40/80)=12.5 из 25 → 50
		approx(t, "NaN rtt ignored", got, 50, 1e-9)
	}

	// Потери выше 1 (доля) ограничиваются сверху.
	got, ok = Score(Metrics{Loss: Measured(0.5)}, 0, false, ClassBulk)
	if !ok {
		t.Fatal("not ok")
	}
	approx(t, "loss clamp", got, 0, 1e-9)

	// Goodput выше требуемого → штраф 0.
	got, ok = Score(Metrics{Goodput: Measured(2000)}, 1000, true, ClassGeneral)
	if !ok {
		t.Fatal("not ok")
	}
	approx(t, "goodput above required", got, 100, 1e-9)
}

func rankCand(node NodeID, rtt float64, now time.Time) Candidate {
	return Candidate{
		NodeID: node, Intent: "game:udp", ProbeKind: "passive",
		ObservedAt: now, Samples: 5,
		Metrics: Metrics{RTTMS: Measured(rtt)},
		Class:   ClassRealtime,
	}
}

func TestRankHysteresisThreeEvaluations(t *testing.T) {
	now := baseTime()
	a := rankCand("A", 150, now) // 100*(1-0.5) = 50
	b := rankCand("B", 3, now)   // 100*(1-0.01) = 99
	cfg := RankConfig{Now: now, AllowSwitch: true, State: NewRankState()}

	for i := 1; i <= 2; i++ {
		winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
		if winner != "A" || changed || reason != "hysteresis" {
			t.Fatalf("call %d: winner=%s changed=%v reason=%s", i, winner, changed, reason)
		}
	}
	winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
	if winner != "B" || !changed || reason != "optimization" {
		t.Fatalf("third call: winner=%s changed=%v reason=%s", winner, changed, reason)
	}
	// после смены B — лучший, остаётся
	winner, changed, reason = Rank("B", []Candidate{a, b}, cfg)
	if winner != "B" || changed || reason != "current_best" {
		t.Fatalf("after switch: winner=%s changed=%v reason=%s", winner, changed, reason)
	}
}

func TestRankGainThresholds(t *testing.T) {
	now := baseTime()
	// ≥5 пунктов, но <20%: 90 → 97 (+7, +7.8%) — недостаточно.
	a := rankCand("A", 30, now) // 90
	b := rankCand("B", 9, now)  // 97
	st := NewRankState()
	cfg := RankConfig{Now: now, AllowSwitch: true, State: st}
	for i := 0; i < 4; i++ {
		winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
		if winner != "A" || changed || reason != "below_threshold" {
			t.Fatalf("7 points but <20%%: winner=%s changed=%v reason=%s", winner, changed, reason)
		}
	}

	// <5 пунктов: 90 → 92 (+2) — недостаточно.
	c := rankCand("C", 24, now) // 92
	cfg.State = NewRankState()
	for i := 0; i < 4; i++ {
		winner, changed, reason := Rank("A", []Candidate{a, c}, cfg)
		if winner != "A" || changed || reason != "below_threshold" {
			t.Fatalf("2 points: winner=%s changed=%v reason=%s", winner, changed, reason)
		}
	}

	// ≥20% и ≥5 пунктов: 70 → 90 (+20, +28.6%) — после 3 оценок смена.
	d := rankCand("D", 90, now) // 70
	e := rankCand("E", 30, now) // 90
	cfg.State = NewRankState()
	for i := 1; i <= 2; i++ {
		if _, changed, _ := Rank("D", []Candidate{d, e}, cfg); changed {
			t.Fatalf("switched too early at call %d", i)
		}
	}
	winner, changed, reason := Rank("D", []Candidate{d, e}, cfg)
	if winner != "E" || !changed || reason != "optimization" {
		t.Fatalf("sufficient gain: winner=%s changed=%v reason=%s", winner, changed, reason)
	}
}

func TestRankTieKeepsCurrent(t *testing.T) {
	now := baseTime()
	a := rankCand("A", 50, now)
	b := rankCand("B", 50, now)
	cfg := RankConfig{Now: now, AllowSwitch: true, State: NewRankState()}
	// B раньше в срезе, но равенство сохраняет текущий A.
	for i := 0; i < 4; i++ {
		winner, changed, reason := Rank("A", []Candidate{b, a}, cfg)
		if winner != "A" || changed || (reason != "tie" && reason != "current_best") {
			t.Fatalf("tie: winner=%s changed=%v reason=%s", winner, changed, reason)
		}
	}
	// RTT до VPN не участвует: разные RTTBeforeVPN дают равенство.
	a.Metrics.RTTBeforeVPN = Measured(500)
	b.Metrics.RTTBeforeVPN = Measured(1)
	cfg.State = NewRankState()
	winner, changed, _ := Rank("A", []Candidate{b, a}, cfg)
	if winner != "A" || changed {
		t.Fatalf("RTTBeforeVPN влиял на рейтинг: %s %v", winner, changed)
	}
}

func TestRankFreshnessSamplesAndComparability(t *testing.T) {
	now := baseTime()
	a := rankCand("A", 150, now)
	b := rankCand("B", 3, now)
	cfg := RankConfig{Now: now, AllowSwitch: true, State: NewRankState()}

	// Свежесть ≤5 минут.
	stale := b
	stale.ObservedAt = now.Add(-6 * time.Minute)
	if winner, changed, _ := Rank("A", []Candidate{a, stale}, cfg); winner != "A" || changed {
		t.Fatalf("stale challenger selected: %s %v", winner, changed)
	}
	// ≥5 качественных отсчётов.
	few := b
	few.Samples = 4
	if winner, changed, _ := Rank("A", []Candidate{a, few}, cfg); winner != "A" || changed {
		t.Fatalf("few samples selected: %s %v", winner, changed)
	}
	// Неуверенность в текущем — оставить рабочий путь.
	staleCur := a
	staleCur.ObservedAt = now.Add(-6 * time.Minute)
	if winner, changed, reason := Rank("A", []Candidate{staleCur, b}, cfg); winner != "A" || changed || reason != "insufficient_confidence" {
		t.Fatalf("stale current: %s %v %s", winner, changed, reason)
	}
	if winner, changed, reason := Rank("A", []Candidate{b}, cfg); winner != "A" || changed || reason != "insufficient_confidence" {
		t.Fatalf("missing current: %s %v %s", winner, changed, reason)
	}
	// Разный набор метрик не сравнивается.
	diffSet := rankCand("C", 3, now)
	diffSet.Metrics = Metrics{RTTMS: Measured(3), JitterMS: Measured(0)}
	cfg.State = NewRankState()
	for i := 0; i < 4; i++ {
		if winner, changed, _ := Rank("A", []Candidate{a, diffSet}, cfg); winner != "A" || changed {
			t.Fatalf("different metric set compared: %s %v", winner, changed)
		}
	}
	// Разный тип пробы / назначение не сравнивается.
	diffProbe := b
	diffProbe.ProbeKind = "active"
	if winner, changed, _ := Rank("A", []Candidate{a, diffProbe}, cfg); winner != "A" || changed {
		t.Fatalf("different probe compared: %s %v", winner, changed)
	}
	diffIntent := b
	diffIntent.Intent = "video:tcp"
	if winner, changed, _ := Rank("A", []Candidate{a, diffIntent}, cfg); winner != "A" || changed {
		t.Fatalf("different intent compared: %s %v", winner, changed)
	}
	// Первый выбор без текущего: недостаточно данных → не выбираем.
	if winner, changed, _ := Rank("", []Candidate{few}, cfg); winner != "" || changed {
		t.Fatalf("first choice without confidence: %s %v", winner, changed)
	}
}

func TestRankFirstChoiceStableOrder(t *testing.T) {
	now := baseTime()
	b1 := rankCand("B", 90, now) // 70
	b2 := rankCand("C", 90, now) // 70 (равенство → порядок среза)
	cfg := RankConfig{Now: now, AllowSwitch: true, State: NewRankState()}
	winner, changed, reason := Rank("", []Candidate{b1, b2}, cfg)
	if winner != "B" || !changed || reason != "first_choice" {
		t.Fatalf("first choice = %s %v %s", winner, changed, reason)
	}
	// Лучший по оценке выбирается сразу.
	better := rankCand("D", 3, now) // 99
	winner, changed, reason = Rank("", []Candidate{b1, better}, cfg)
	if winner != "D" || !changed || reason != "first_choice" {
		t.Fatalf("first choice best = %s %v %s", winner, changed, reason)
	}
}

func TestRankPinnedAndSwitchForbidden(t *testing.T) {
	now := baseTime()
	a := rankCand("A", 15, now) // 95, лучше
	b := rankCand("B", 90, now) // 70
	cfg := RankConfig{Now: now, AllowSwitch: true, PinnedNode: "B", State: NewRankState()}
	// Явно закреплённый server: автосмена с A на B разрешена как первичное
	// назначение закреплённого, даже если A лучше.
	winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
	if winner != "B" || !changed || reason != "pinned" {
		t.Fatalf("pinned assign = %s %v %s", winner, changed, reason)
	}
	// На закреплённом узле автосмена запрещена даже на лучший.
	winner, changed, reason = Rank("B", []Candidate{a, b}, cfg)
	if winner != "B" || changed || reason != "pinned" {
		t.Fatalf("pinned hold = %s %v %s", winner, changed, reason)
	}
	// Закреплённого нет среди кандидатов — остаёмся, не уходим на direct.
	cfg.PreferDirect = true
	cfg.DirectHealthy = true
	a.Direct = true
	winner, changed, reason = Rank("A", []Candidate{a}, cfg)
	if winner != "A" || changed || reason != "pinned_unavailable" {
		t.Fatalf("pinned unavailable = %s %v %s", winner, changed, reason)
	}

	// Запрет смены.
	cfg2 := RankConfig{Now: now, AllowSwitch: false, State: NewRankState()}
	winner, changed, reason = Rank("A", []Candidate{a, b}, cfg2)
	if winner != "A" || changed || reason != "switch_forbidden" {
		t.Fatalf("switch forbidden = %s %v %s", winner, changed, reason)
	}
}

func TestRankPreferDirect(t *testing.T) {
	now := baseTime()
	direct := rankCand("direct", 90, now) // 70
	direct.Direct = true
	vpn := rankCand("vpn", 15, now) // 95
	cfg := RankConfig{
		Now: now, AllowSwitch: true, PreferDirect: true, DirectHealthy: true,
		State: NewRankState(),
	}
	// Исправный прямой выход сохраняется, даже если VPN лучше по оценке.
	for i := 0; i < 4; i++ {
		winner, changed, reason := Rank("direct", []Candidate{direct, vpn}, cfg)
		if winner != "direct" || changed || reason != "prefer_direct" {
			t.Fatalf("prefer_direct hold: %s %v %s", winner, changed, reason)
		}
	}
	// С VPN при исправном direct уходим на direct.
	winner, changed, reason := Rank("vpn", []Candidate{direct, vpn}, cfg)
	if winner != "direct" || !changed || reason != "prefer_direct" {
		t.Fatalf("prefer_direct switch = %s %v %s", winner, changed, reason)
	}
	// Прямой нездоров: сравнение на общих основаниях → VPN выигрывает.
	cfg.DirectHealthy = false
	cfg.State = NewRankState()
	for i := 1; i <= 2; i++ {
		if _, changed, _ := Rank("direct", []Candidate{direct, vpn}, cfg); changed {
			t.Fatalf("switched before hysteresis at call %d", i)
		}
	}
	winner, changed, reason = Rank("direct", []Candidate{direct, vpn}, cfg)
	if winner != "vpn" || !changed || reason != "optimization" {
		t.Fatalf("unhealthy direct = %s %v %s", winner, changed, reason)
	}
}

func TestRankSpeedCriteria(t *testing.T) {
	now := baseTime()
	mk := func(node NodeID, goodput float64) Candidate {
		return Candidate{
			NodeID: node, Intent: "bulk", ProbeKind: "passive",
			ObservedAt: now, Samples: 5, Class: ClassBulk,
			RequiredGoodput: 65536, HasRequired: true,
			Metrics: Metrics{
				RTTMS: Measured(10), Loss: Measured(0.001),
				Goodput: Measured(goodput), OpenErrors: Measured(0),
			},
		}
	}
	a := mk("A", 1024)
	b := mk("B", 65536)

	cfg := RankConfig{Now: now, AllowSwitch: true, SpeedCriteriaMet: false, State: NewRankState()}
	for i := 0; i < 4; i++ {
		winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
		if winner != "A" || changed || reason != "speed_not_confirmed" {
			t.Fatalf("speed switch without criteria: %s %v %s", winner, changed, reason)
		}
	}
	// Критерии раздела 6 подтверждены → 3 последовательные оценки → смена.
	cfg.SpeedCriteriaMet = true
	cfg.State = NewRankState()
	for i := 1; i <= 2; i++ {
		if winner, changed, reason := Rank("A", []Candidate{a, b}, cfg); changed || reason != "hysteresis" {
			t.Fatalf("call %d: %s %v %s", i, winner, changed, reason)
		}
	}
	winner, changed, reason := Rank("A", []Candidate{a, b}, cfg)
	if winner != "B" || !changed || reason != "optimization" {
		t.Fatalf("confirmed speed switch: %s %v %s", winner, changed, reason)
	}
}
