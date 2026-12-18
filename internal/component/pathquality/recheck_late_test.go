package pathquality

// TestRecheckLate — H03: Recheck присваивает degradedAt=now, и проверка
// сразу после него сравнивает ноль с 60 секундами: сценарий с отказом в
// начале, suspect через 1 с и подтверждением через 121 с проходил критерий.
// Оценка соблюдения лимита сравнивает confirmedAt−faultAt с ориентиром.

import (
	"context"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

// TestRecheckLate — подтверждение отказа через 121 с после начала не
// соблюдает ориентир 60 с: состояние подтверждает отказ, оценка лимита — false.
func TestRecheckLate(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Now())
	t0 := clock.Now()
	// Tick при двух доступных целях.
	if st := ev.Tick(ctx, t0); st != StateVerified {
		t.Fatalf("state = %v, хотим verified", st)
	}
	// Отказ обеих целей в момент t0.
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	// Suspect через 1 с.
	if st := ev.Tick(ctx, t0.Add(time.Second)); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect", st)
	}
	// Подтверждение через 121 с.
	confirmed := t0.Add(121 * time.Second)
	if st := ev.Recheck(ctx, confirmed); st != StateUnavailable {
		t.Fatalf("recheck = %v, хотим unavailable", st)
	}
	// Оценка соблюдения лимита: задержка обнаружения 121 с > 60 с → false.
	if ev.DegradedConfirmed(confirmed, DegradedBenchmark) {
		t.Error("отказ, подтверждённый через 121 с, прошёл критерий 60 с")
	}
}

// TestRecheckLateBoundary — граница ориентира: 59/60/61/121 с и разные фазы
// интервалов наблюдателя.
func TestRecheckLateBoundary(t *testing.T) {
	cases := []struct {
		latency time.Duration // задержка от первого отказа до подтверждения
		want    bool
	}{
		{59 * time.Second, true},
		{60 * time.Second, true},
		{61 * time.Second, false},
		{121 * time.Second, false},
	}
	for _, c := range cases {
		for _, phase := range []time.Duration{0, 3 * time.Second} {
			name := formatLatency(c.latency)
			if phase > 0 {
				name += "-фаза"
			}
			t.Run(name, func(t *testing.T) {
				ev, pair, _ := newTestEvaluator()
				ctx := context.Background()
				clock := testkit.NewFakeClock(time.Now())
				t0 := clock.Now()
				ev.Tick(ctx, t0)
				pair.SetTarget(0, false)
				pair.SetTarget(1, false)
				// Первый отказ обнаружен на наблюдении с фазой интервала.
				first := t0.Add(phase)
				if st := ev.Tick(ctx, first); st != StateSuspect {
					t.Fatalf("state = %v, хотим suspect", st)
				}
				confirmed := first.Add(c.latency)
				if st := ev.Recheck(ctx, confirmed); st != StateUnavailable {
					t.Fatalf("recheck = %v, хотим unavailable", st)
				}
				if got := ev.DegradedConfirmed(confirmed, DegradedBenchmark); got != c.want {
					t.Errorf("DegradedConfirmed(latency=%v) = %v, хотим %v", c.latency, got, c.want)
				}
			})
		}
	}
}

// TestRecheckLateRepeatAfterRecovery — повторный отказ после восстановления:
// метрики сбрасываются, лимит считается от нового отказа.
func TestRecheckLateRepeatAfterRecovery(t *testing.T) {
	ev, pair, _ := newTestEvaluator()
	ctx := context.Background()
	clock := testkit.NewFakeClock(time.Now())
	t0 := clock.Now()
	ev.Tick(ctx, t0)
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	ev.Tick(ctx, t0.Add(time.Second))
	if st := ev.Recheck(ctx, t0.Add(121*time.Second)); st != StateUnavailable {
		t.Fatalf("recheck = %v, хотим unavailable", st)
	}
	if ev.DegradedConfirmed(t0.Add(121*time.Second), DegradedBenchmark) {
		t.Error("поздний отказ первого цикла прошёл критерий")
	}
	// Восстановление: данные и обе цели.
	pair.SetTarget(0, true)
	pair.SetTarget(1, true)
	t1 := t0.Add(130 * time.Second)
	if st := ev.Tick(ctx, t1); st != StateVerified {
		t.Fatalf("tick = %v, хотим verified", st)
	}
	// Новый отказ: suspect через 1 с, подтверждение через 10 с — в лимите.
	pair.SetTarget(0, false)
	pair.SetTarget(1, false)
	if st := ev.Tick(ctx, t1.Add(time.Second)); st != StateSuspect {
		t.Fatalf("state = %v, хотим suspect", st)
	}
	confirmed := t1.Add(11 * time.Second)
	if st := ev.Recheck(ctx, confirmed); st != StateUnavailable {
		t.Fatalf("recheck = %v, хотим unavailable", st)
	}
	if !ev.DegradedConfirmed(confirmed, DegradedBenchmark) {
		t.Error("своевременный отказ второго цикла не прошёл критерий (метрики не сброшены?)")
	}
}

func formatLatency(d time.Duration) string {
	return formatSeconds(int(d.Seconds())) + "s"
}

func formatSeconds(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
