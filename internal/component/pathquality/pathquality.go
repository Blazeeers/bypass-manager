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
// HEAD успешен, но ожидаемые данные перестали поступать). ctx — контекст
// поколения проверки: потоковый запрос отменяется вместе с наблюдателем (M01).
type DataCriterion func(ctx context.Context) bool

// DataState — трёхзначный критерий потока данных (INC-0001-B): отсутствие
// спроса, отсутствие телеметрии и остановка ожидаемой передачи различаются.
type DataState int

const (
	// DataUnknown — телеметрии нет: качество передачи неизвестно (не
	// подтверждение и не отказ; отсутствие измерений показывается как unknown).
	DataUnknown DataState = iota
	// DataOK — данные поступают.
	DataOK
	// DataStopped — ожидаемая передача остановлена при подтверждённом спросе.
	DataStopped
	// DataNoDemand — спроса нет: простой допустим, не отказ.
	DataNoDemand
)

// DataCriterionTri — трёхзначный критерий потока данных (предпочитается
// DataCriterion, когда задан). ctx — контекст поколения проверки (M01).
type DataCriterionTri func(ctx context.Context) DataState

// Evaluator — оценка пути по двум целям с перепроверкой и критерием данных.
// Часы внедряются (testkit.FakeClock); пробы и критерий — внедряемые.
//
// Метки времени разделены: свежесть сигнала (suspectSince, faultAt) и
// задержка обнаружения (confirmedAt−faultAt). Ориентир 60 с сравнивается
// с задержкой обнаружения, а не со свежестью подтверждения.
type Evaluator struct {
	mu           sync.Mutex
	probes       [2]Probe
	dataOK       DataCriterion
	dataTri      DataCriterionTri
	state        State
	suspectSince time.Time // первое наблюдение отказа (любая цель)
	faultAt      time.Time // первое наблюдение отказа обеих целей
	confirmedAt  time.Time // время подтверждения отказа (Recheck)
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

// SetDataCriterionTri задаёт трёхзначный критерий потока данных (предпочитается
// DataCriterion): отсутствие спроса, отсутствие телеметрии и остановка
// ожидаемой передачи различаются (INC-0001-B).
func (e *Evaluator) SetDataCriterionTri(f DataCriterionTri) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dataTri = f
}

// dataStateOf — текущий критерий данных: трёхзначный (если задан), иначе
// булев DataCriterion; критерий не задан — телеметрии нет (DataUnknown,
// не успех). Вызывается вне mu (критерий может выполняться в сети).
func dataStateOf(ctx context.Context, tri DataCriterionTri, ok DataCriterion) DataState {
	if tri != nil {
		return tri(ctx)
	}
	if ok != nil {
		if ok(ctx) {
			return DataOK
		}
		return DataStopped
	}
	return DataUnknown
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
// Пробы и критерий выполняются вне mu: блокировка чтения состояния не
// удерживается во время сетевого ожидания (M01). Подтверждённый отказ
// (StateUnavailable) не возвращается в suspect на каждом тике без новых
// оснований (ответа цели): состояние остаётся подтверждённым.
func (e *Evaluator) Tick(ctx context.Context, now time.Time) State {
	e.mu.Lock()
	p0, p1 := e.probes[0], e.probes[1]
	dataTri, dataOK := e.dataTri, e.dataOK
	cur := e.state
	e.mu.Unlock()
	ok0, ok1 := probeOK(ctx, p0), probeOK(ctx, p1)
	// Критерий данных: спрос/телеметрия/передача. Простой (DataNoDemand) допустим;
	// отсутствие телеметрии (DataUnknown) и остановка передачи (DataStopped)
	// не подтверждают verified (критерий данных не подтверждён → suspect).
	ds := dataStateOf(ctx, dataTri, dataOK)
	data := ds == DataOK || ds == DataNoDemand
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case ok0 && ok1 && data:
		e.state = StateVerified
		e.suspectSince = time.Time{}
		e.faultAt = time.Time{}
		e.confirmedAt = time.Time{}
	case ok0 || ok1:
		// Одна цель доступна — suspect (общий отказ не доказан), пока
		// критерий данных не подтверждён или вторая цель не ответит.
		e.state = StateSuspect
		if e.suspectSince.IsZero() {
			e.suspectSince = now
		}
	default:
		if cur == StateUnavailable {
			// Подтверждённый отказ: без ответа цели новых оснований нет —
			// состояние остаётся подтверждённым (M01).
			break
		}
		// Обе цели молчат: suspect с момента первого отказа; подтверждение —
		// перепроверкой (Recheck), не одним наблюдением. faultAt — момент
		// первого наблюдения отказа обеих целей (отсчёт задержки обнаружения).
		e.state = StateSuspect
		if e.suspectSince.IsZero() {
			e.suspectSince = now
		}
		if e.faultAt.IsZero() {
			e.faultAt = now
		}
	}
	return e.state
}

