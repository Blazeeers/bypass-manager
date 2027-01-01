package main

// pathMonitor — единая оценка качества пути наблюдателя (INC-0001, этап 4):
// две локальные цели и критерий данных через internal/component/pathquality.
// Наблюдатель (внешний и внутренний исполнитель) использует одну оценку;
// состояние пути отражается отдельно от сеанса и процесса. Монитор только
// измеряет: автолечение выключено, рестарты не инициируются.
//
// M01: одиночный и парный режимы сведены к одному правилу оценки; критерий
// данных опрашивается в обоих режимах; пробы выполняются вне mu (состояние
// читается без ожидания сети); результат снимается с временем измерения.

import (
	"context"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/pathquality"
)

// pathProbe — проба одной локальной цели (nil — цель не привязана: проба
// не отправляется).
type pathProbe func(ctx context.Context) error

// pathData — критерий потока данных с контекстом поколения проверки (M01).
type pathData func(ctx context.Context) pathquality.DataState

// pathMonitor — оценщик пути с швом для тестов (probes/data внедряются).
type pathMonitor struct {
	mu       sync.Mutex
	ev       *pathquality.Evaluator
	probes   [2]pathProbe
	data     pathData
	interval time.Duration
	last     string    // последнее измеренное состояние пути
	measured time.Time // время последнего измерения (снимок свежести)
}

func newPathMonitor(p0, p1 pathProbe, data pathData, interval time.Duration) *pathMonitor {
	if interval <= 0 {
		interval = pathquality.CurrentObserver
	}
	m := &pathMonitor{probes: [2]pathProbe{p0, p1}, data: data, interval: interval}
	// Проба не отправляется при отсутствии привязки цели: nil-адаптер.
	m.ev = pathquality.New(m.probe(0), nil)
	m.ev.SetProbe(1, m.probe(1))
	if data != nil {
		m.ev.SetDataCriterionTri(pathquality.DataCriterionTri(data))
	} else {
		// No configured stream means no demand. An explicit criterion returning
		// DataUnknown must still prevent a verified verdict.
		m.ev.SetDataCriterionTri(func(context.Context) pathquality.DataState { return pathquality.DataNoDemand })
	}
	return m
}

// probe — адаптер pathquality.Probe к pathProbe; nil-цель → цель молчит.
func (m *pathMonitor) probe(i int) pathquality.Probe {
	p := m.probes[i]
	if p == nil {
		return nil
	}
	return func(ctx context.Context, _ string) error { return p(ctx) }
}

// singleTarget — вторая цель не привязана: проба не отправляется.
func (m *pathMonitor) singleTarget() bool {
	return m.probes[1] == nil
}

// evaluate — единое правило оценки для одиночного и парного режимов (M01).
//
// Одиночный режим (вторая цель не привязана): основная цель — это и есть
// путь; резервной цели для «общего отказа» нет. Критерий данных опрашивается
// в обоих режимах: успешный HEAD при ожидаемом, но остановившемся потоке
// (DataStopped) не даёт общего verified; отсутствие телеметрии (DataUnknown)
// не подтверждает успех; простой (DataNoDemand) допустим; критерий не
// задан — поток не ожидается.
//
// Отсутствующая цель (nil, не привязана) отличается от отрицательного ответа:
// она не опрашивается. При отсутствии всех целей nil не вызывается и запрос
// в обход профиля не отправляется — состояние unknown.
func (m *pathMonitor) evaluate(ctx context.Context, now time.Time) string {
	if m.singleTarget() {
		if m.probes[0] == nil {
			return "unknown" // нет привязанных целей: нет данных для оценки
		}
		if m.probes[0](ctx) != nil {
			return "unavailable"
		}
		if m.data == nil {
			return "verified" // поток не ожидается — простой допустим
		}
		switch m.data(ctx) {
		case pathquality.DataOK, pathquality.DataNoDemand:
			return "verified"
		default: // DataStopped, DataUnknown: критерий данных не подтверждён
			return "suspect"
		}
	}
	return pathState(m.ev.Tick(ctx, now))
}

// tick — одна проверка наблюдателя: пробы целей + критерий данных.
// Возвращает строку состояния пути для health/doctor.
func (m *pathMonitor) tick(ctx context.Context, now time.Time) string {
	state := m.evaluate(ctx, now)
	m.record(state, now)
	return state
}

// recheck — перепроверка suspect: подтверждение отказа пути. В одиночном
// режиме состояние определяется тем же правилом (единственная цель — это
// и есть путь; отдельного подтверждения общего отказа не требуется).
func (m *pathMonitor) recheck(ctx context.Context, now time.Time) string {
	var state string
	if m.singleTarget() {
		state = m.evaluate(ctx, now)
	} else {
		state = pathState(m.ev.Recheck(ctx, now))
	}
	m.record(state, now)
	return state
}

// record — снимок результата: состояние и время измерения (M01). Блокировка
// не удерживается во время сетевого ожидания: пробы выполнены вне mu.
func (m *pathMonitor) record(state string, now time.Time) {
	m.mu.Lock()
	m.last = state
	m.measured = now
	m.mu.Unlock()
}

// state — текущее состояние пути (строка для health/doctor): последнее
// измерение; до первого измерения — unknown.
func (m *pathMonitor) state() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == "" {
		return "unknown"
	}
	return m.last
}

// measuredAt — время последнего измерения пути (снимок свежести, M01).
func (m *pathMonitor) measuredAt() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.measured
}

// pathState — состояние pathquality в строку пути (отдельно от сеанса/процесса).
func pathState(s pathquality.State) string {
	switch s {
	case pathquality.StateVerified:
		return "verified"
	case pathquality.StateSuspect:
		return "suspect"
	case pathquality.StateUnavailable:
		return "unavailable"
	}
	return "unknown"
}

// Keep the next sample inside the daemon's 15s freshness window.
// Count from the beginning of the probe, including its network latency.
func (m *pathMonitor) nextDelay(state string, elapsed time.Duration) time.Duration {
	interval := m.interval
	if state == "verified" && interval == pathquality.CurrentObserver {
		interval = 10 * time.Second
	}
	return max(time.Second, interval-elapsed)
}
