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
	ev.SetDataCriterionTri(func() DataState { return DataStopped })
	if st := ev.Tick(ctx, now); st != StateSuspect {
		t.Errorf("DataStopped: state = %v, хотим suspect", st)
	}
	// Простой (спроса нет) допустим → verified.
	ev.SetDataCriterionTri(func() DataState { return DataNoDemand })
	if st := ev.Tick(ctx, now.Add(time.Second)); st != StateVerified {
		t.Errorf("DataNoDemand: state = %v, хотим verified", st)
	}
	if !ev.RecoveredByData() {
		t.Error("DataNoDemand: восстановление не подтверждено (простой допустим)")
	}
	// Отсутствие телеметрии → критерий не подтверждён → suspect (не verified).
	ev.SetDataCriterionTri(func() DataState { return DataUnknown })
	if st := ev.Tick(ctx, now.Add(2*time.Second)); st != StateSuspect {
		t.Errorf("DataUnknown: state = %v, хотим suspect (критерий не подтверждён)", st)
	}
	if ev.RecoveredByData() {
		t.Error("DataUnknown: восстановление подтверждено без телеметрии")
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