// probeOK — проба цели вне mu; nil-проба (цель не привязана) не вызывается.
func probeOK(ctx context.Context, p Probe) bool {
	if p == nil {
		return false
	}
	return p(ctx, "") == nil
}

// Recheck — перепроверка suspect: если обе цели по-прежнему молчат, отказ
// подтверждён (StateUnavailable); иначе путь восстановлен (StateVerified при
// данных) или остаётся suspect. now — время перепроверки. Пробы выполняются
// вне mu (M01).
func (e *Evaluator) Recheck(ctx context.Context, now time.Time) State {
	e.mu.Lock()
	p0, p1 := e.probes[0], e.probes[1]
	dataTri, dataOK := e.dataTri, e.dataOK
	cur := e.state
	e.mu.Unlock()
	if cur != StateSuspect {
		return cur
	}
	ok0, ok1 := probeOK(ctx, p0), probeOK(ctx, p1)
	ds := dataStateOf(ctx, dataTri, dataOK)
	data := ds == DataOK || ds == DataNoDemand
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case ok0 && ok1 && data:
		e.state = StateVerified
		e.suspectSince = time.Time{}
		e.faultAt = time.Time{}
		e.confirmedAt = time.Time{}
	case ok0 || ok1:
		e.state = StateSuspect // одна цель жива — общий отказ не доказан
	default:
		e.state = StateUnavailable // обе молчат — отказ подтверждён перепроверкой
		e.confirmedAt = now
	}
	return e.state
}

// DegradedConfirmed — соблюдён ли ориентир подтверждения отказа (до 60 с):
// задержка обнаружения confirmedAt−faultAt <= benchmark. Свежесть подтверждения
// (now−confirmedAt) не смешивается с задержкой обнаружения.
func (e *Evaluator) DegradedConfirmed(now time.Time, benchmark time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state != StateUnavailable || e.confirmedAt.IsZero() || e.faultAt.IsZero() {
		return false
	}
	return e.confirmedAt.Sub(e.faultAt) <= benchmark
}

// FaultTimestamps — метки времени стенда: первое наблюдение отказа обеих
// целей, первое наблюдение suspect и время подтверждения (задержка
// обнаружения = confirmedAt−faultAt).
func (e *Evaluator) FaultTimestamps() (faultAt, firstSuspectAt, confirmedAt time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.faultAt, e.suspectSince, e.confirmedAt
}

// RecoveredByData — восстановление подтверждено данными: путь verified и
// критерий данных подтверждён (вариант B: suspect сохраняется, пока данные
// не поступают, даже при успешном HEAD). Простой (DataNoDemand) подтверждает.
// Критерий вызывается вне mu с контекстом проверки (M01).
func (e *Evaluator) RecoveredByData(ctx context.Context) bool {
	e.mu.Lock()
	tri, ok := e.dataTri, e.dataOK
	st := e.state
	e.mu.Unlock()
	if st != StateVerified {
		return false
	}
	ds := dataStateOf(ctx, tri, ok)
	return ds == DataOK || ds == DataNoDemand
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
