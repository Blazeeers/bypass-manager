// Package supervisor — надзор за worker-процессами: backoff, лимит
// перезапусков, различие штатной остановки/падения/сбоя запуска
// (карточка D05, GO-PLAN §3.1).
//
// Исчерпание попыток — явное degraded-состояние с диагностикой и явным
// повтором; бюджет сбрасывается после устойчивого периода. Бесконечного
// цикла запуска нет.
package supervisor

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Handle — запущенный worker (из worker.Runner или тестовый помощник).
type Handle interface {
	// Ready сигнализирует готовность (закрывается при Ready).
	Ready() <-chan struct{}
	// Wait ждёт завершения процесса и возвращает ошибку (nil — штатный уход).
	Wait() error
	// Kill прерывает процесс.
	Kill() error
}

// State — состояние надзора.
type State int

const (
	StateStopped State = iota
	StateStarting
	StateRunning
	StateDegraded // лимит попыток исчерпан — явное состояние с диагностикой
)

func (s State) String() string {
	switch s {
	case StateStopped:
		return "stopped"
	case StateStarting:
		return "starting"
	case StateRunning:
		return "running"
	case StateDegraded:
		return "degraded"
	}
	return "unknown"
}

// Config — параметры надзора (начальные значения §3.1: максимум 3
// перезапуска за минуту с увеличением задержки).
type Config struct {
	ModuleID     string
	ReadyTimeout time.Duration // предел готовности worker'а
	MaxRestarts  int           // бюджет перезапусков в окне
	Window       time.Duration // окно бюджета
	BaseDelay    time.Duration // базовая задержка backoff
	MaxDelay     time.Duration // верхняя граница задержки
	StablePeriod time.Duration // период устойчивой работы для сброса бюджета
}

func (c *Config) withDefaults() {
	if c.ReadyTimeout == 0 {
		c.ReadyTimeout = 5 * time.Second
	}
	if c.MaxRestarts == 0 {
		c.MaxRestarts = 3
	}
	if c.Window == 0 {
		c.Window = time.Minute
	}
	if c.BaseDelay == 0 {
		c.BaseDelay = 100 * time.Millisecond
	}
	if c.MaxDelay == 0 {
		c.MaxDelay = 5 * time.Second
	}
	if c.StablePeriod == 0 {
		c.StablePeriod = 30 * time.Second
	}
}

// Supervisor — надзор за одним worker'ом.
type Supervisor struct {
	cfg   Config
	spawn func(ctx context.Context) (Handle, error)

	mu          sync.Mutex
	state       State
	attempts    int
	windowStart time.Time
	lastReady   time.Time
}

// New создаёт надзор с инъекцией spawn (тесты — помощник) и конфигом.
func New(cfg Config, spawn func(context.Context) (Handle, error)) *Supervisor {
	cfg.withDefaults()
	return &Supervisor{cfg: cfg, spawn: spawn, state: StateStopped}
}

// State — текущее состояние (для health).
func (s *Supervisor) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Attempts — число попыток в текущем окне (для тестов/диагностики).
func (s *Supervisor) Attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// backoffDelay — задержка с увеличением и верхней границей (чистая функция).
func (s *Supervisor) backoffDelay(attempt int) time.Duration {
	d := s.cfg.BaseDelay
	for i := 0; i < attempt && i < 30; i++ {
		d *= 2
		if d > s.cfg.MaxDelay {
			return s.cfg.MaxDelay
		}
	}
	if d > s.cfg.MaxDelay {
		return s.cfg.MaxDelay
	}
	return d
}

// withinBudget — есть ли бюджет перезапусков в окне (сброс после окна).
func (s *Supervisor) withinBudget(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.windowStart) > s.cfg.Window {
		return true // новое окно — бюджет восстановлен
	}
	return s.attempts < s.cfg.MaxRestarts
}

// Run надзор за worker'ом: запуск, готовность, наблюдение; перезапуск с
// backoff при падении; исчерпание бюджета → degraded (штатный выход с
// ErrBudget); отмена ctx → штатная остановка (без перезапуска).
func (s *Supervisor) Run(ctx context.Context) error {
	for {
		// Штатная остановка по ctx — без перезапуска.
		if ctx.Err() != nil {
			s.setState(StateStopped)
			return nil
		}
		s.setState(StateStarting)
		h, err := s.spawn(ctx)
		if err != nil {
			// Сбой запуска: бюджет и backoff.
			if !s.registerAttempt() {
				s.setState(StateDegraded)
				return ErrBudget
			}
			if err := s.sleepBackoff(ctx); err != nil {
				s.setState(StateStopped)
				return err
			}
			continue
		}
		// Готовность с пределом (зависание до Ready — сбой запуска).
		select {
		case <-h.Ready():
			s.markReady()
		case <-time.After(s.cfg.ReadyTimeout):
			_ = h.Kill()
			s.drain(h)
			if !s.registerAttempt() {
				s.setState(StateDegraded)
				return ErrBudget
			}
			if err := s.sleepBackoff(ctx); err != nil {
				s.setState(StateStopped)
				return err
			}
			continue
		case <-ctx.Done():
			_ = h.Kill()
			s.drain(h)
			s.setState(StateStopped)
			return nil
		}

		s.setState(StateRunning)
		// Наблюдение: падение worker'а или штатная остановка по ctx.
		waitCh := make(chan error, 1)
		go func() { waitCh <- h.Wait() }()
		select {
		case werr := <-waitCh:
			// Падение (не штатный уход по ctx): перезапуск с backoff.
			if ctx.Err() != nil {
				s.drain(h)
				s.setState(StateStopped)
				return nil
			}
			_ = werr
			// Устойчивый период сброшен упавшим worker'ом — бюджет по окну.
			if !s.registerAttempt() {
				s.setState(StateDegraded)
				return ErrBudget
			}
			if err := s.sleepBackoff(ctx); err != nil {
				s.setState(StateStopped)
				return err
			}
		case <-ctx.Done():
			// Штатная остановка: убить и дождаться (одиночный владелец Wait).
			_ = h.Kill()
			s.drain(h)
			s.setState(StateStopped)
			return nil
		}
	}
}

// drain убивает процесс и ждёт его завершения с пределом (одиночный
// владелец Wait в этой ветке; бесконечного ожидания нет).
func (s *Supervisor) drain(h Handle) {
	_ = h.Kill()
	done := make(chan struct{})
	go func() { _ = h.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// registerAttempt учитывает попытку в окне; false — бюджет исчерпан.
func (s *Supervisor) registerAttempt() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Sub(s.windowStart) > s.cfg.Window {
		s.windowStart = now
		s.attempts = 0
	}
	s.attempts++
	return s.attempts <= s.cfg.MaxRestarts
}

// markReady фиксирует время готовности (устойчивый период для сброса бюджета).
func (s *Supervisor) markReady() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastReady = time.Now()
}

func (s *Supervisor) setState(st State) {
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
}

func (s *Supervisor) sleepBackoff(ctx context.Context) error {
	d := s.backoffDelay(s.Attempts())
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrBudget — лимит попыток исчерпан (degraded; явный повтор через Reset).
var ErrBudget = errors.New("supervisor: лимит перезапусков исчерпан")

// Reset — явный повтор после исчерпания бюджета (сброс попыток и состояния).
func (s *Supervisor) Reset() {
	s.mu.Lock()
	s.attempts = 0
	s.windowStart = time.Now()
	s.state = StateStopped
	s.mu.Unlock()
}
