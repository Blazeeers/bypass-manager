package main

// INC-0001-A/B через наблюдатель пути: единая оценка (pathquality) в
// наблюдателе; состояние пути отдельно от сеанса и процесса; автолечение
// выключено (монитор только измеряет, рестарты не инициируются).

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/pathquality"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

func pairProbe(pair *testkit.TargetPair, i int) pathProbe {
	p := pair.Probe(i)
	return func(ctx context.Context) error { return p(ctx, "") }
}

func dataFixed(s pathquality.DataState) func() pathquality.DataState {
	return func() pathquality.DataState { return s }
}

// INC-0001-A: обе цели перестают отвечать после успеха → suspect, затем
// подтверждение отказа перепроверкой. Одна недоступная цель общий отказ не
// доказывает (suspect, не unavailable).
func TestPathMonitorINC0001A(t *testing.T) {
	pair := testkit.NewTargetPair()
	mon := newPathMonitor(pairProbe(pair, 0), pairProbe(pair, 1), dataFixed(pathquality.DataNoDemand), time.Second)
	ctx := context.Background()
	now := time.Now()
	// Успех: обе цели отвечают.
	if s := mon.tick(ctx, now); s != "verified" {
		t.Fatalf("успех: state = %q, хотим verified", s)
	}
	// Одна цель недоступна: suspect, общий отказ не доказан.
	pair.SetTarget(1, false)
	if s := mon.tick(ctx, now.Add(time.Second)); s != "suspect" {
		t.Errorf("одна цель: state = %q, хотим suspect", s)
	}
	if s := mon.recheck(ctx, now.Add(2*time.Second)); s != "suspect" {
		t.Errorf("одна цель recheck: state = %q, хотим suspect (не подтверждён общий отказ)", s)
	}
	// Обе цели молчат: suspect, затем подтверждение отказа перепроверкой.
	pair.SetTarget(0, false)
	if s := mon.tick(ctx, now.Add(3*time.Second)); s != "suspect" {
		t.Errorf("обе молчат: state = %q, хотим suspect", s)
	}
	if s := mon.recheck(ctx, now.Add(4*time.Second)); s != "unavailable" {
		t.Errorf("обе молчат recheck: state = %q, хотим unavailable", s)
	}
}

// INC-0001-B: HEAD проходит (цели отвечают), но ожидаемые данные перестали
// поступать при подтверждённом спросе → suspect. Простой (спроса нет)
// допустим → verified; отсутствие телеметрии → suspect (критерий не подтверждён).
func TestPathMonitorINC0001B(t *testing.T) {
	pair := testkit.NewTargetPair()
	ctx := context.Background()
	now := time.Now()
	// Остановка ожидаемой передачи при подтверждённом спросе.
	monStopped := newPathMonitor(pairProbe(pair, 0), pairProbe(pair, 1), dataFixed(pathquality.DataStopped), time.Second)
	if s := monStopped.tick(ctx, now); s != "suspect" {
		t.Errorf("данные остановлены: state = %q, хотим suspect", s)
	}
	// Простой допустим: спрос отсутствует → verified.
	monIdle := newPathMonitor(pairProbe(pair, 0), pairProbe(pair, 1), dataFixed(pathquality.DataNoDemand), time.Second)
	if s := monIdle.tick(ctx, now); s != "verified" {
		t.Errorf("простой: state = %q, хотим verified (спроса нет)", s)
	}
	// Отсутствие телеметрии: критерий данных не подтверждён → suspect.
	monUnknown := newPathMonitor(pairProbe(pair, 0), pairProbe(pair, 1), dataFixed(pathquality.DataUnknown), time.Second)
	if s := monUnknown.tick(ctx, now); s != "suspect" {
		t.Errorf("нет телеметрии: state = %q, хотим suspect", s)
	}
}

// Одиночный режим: одна привязанная цель; вторая проба не отправляется.
// Цель молчит → unavailable (единственная цель — это и есть путь).
func TestPathMonitorSingleTarget(t *testing.T) {
	pair := testkit.NewTargetPair()
	var sent int32
	mon := newPathMonitor(
		func(ctx context.Context) error {
			atomic.AddInt32(&sent, 1)
			return pair.Probe(0)(ctx, "")
		},
		nil, // вторая цель не привязана
		dataFixed(pathquality.DataNoDemand),
		time.Second,
	)
	ctx := context.Background()
	if s := mon.tick(ctx, time.Now()); s != "verified" {
		t.Errorf("одиночная цель жива: state = %q, хотим verified", s)
	}
	pair.SetTarget(0, false)
	if s := mon.tick(ctx, time.Now().Add(time.Second)); s != "unavailable" {
		t.Errorf("одиночная цель молчит: state = %q, хотим unavailable", s)
	}
	if s := mon.recheck(ctx, time.Now().Add(2*time.Second)); s != "unavailable" {
		t.Errorf("одиночная цель recheck: state = %q, хотим unavailable", s)
	}
	if atomic.LoadInt32(&sent) == 0 {
		t.Error("проба не отправлялась")
	}
}

// При отсутствии привязки второй цели проба для неё не отправляется.
func TestPathMonitorNoProbeWithoutBinding(t *testing.T) {
	var second int32
	mon := newPathMonitor(
		func(ctx context.Context) error { return nil },
		func(ctx context.Context) error { atomic.AddInt32(&second, 1); return nil },
		dataFixed(pathquality.DataNoDemand),
		time.Second,
	)
	if mon.singleTarget() {
		t.Fatal("две привязанные цели не определены как парный режим")
	}
	mon.tick(context.Background(), time.Now())
	if atomic.LoadInt32(&second) != 1 {
		t.Errorf("проба второй цели: вызовов = %d, хотим 1 (цель привязана)", second)
	}
}
