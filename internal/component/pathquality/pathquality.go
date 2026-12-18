// Package pathquality — оценка качества сетевого пути сеанса (PR 09,
// INC-0001): две контрольные цели, перепроверка и критерий данных. Один
// недоступный адрес не доказывает общий отказ; восстановление подтверждается
// данными. Наблюдатель — с настраиваемым интервалом (текущий 5 с, предложенный
// 30 с); ориентир подтверждения отказа — до 60 с при включённых пробах.
//
// Пакет — чистая оценка без I/O: пробы и критерий данных внедряются, часы —
// из testkit.FakeClock (управляемое время). Демон/наблюдатель используют его
// как единственную оценку пути (две конкурирующие оценки исключены).
package pathquality

import (
	"context"
	"sync"
	"time"
)

// Состояние качества пути.
type State int

const (
	// StateUnknown — оценка не выполнялась.
	StateUnknown State = iota
	// StateVerified — обе цели отвечают и данные поступают.
	StateVerified
	// StateSuspect — одна цель недоступна или критерий данных не подтверждён.
	StateSuspect
	// StateUnavailable — обе цели недоступны (отказ подтверждён перепроверкой).
	StateUnavailable
)

func (s State) String() string {
	switch s {
	case StateVerified:
		return "verified"
	case StateSuspect:
		return "suspect"
	case StateUnavailable:
		return "unavailable"
	}
	return "unknown"
}

// Probe — проверка одной контрольной цели (nil — цель молчит/недоступна).
type Probe func(ctx context.Context, target string) error

// DataCriterion — критерий потока данных: данные поступают ли (вариант B:
// HEAD успешен, но ожидаемые данные перестали поступать).
type DataCriterion func() bool

// Evaluator — оценка пути по двум целям с перепроверкой и критерием данных.
// Часы внедряются (testkit.FakeClock); пробы и критерий — внедряемые.
type Evaluator struct {
	mu           sync.Mutex
	probes       [2]Probe
	dataOK       DataCriterion
	state        State
	suspectSince time.Time
	degradedAt   time.Time
}

// New — оценщик с двумя целями, пробой и критерием данных.
func New(probe Probe, dataOK DataCriterion) *Evaluator {
	return &Evaluator{probes: [2]Probe{probe, probe}, dataOK: dataOK, state: StateUnknown}
}

// SetProbe задаёт пробу цели (0 или 1).
func (e *Evaluator) SetProbe(i int, p Probe) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i >= 0 && i < 2 {
		e.probes[i] = p
	}
}

// State — текущее состояние качества пути.
func (e *Evaluator) State() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

// Tick — одна проверка наблюдателя: пробы обеих целей + критерий данных.
// Возвращает состояние после проверки. Перепроверка suspect выполняется
// отдельным вызовом (Recheck); подтверждение отказа — DegradedConfirmed.
func (e *Evaluator) Tick(ctx context.Context, now time.Time) State {
	e.mu.Lock()
	defer e.mu.Unlock()
	ok0, ok1 := e.probeOK(ctx, 0), e.probeOK(ctx, 1)
	data := e.dataOK == nil || e.dataOK()
	switch {
	case ok0 && ok1 && data:
		e.state = StateVerified
		e.suspectSince = time.Time{}
	case ok0 || ok1:
		// Одна цель доступна — suspect (общий отказ не доказан), пока
		// критерий данных не подтверждён или вторая цель не ответит.
		e.state = StateSuspect
		if e.suspectSince.IsZero() {
			e.suspectSince = now
		}
	default:
		// Обе цели молчат: suspect с момента первого отказа; подтверждение —
		// перепроверкой (Recheck), не одним наблюдением.
		e.state = StateSuspect
		if e.suspectSince.IsZero() {
			e.suspectSince = now
		}
	}
	return e.state
}

func (e *Evaluator) probeOK(ctx context.Context, i int) bool {
	p := e.probes[i]
	if p == nil {
		return false
	}
	return p(ctx, "") == nil
}

// Recheck — перепроверка suspect: если обе цели по-прежнему молчат, отказ
// подтверждён (StateUnavailable); иначе путь восстановлен (StateVerified при
// данных) или остаётся suspect. now — время перепроверки.
func (e *Evaluator) Recheck(ctx context.Context, now time.Time) State {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state != StateSuspect {
		return e.state
	}
	ok0, ok1 := e.probeOK(ctx, 0), e.probeOK(ctx, 1)
	data := e.dataOK == nil || e.dataOK()
	switch {
	case ok0 && ok1 && data:
		e.state = StateVerified
		e.suspectSince = time.Time{}
	case ok0 || ok1:
		e.state = StateSuspect // одна цель жива — общий отказ не доказан
	default:
		e.state = StateUnavailable // обе молчат — отказ подтверждён перепроверкой
		e.degradedAt = now
	}
	return e.state
}

// DegradedConfirmed — подтверждён ли отказ и с какого момента (для ориентира
// пути до 60 с): now - degradedAt <= benchmark.
func (e *Evaluator) DegradedConfirmed(now time.Time, benchmark time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state == StateUnavailable && !e.degradedAt.IsZero() && now.Sub(e.degradedAt) <= benchmark
}

// RecoveredByData — восстановление подтверждено данными: путь verified и
// критерий данных подтверждён (вариант B: suspect сохраняется, пока данные
// не поступают, даже при успешном HEAD).
func (e *Evaluator) RecoveredByData() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state != StateVerified {
		return false
	}
	return e.dataOK == nil || e.dataOK()
}

// SuspectDuration — как долго путь в suspect (для сравнения наблюдателей).
func (e *Evaluator) SuspectDuration(now time.Time) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.suspectSince.IsZero() {
		return 0
	}
	return now.Sub(e.suspectSince)
}

// Интервалы наблюдателя и ориентир отказа (конфигурация наблюдателя:
// текущий 5 с, предложенный 30 с; ориентир подтверждения отказа — до 60 с).
const (
	// CurrentObserver — текущий интервал наблюдателя.
	CurrentObserver = 5 * time.Second
	// ProposedObserver — предложенный интервал наблюдателя.
	ProposedObserver = 30 * time.Second
	// DegradedBenchmark — ориентир подтверждения отказа.
	DegradedBenchmark = 60 * time.Second
)
