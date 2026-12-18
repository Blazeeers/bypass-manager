package pathquality

//INC-0001-B: отсутствие спроса, отсутствие телеметрии и остановка
// ожидаемой передачи различаются; отсутствие критерия данных — не успех.

import (
	"context"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

// TestDataCriterionTriStates — трёхзначный критерий: спрос/телеметрия/передача.
func TestDataCriterionTriStates(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	now := time.Now()
	// Обе цели отвечают.
	pair.SetTarget(0, true)
	pair.SetTarget(1, true)
	// Остановка ожидаемой передачи при подтверждённом спросе → suspect.
	ev.SetDataCriterionTri(func(context.Context) DataState { return DataStopped })
	if st := ev.Tick(ctx, now); st != StateSuspect {
		t.Errorf("DataStopped: state = %v, хотим suspect", st)
	}
	// Простой (спроса нет) допустим → verified.
	ev.SetDataCriterionTri(func(context.Context) DataState { return DataNoDemand })
	if st := ev.Tick(ctx, now.Add(time.Second)); st != StateVerified {
		t.Errorf("DataNoDemand: state = %v, хотим verified", st)
	}
	if !ev.RecoveredByData(ctx) {
		t.Error("DataNoDemand: восстановление не подтверждено (простой допустим)")
	}
	// Отсутствие телеметрии → критерий не подтверждён → suspect (не verified).
	ev.SetDataCriterionTri(func(context.Context) DataState { return DataUnknown })
	if st := ev.Tick(ctx, now.Add(2*time.Second)); st != StateSuspect {
		t.Errorf("DataUnknown: state = %v, хотим suspect (критерий не подтверждён)", st)
	}
	if ev.RecoveredByData(ctx) {
		t.Error("DataUnknown: восстановление подтверждено без телеметрии")
	}
}

// M01: подтверждённый отказ не возвращается в suspect на каждом последующем
// тике без новых оснований (ответа цели): состояние остаётся подтверждённым.
func TestConfirmedFailureStaysConfirmed(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	now := time.Now()
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	ev.Tick(ctx, now)
	if st := ev.Recheck(ctx, now.Add(time.Second)); st != StateUnavailable {
		t.Fatalf("recheck = %v, хотим unavailable", st)
	}
	faultAt, _, confirmedAt := ev.FaultTimestamps()
	// Последующие тики при всё той же молчащей цели: подтверждение сохраняется.
	for i := 1; i <= 3; i++ {
		if st := ev.Tick(ctx, now.Add(time.Duration(i+1)*time.Second)); st != StateUnavailable {
			t.Errorf("тик %d: state = %v, хотим unavailable (подтверждённый отказ не деградирует)", i, st)
		}
	}
	faultAt2, _, confirmedAt2 := ev.FaultTimestamps()
	if !faultAt.Equal(faultAt2) || !confirmedAt.Equal(confirmedAt2) {
		t.Error("метки времени отказа изменились без новых оснований")
	}
	if !ev.DegradedConfirmed(now.Add(10*time.Second), DegradedBenchmark) {
		t.Error("ориентир подтверждения потерян при повторных тиках")
	}
	// Новое основание — ответ цели: suspect (восстановление не подтверждено данными).
	pair.SetTarget(1, true)
	if st := ev.Tick(ctx, now.Add(10*time.Second)); st != StateSuspect {
		t.Errorf("ответ цели: state = %v, хотим suspect", st)
	}
}

// TestNoDataCriterionNotSuccess — отсутствие критерия данных не считается
// успехом: verified без телеметрии не выставляется.
func TestNoDataCriterionNotSuccess(t *testing.T) {
	pair := testkit.NewTargetPair()
	ev := New(pair.Probe(0), nil)
	ev.SetProbe(1, pair.Probe(1))
	ctx := context.Background()
	// Критерий данных не задан (nil): телеметрии нет → не verified.
	if st := ev.Tick(ctx, time.Now()); st == StateVerified {
		t.Error("verified без критерия данных: отсутствие телеметрии не должно быть успехом")
	}
}
