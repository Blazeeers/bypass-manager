package supervisor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeHandle — тестовый worker: режимы ready/hang/crash.
type fakeHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *fakeHandle) Ready() <-chan struct{} { return h.ready }
func (h *fakeHandle) Wait() error            { return <-h.done }
func (h *fakeHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

func readyHandle() *fakeHandle {
	h := &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(h.ready)
	return h
}
func hangHandle() *fakeHandle {
	return &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
}
func crashHandle() *fakeHandle {
	h := readyHandle()
	h.done <- errors.New("авария") // падение после Ready
	return h
}

// crashBeforeReadyHandle — процесс умирает до рукопожатия Ready.
func crashBeforeReadyHandle() *fakeHandle {
	h := &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	h.done <- errors.New("авария до Ready")
	return h
}

func fastConfig() Config {
	return Config{
		ModuleID: "m", ReadyTimeout: 20 * time.Millisecond,
		MaxRestarts: 2, Window: time.Second,
		BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond,
		StablePeriod: 50 * time.Millisecond,
	}
}

// Приёмка D05: зависание до Ready — сбой запуска, лимит, degraded (не бесконечно).
func TestSupervisor_HangExhaustsToDegraded(t *testing.T) {
	s := New(fastConfig(), func(context.Context) (Handle, error) { return hangHandle(), nil })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := s.Run(ctx)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("ожидался ErrBudget, получено %v", err)
	}
	if s.State() != StateDegraded {
		t.Errorf("состояние = %s, хотим degraded", s.State())
	}
	if s.Attempts() != 3 { // 1 начальный + 2 повтора при MaxRestarts=2
		t.Errorf("попыток = %d, хотим 3", s.Attempts())
	}
}

// Штатная остановка по ctx — без перезапуска, состояние stopped.
func TestSupervisor_GracefulStop(t *testing.T) {
	s := New(fastConfig(), func(context.Context) (Handle, error) { return readyHandle(), nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// Дождаться Running.
	deadline := time.Now().Add(time.Second)
	for s.State() != StateRunning && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.State() != StateRunning {
		t.Fatalf("состояние = %s, хотим running", s.State())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("штатная остановка вернула %v, хотим nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился после отмены")
	}
	if s.State() != StateStopped {
		t.Errorf("состояние = %s, хотим stopped", s.State())
	}
}

// Падение после Ready — перезапуск с backoff (бюджет не исчерпан).
func TestSupervisor_CrashRestarts(t *testing.T) {
	cfg := fastConfig()
	cfg.MaxRestarts = 10
	s := New(cfg, func(context.Context) (Handle, error) { return crashHandle(), nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// Дождаться как минимум одного перезапуска (attempts>=2).
	deadline := time.Now().Add(2 * time.Second)
	for s.Attempts() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if s.Attempts() < 2 {
		t.Errorf("перезапусков = %d, хотим >=2 (падение после Ready)", s.Attempts())
	}
}

// Crash до Ready (Q4-R04): сбой запуска до рукопожатия — перезапуск с
// backoff, бюджет расходуется; не бесконечно.
func TestSupervisor_CrashBeforeReady(t *testing.T) {
	cfg := fastConfig()
	cfg.MaxRestarts = 5
	s := New(cfg, func(context.Context) (Handle, error) { return crashBeforeReadyHandle(), nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for s.Attempts() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if s.Attempts() < 2 {
		t.Errorf("перезапусков = %d, хотим >=2 (crash до Ready)", s.Attempts())
	}
}

// Исчерпание бюджета → degraded; явный повтор (Reset) восстанавливает.
func TestSupervisor_ResetAfterExhaustion(t *testing.T) {
	s := New(fastConfig(), func(context.Context) (Handle, error) { return hangHandle(), nil })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.Run(ctx)
	if s.State() != StateDegraded {
		t.Fatalf("состояние = %s", s.State())
	}
	s.Reset()
	if s.State() != StateStopped || s.Attempts() != 0 {
		t.Errorf("после Reset: state=%s attempts=%d", s.State(), s.Attempts())
	}
}

// Backoff — увеличение с верхней границей (чистая функция).
func TestSupervisor_BackoffDelay(t *testing.T) {
	cfg := fastConfig()
	cfg.BaseDelay = 100 * time.Millisecond
	cfg.MaxDelay = 800 * time.Millisecond
	s := New(cfg, nil)
	d0 := s.backoffDelay(0)
	d1 := s.backoffDelay(1)
	dBig := s.backoffDelay(20)
	if d0 != 100*time.Millisecond {
		t.Errorf("backoff(0) = %s", d0)
	}
	if d1 != 200*time.Millisecond {
		t.Errorf("backoff(1) = %s", d1)
	}
	if dBig != 800*time.Millisecond {
		t.Errorf("backoff(20) = %s, хотим верхнюю границу", dBig)
	}
}

// Сбой запуска (spawn error) — тоже через бюджет, не бесконечно.
func TestSupervisor_SpawnErrorExhausts(t *testing.T) {
	s := New(fastConfig(), func(context.Context) (Handle, error) { return nil, errors.New("нет бинарника") })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Run(ctx); !errors.Is(err, ErrBudget) {
		t.Errorf("ожидался ErrBudget, получено %v", err)
	}
	if s.State() != StateDegraded {
		t.Errorf("состояние = %s", s.State())
	}
}

// Ручная остановка (Halt, Q4-H05): автоперезапуск исключён, итог штатный.
// Бюджет заведомо велик: при MaxRestarts=2 надзор успевает завершиться
// с ErrBudget раньше вызова Halt на загруженном раннере (гонка CI,
// Go CI #49559838546 windows-latest).
func TestSupervisor_HaltStopsRestarts(t *testing.T) {
	cfg := fastConfig()
	cfg.MaxRestarts = 1000
	s := New(cfg, func(context.Context) (Handle, error) { return crashHandle(), nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	// Дождаться перезапусков (crash после Ready).
	deadline := time.Now().Add(2 * time.Second)
	for s.Attempts() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	s.Halt()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Halt вернул %v, хотим nil (штатная остановка)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился после Halt")
	}
	if s.State() != StateStopped {
		t.Errorf("состояние = %s, хотим stopped", s.State())
	}
	before := s.Attempts()
	time.Sleep(100 * time.Millisecond)
	if s.Attempts() != before {
		t.Error("после Halt перезапуски продолжаются")
	}
	// Повтор Halt безопасен.
	s.Halt()
}

func TestStablePeriodResetsBudget(t *testing.T) {
	s := New(fastConfig(), nil)
	s.attempts = 2
	s.windowStart = time.Now()
	s.lastReady = time.Now().Add(-2 * s.cfg.StablePeriod)
	if !s.registerAttempt() || s.Attempts() != 1 {
		t.Fatal("stable worker did not reset restart budget")
	}
	if !s.registerAttempt() || s.Attempts() != 2 {
		t.Fatal("reset twice")
	}
}

func TestCancelDuringBackoff(t *testing.T) {
	cfg := fastConfig()
	cfg.BaseDelay = time.Minute
	cfg.MaxDelay = time.Minute
	s := New(cfg, func(context.Context) (Handle, error) { return nil, errors.New("spawn failed") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for s.Attempts() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no restart attempt")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown blocked in backoff")
	}
}
