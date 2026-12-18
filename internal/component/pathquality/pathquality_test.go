package pathquality

import (
	"context"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

func newTestEvaluator() (*Evaluator, *testkit.TargetPair, *testkit.DataFlow) {
	pair := testkit.NewTargetPair()
	flow := testkit.NewDataFlow()
	ev := New(pair.Probe(0), flow.Check)
	ev.SetProbe(1, pair.Probe(1))
	return ev, pair, flow
}

// TestVariantA — вариант A: обе цели молчат после успеха, процесс жив.
// Ожидай suspect, перепроверку и degraded с ориентиром пути до 60 секунд.
func TestVariantA(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Now())
	// Успех: обе цели отвечают, данные поступают.
	if st := ev.Tick(ctx, clock.Now()); st != StateVerified {
		t.Fatalf("state = %v, хотим verified", st)
	}
	// Обе цели молчат после успеха (процесс жив — оценщик от процесса не зависит).
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	clock.Advance(5 * time.Second)
	if st := ev.Tick(ctx, clock.Now()); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect", st)
	}
	// Перепроверка: обе по-прежнему молчат — отказ подтверждён.
	clock.Advance(5 * time.Second)
	if st := ev.Recheck(ctx, clock.Now()); st != StateUnavailable {
		t.Fatalf("recheck = %v, хотим unavailable", st)
	}
	// Ориентир: отказ подтверждён в пределах 60 с.
	if !ev.DegradedConfirmed(clock.Now(), DegradedBenchmark) {
		t.Error("отказ не подтверждён в пределах ориентира 60 с")
	}
}

// TestVariantB — вариант B: HEAD успешен (обе цели отвечают), но ожидаемые
// данные перестают поступать. Ожидай сохранения suspect до подтверждения
// критерия данных; восстановление — данными.
func TestVariantB(t *testing.T) {
	ev, _, flow := newTestEvaluator()
	ctx := context.Background()
	now := time.Now()
	// Данные перестают поступать (HEAD успешен).
	flow.Set(false)
	if st := ev.Tick(ctx, now); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect (критерий данных не подтверждён)", st)
	}
	// suspect сохраняется при повторных проверках без данных.
	if st := ev.Tick(ctx, now.Add(5*time.Second)); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect", st)
	}
	if ev.RecoveredByData(ctx) {
		t.Error("восстановление подтверждено данными при остановившемся потоке")
	}
	// Данные поступают — verified, восстановление подтверждено данными.
	flow.Set(true)
	if st := ev.Tick(ctx, now.Add(10*time.Second)); st != StateVerified {
		t.Fatalf("state = %v, хотим verified", st)
	}
	if !ev.RecoveredByData(ctx) {
		t.Error("восстановление не подтверждено данными")
	}
}

// TestSingleAddressNotGeneralFailure — один недоступный адрес не доказывает
// общий отказ: путь suspect (вторая цель жива), перепроверка не подтверждает
// unavailable.
func TestSingleAddressNotGeneralFailure(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	pair.SetTarget(0, false)
	if st := ev.Tick(ctx, time.Now()); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect (вторая цель жива)", st)
	}
	if st := ev.Recheck(ctx, time.Now()); st != StateSuspect {
		t.Fatalf("recheck = %v, хотим suspect (общий отказ не доказан)", st)
	}
	if ev.DegradedConfirmed(time.Now(), DegradedBenchmark) {
		t.Error("отказ подтверждён при живой второй цели")
	}
}

// TestRecoveryConfirmedByData — восстановление после unavailable подтверждается
// данными: цели отвечают и данные поступают.
func TestRecoveryConfirmedByData(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	now := time.Now()
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	ev.Tick(ctx, now)
	ev.Recheck(ctx, now)
	if ev.State() != StateUnavailable {
		t.Fatalf("state = %v, хотим unavailable", ev.State())
	}
	// Цели восстановились, данные поступают: новое наблюдение — verified.
	pair.SetTarget(0, true)
	pair.SetTarget(1, true)
	if st := ev.Tick(ctx, now.Add(5*time.Second)); st != StateVerified {
		t.Fatalf("tick = %v, хотим verified", st)
	}
	if !ev.RecoveredByData(ctx) {
		t.Error("восстановление не подтверждено данными")
	}
}

// TestObserverComparison — при одинаковом отказе наблюдатель 5 с обнаруживает
// suspect раньше наблюдателя 30 с (компромисс скорости и нагрузки).
func TestObserverComparison(t *testing.T) {
	detect := func(interval time.Duration) time.Duration {
		ev, pair, _ := newTestEvaluator()
		ctx := context.Background()
		start := time.Now()
		clock := testkit.NewFakeClock(start)
		pair.SetTarget(0, false)
		pair.SetTarget(1, false)
		for {
			clock.Advance(interval)
			if ev.Tick(ctx, clock.Now()) == StateSuspect {
				return clock.Now().Sub(start)
			}
			if clock.Now().Sub(start) > 120*time.Second {
				return -1
			}
		}
	}
	d5 := detect(CurrentObserver)
	d30 := detect(ProposedObserver)
	if d5 <= 0 || d30 <= 0 {
		t.Fatalf("обнаружение не состоялось: d5=%v d30=%v", d5, d30)
	}
	if d5 >= d30 {
		t.Errorf("наблюдатель 5с (%v) должен обнаруживать suspect раньше 30с (%v)", d5, d30)
	}
}
