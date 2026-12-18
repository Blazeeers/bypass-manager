package main

// pathMonitor — единая оценка качества пути наблюдателя (INC-0001, этап 4):
// две локальные цели и критерий данных через internal/component/pathquality.
// Наблюдатель (внешний и внутренний исполнитель) использует одну оценку;
// состояние пути отражается отдельно от сеанса и процесса. Монитор только
// измеряет: автолечение выключено, рестарты не инициируются.

import (
	"context"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/pathquality"
)

// pathProbe — проба одной локальной цели (nil — цель не привязана: проба
// не отправляется).
type pathProbe func(ctx context.Context) error

// pathMonitor — оценщик пути с швом для тестов (probes/data внедряются).
type pathMonitor struct {
	mu       sync.Mutex
	ev       *pathquality.Evaluator
	probes   [2]pathProbe
	data     func() pathquality.DataState
	interval time.Duration
}

func newPathMonitor(p0, p1 pathProbe, data func() pathquality.DataState, interval time.Duration) *pathMonitor {
	if interval <= 0 {
		interval = pathquality.CurrentObserver
	}
	m := &pathMonitor{probes: [2]pathProbe{p0, p1}, data: data, interval: interval}
	// Проба не отправляется при отсутствии привязки цели: nil-адаптер.
	m.ev = pathquality.New(m.probe(0), nil)
	m.ev.SetProbe(1, m.probe(1))
	if data != nil {
		m.ev.SetDataCriterionTri(data)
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

// singleTarget — вторая цель не привязана: проба не отправляется. Одиночная
// оценка: цель отвечает → verified; молчит → unavailable (единственная цель —
// это и есть путь; резервной цели для «общего отказа» нет).
func (m *pathMonitor) singleTarget() bool {
	return m.probes[1] == nil
}

// tick — одна проверка наблюдателя: пробы целей + критерий данных.
// Возвращает строку состояния пути для health/doctor.
func (m *pathMonitor) tick(ctx context.Context, now time.Time) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.singleTarget() {
		if m.probes[0](ctx) == nil {
			return "verified"
		}
		return "unavailable"
	}
	return pathState(m.ev.Tick(ctx, now))
}

// recheck — перепроверка suspect: подтверждение отказа пути. В одиночном
// режиме состояние уже определено пробой (verified/unavailable).
func (m *pathMonitor) recheck(ctx context.Context, now time.Time) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.singleTarget() {
		if m.probes[0](ctx) == nil {
			return "verified"
		}
		return "unavailable"
	}
	return pathState(m.ev.Recheck(ctx, now))
}

// state — текущее состояние пути (строка для health/doctor).
func (m *pathMonitor) state() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.singleTarget() {
		return "unknown"
	}
	return pathState(m.ev.State())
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
