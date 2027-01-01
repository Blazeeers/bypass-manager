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

func dataFixed(s pathquality.DataState) pathData {
	return func(context.Context) pathquality.DataState { return s }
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

// M01 (красный тест): одиночная успешная цель, вторая не привязана, настроен
// критерий данных, возвращающий DataStopped. Одиночный режим обязан опрашивать
// критерий данных: успешный HEAD при остановившемся ожидаемом потоке не даёт
// ложного общего verified. На базе счётчик вызовов проверки данных равен нулю,
// путь verified — дефект.
func TestPathMonitorSingleTargetDataStopped(t *testing.T) {
	var dataCalls int32
	data := func(context.Context) pathquality.DataState {
		atomic.AddInt32(&dataCalls, 1)
		return pathquality.DataStopped
	}
	mon := newPathMonitor(
		func(ctx context.Context) error { return nil }, // основная цель успешна
		nil, // вторая цель не привязана
		data,
		time.Second,
	)
	ctx := context.Background()
	now := time.Now()
	if s := mon.tick(ctx, now); s != "suspect" {
		t.Errorf("tick: state = %q при остановленном потоке данных, хотим suspect (ложный общий успех недопустим)", s)
	}
	if atomic.LoadInt32(&dataCalls) == 0 {
		t.Error("tick: критерий данных не вызван (одиночный режим игнорирует проверку данных)")
	}
	if s := mon.recheck(ctx, now.Add(time.Second)); s != "suspect" {
		t.Errorf("recheck: state = %q при остановленном потоке данных, хотим suspect (ложный общий успех недопустим)", s)
	}
	if atomic.LoadInt32(&dataCalls) < 2 {
		t.Errorf("recheck: вызовов критерия данных = %d, хотим >= 2 (tick + recheck)", dataCalls)
	}
}

// M01: при отсутствии всех привязанных целей nil не вызывается и запрос не
// отправляется; состояние — unknown (нет данных для оценки).
func TestPathMonitorNoTargetsBound(t *testing.T) {
	mon := newPathMonitor(nil, nil, dataFixed(pathquality.DataNoDemand), time.Second)
	if s := mon.tick(context.Background(), time.Now()); s != "unknown" {
		t.Errorf("tick без целей: state = %q, хотим unknown", s)
	}
	if s := mon.state(); s != "unknown" {
		t.Errorf("state без целей: %q, хотим unknown", s)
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

func TestOmarchyOptionalStream(t *testing.T) {
	ok := func(context.Context) error { return nil }
	m := newPathMonitor(ok, ok, nil, 0)
	if m.tick(context.Background(), time.Now()) != "verified" {
		t.Fatal("optional stream blocked healthy TUN")
	}
	if m.nextDelay("verified", time.Second) != 9*time.Second || m.nextDelay("suspect", 0) != 5*time.Second || m.nextDelay("unavailable", 12*time.Second) != time.Second {
		t.Fatal("unexpected adaptive interval")
	}
}
