package pathquality

// H03 (этап 4): измерительная таблица наблюдателей — время до suspect и
// подтверждения, число проб и ложные тревоги при интервалах 5 с и 30 с.
// Таблица печатается в выводе теста (t.Logf) и переносится в документацию;
// обоснование интервала — компромисс скорости обнаружения и нагрузки (число
// проб за фиксированное окно = объём трафика). Адаптивный режим — предложение
// (2–3 с после подключения, 15–30 с в стабильной связи, 3–5 с при подозрении,
// 10–15 с при деградации).

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

// countingProbe — проба со счётчиком вызовов (число проб = объём трафика).
type countingProbe struct {
	inner func(context.Context, string) error
	count *atomic.Int64
}

func (p countingProbe) probe(ctx context.Context, target string) error {
	p.count.Add(1)
	return p.inner(ctx, target)
}

// observerMetrics — метрики прогона наблюдателя для таблицы H03.
type observerMetrics struct {
	interval    time.Duration
	suspectAt   time.Duration // от внесения сбоя до suspect
	confirmedAt time.Duration // от внесения сбоя до подтверждения отказа
	probes      int64         // всего проб за прогон
	falseAlarms int64         // suspect при здоровом пути
	confirmOK   bool          // отказ подтверждён перепроверкой
	withinBench bool          // подтверждение в пределах ориентира 60 с
}

// healthyWindow — фиксированное окно наблюденияhealthy-фазы: при одинаковом
// окне число проб отражает частоту наблюдателя (трафик).
const healthyWindow = 60 * time.Second

func measureObserver(t *testing.T, interval time.Duration) observerMetrics {
	t.Helper()
	pair := testkit.NewTargetPair()
	var probes atomic.Int64
	ev := New(countingProbe{pair.Probe(0), &probes}.probe, nil)
	ev.SetProbe(1, countingProbe{pair.Probe(1), &probes}.probe)
	ev.SetDataCriterionTri(func(context.Context) DataState { return DataNoDemand })
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Now())
	m := observerMetrics{interval: interval}

	// Здоровый путь в фиксированном окне: ложных тревог быть не должно;
	// число проб = частота наблюдателя × окно.
	for elapsed := time.Duration(0); elapsed < healthyWindow; elapsed += interval {
		clock.Advance(interval)
		if ev.Tick(ctx, clock.Now()) == StateSuspect {
			m.falseAlarms++
		}
	}
	// Внесение сбоя: обе цели молчат.
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	faultAt := clock.Now()
	clock.Advance(interval)
	if ev.Tick(ctx, clock.Now()) == StateSuspect {
		m.suspectAt = clock.Now().Sub(faultAt)
	}
	// Подтверждение перепроверкой.
	clock.Advance(interval)
	if ev.Recheck(ctx, clock.Now()) == StateUnavailable {
		m.confirmOK = true
		m.confirmedAt = clock.Now().Sub(faultAt)
		m.withinBench = ev.DegradedConfirmed(clock.Now(), DegradedBenchmark)
	}
	m.probes = probes.Load()
	return m
}

// TestH03ObserverTable — таблица H03: задержка, число проб, ложные тревоги
// при интервалах 5 с и 30 с; обоснование интервала.
func TestH03ObserverTable(t *testing.T) {
	rows := []observerMetrics{
		measureObserver(t, CurrentObserver),
		measureObserver(t, ProposedObserver),
	}
	t.Logf("H03 таблица наблюдателей (окно здоровья %v, сброс -> подтверждение):", healthyWindow)
	t.Logf("%-10s %-14s %-16s %-8s %-14s %-12s", "интервал", "до suspect", "до подтвержд.", "пробы", "ложные тревоги", "лимит 60с")
	for _, r := range rows {
		t.Logf("%-10v %-14v %-16v %-8d %-14d %-12v",
			r.interval, r.suspectAt, r.confirmedAt, r.probes, r.falseAlarms, r.withinBench)
	}
	d5, d30 := rows[0], rows[1]
	if d5.falseAlarms != 0 || d30.falseAlarms != 0 {
		t.Errorf("ложные тревоги при здоровом пути: 5с=%d 30с=%d, хотим 0", d5.falseAlarms, d30.falseAlarms)
	}
	if !d5.confirmOK || !d30.confirmOK {
		t.Errorf("отказ не подтверждён: 5с=%v 30с=%v", d5.confirmOK, d30.confirmOK)
	}
	// Наблюдатель 5 с обнаруживает и подтверждает раньше 30 с.
	if d5.suspectAt >= d30.suspectAt {
		t.Errorf("5с suspect (%v) должен быть раньше 30с (%v)", d5.suspectAt, d30.suspectAt)
	}
	if d5.confirmedAt >= d30.confirmedAt {
		t.Errorf("5с подтверждение (%v) должно быть раньше 30с (%v)", d5.confirmedAt, d30.confirmedAt)
	}
	// Трафик: при одинаковом окне наблюдения частота 5 с даёт больше проб.
	if d5.probes <= d30.probes {
		t.Errorf("пробы 5с (%d) должны превышать 30с (%d) — трафик растёт с частотой", d5.probes, d30.probes)
	}
	t.Logf("обоснование: 5с — быстрее обнаружение/подтверждение, больше проб; " +
		"30с — меньше трафика, подтверждение на границе ориентира 60с; " +
		"адаптивный режим (2–3/15–30/3–5/10–15 с) — предложение для снижения обоих издержек")
}

// TestH01StaleSuccessNotConfirmed — H01: устаревший успех не подтверждает
// новый путь: после внесения сбоя следующее наблюдение — suspect (успех
// прошлого не переносится); каждое наблюдение переоценивает путь заново.
func TestH01StaleSuccessNotConfirmed(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Now())
	// Успех.
	if st := ev.Tick(ctx, clock.Now()); st != StateVerified {
		t.Fatalf("успех: state = %v", st)
	}
	// Сброс сети/сна: обе цели перестали отвечать.
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	clock.Advance(5 * time.Second)
	// Устаревший успех не подтверждает новый путь: suspect, не verified.
	// (Игнорирование позднего Ready старого поколения — решение чистого
	// перехода session.DecideStart, проверяется в kernel/session, S06.)
	if st := ev.Tick(ctx, clock.Now()); st != StateSuspect {
		t.Errorf("после сбоя state = %v, хотим suspect (устаревший успех не подтверждён)", st)
	}
	// Восстановление целей: путь переоценён заново — verified.
	pair.SetTarget(0, true)
	pair.SetTarget(1, true)
	clock.Advance(5 * time.Second)
	if st := ev.Tick(ctx, clock.Now()); st != StateVerified {
		t.Errorf("после восстановления state = %v, хотим verified", st)
	}
}
