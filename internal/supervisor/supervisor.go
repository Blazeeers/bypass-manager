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
	OnReady      func()        // Вызывается синхронно перед публикацией StateRunning.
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
	attemptSeq  uint64 // идентификаторы запросов перезапуска
	windowStart time.Time
	lastReady   time.Time
	halt        chan struct{} // ручная остановка (Halt): автоперезапуск исключён
	halted      bool
	restart     chan restartRequest
}

// errHalt — внутренняя причина выхода: ручная остановка (штатный итог).
var errHalt = errors.New("supervisor: ручная остановка")

// Типизированные причины отказа цикла перезапуска: возвращаются через канал
// ответа запроса. Текст системной ошибки не анализируется и не оборачивается.
var (
	ErrSpawnFailed       = errors.New("supervisor: отказ запуска worker")
	ErrExitedBeforeReady = errors.New("supervisor: worker вышел до готовности")
	ErrReadyTimeout      = errors.New("supervisor: готовность worker не подтверждена")
	ErrStopOldFailed     = errors.New("supervisor: остановка старого worker не подтверждена")
	ErrNotAccepted       = errors.New("supervisor: запрос перезапуска не принят")
)

// restartRequest — запрос перезапуска с идентификатором попытки; запоздалый
// результат устаревшей попытки отсекается по идентификатору.
type restartRequest struct {
	id   uint64
	done chan error
}

// Halt — ручная остановка надзора: автоматический перезапуск исключён
// (конфликт ручной остановки и автоперезапуска снят; Q4-H05). Повтор
// безопасен. Штатная остановка по ctx имеет приоритет над рестартом так же,
// как ручная.
func (s *Supervisor) Halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halted {
		return
	}
	s.halted = true
	close(s.halt)
}

func (s *Supervisor) haltCh() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halt
}

// Halted — был ли вызван Halt (ручная остановка надзора).
func (s *Supervisor) Halted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halted
}

func (s *Supervisor) isHalted() bool {
	return s.Halted()
}

// New создаёт надзор с инъекцией spawn (тесты — помощник) и конфигом.
func New(cfg Config, spawn func(context.Context) (Handle, error)) *Supervisor {
	cfg.withDefaults()
	return &Supervisor{cfg: cfg, spawn: spawn, state: StateStopped, halt: make(chan struct{}), restart: make(chan restartRequest)}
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
// Принятый запрос перезапуска получает типизированную причину через канал
// ответа: приоритет принятой отмены, затем последняя подтверждённая причина
// цикла; запоздалый результат устаревшей попытки отсекается по идентификатору.
func (s *Supervisor) Run(ctx context.Context) error {
	var cur restartRequest // принятый запрос перезапуска (zero — не принят)
	var cycleCause error   // последняя подтверждённая причина текущего цикла
	defer func() {
		if cur.done == nil {
			return
		}
		switch {
		case ctx.Err() != nil:
			cur.done <- ctx.Err() // приоритет принятой отмены
		case s.isHalted():
			cur.done <- errHalt
		default:
			if cycleCause != nil {
				cur.done <- cycleCause
			}
			// Без подтверждённой причины успех не сигнализируется:
			// запрос ответит собственным тайм-аутом.
		}
	}()
	for {
		// Штатная остановка по ctx или ручная (Halt) — без перезапуска.
		if ctx.Err() != nil || s.isHalted() {
			s.setState(StateStopped)
			return nil
		}
		s.setState(StateStarting)
		h, err := s.spawn(ctx)
		if err != nil {
			// Сбой запуска: бюджет и backoff; причина цикла — отказ spawn.
			cycleCause = ErrSpawnFailed
			if !s.registerAttempt() {
				s.setState(StateDegraded)
				return ErrBudget
			}
			if err := s.sleepBackoff(ctx); err != nil {
				s.setState(StateStopped)
				if errors.Is(err, errHalt) || ctx.Err() != nil {
					return nil
				}
				return err
			}
			continue
		}
		// Один Wait на весь срок жизни процесса, включая запуск и отмену.
		waitCh := make(chan error, 1)
		go func() { waitCh <- h.Wait() }()
		select {
		case <-ctx.Done():
			stopWorker(h, waitCh)
			s.setState(StateStopped)
			return nil
		case <-s.haltCh():
			stopWorker(h, waitCh)
			s.setState(StateStopped)
			return nil
		case <-waitCh: // вышел до Ready
			cycleCause = ErrExitedBeforeReady
		case <-time.After(s.cfg.ReadyTimeout):
			stopWorker(h, waitCh)
			cycleCause = ErrReadyTimeout
		case <-h.Ready():
			s.markReady()
			if s.cfg.OnReady != nil {
				s.cfg.OnReady()
			}
			s.setState(StateRunning)
			if cur.done != nil {
				if cur.id == s.latestAttemptID() {
					cur.done <- nil
				}
				cur = restartRequest{}
			}
			select {
			case cur = <-s.restart:
				s.setState(StateStarting)
				cycleCause = nil
				_ = h.Kill()
				select {
				case <-waitCh:
					continue
				case <-time.After(2 * time.Second):
					s.setState(StateDegraded)
					cycleCause = ErrStopOldFailed
					return ErrStopOldFailed
				}
			case <-waitCh:
			case <-ctx.Done():
				stopWorker(h, waitCh)
			case <-s.haltCh():
				stopWorker(h, waitCh)
			}
		}
		if ctx.Err() != nil || s.isHalted() {
			s.setState(StateStopped)
			return nil
		}
		if !s.registerAttempt() {
			s.setState(StateDegraded)
			return ErrBudget
		}
		if err := s.sleepBackoff(ctx); err != nil {
			s.setState(StateStopped)
			if errors.Is(err, errHalt) || ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

func (s *Supervisor) nextAttemptID() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attemptSeq++
	return s.attemptSeq
}

func (s *Supervisor) latestAttemptID() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attemptSeq
}

func stopWorker(h Handle, done <-chan error) {
	_ = h.Kill()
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
	stable := !s.lastReady.IsZero() && now.Sub(s.lastReady) >= s.cfg.StablePeriod
	s.lastReady = time.Time{}
	if stable || now.Sub(s.windowStart) > s.cfg.Window {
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
	case <-s.haltCh():
		return errHalt
	}
}

// ErrBudget — лимит попыток исчерпан (degraded; явный повтор через Reset).
var ErrBudget = errors.New("supervisor: лимит перезапусков исчерпан")

// Reset — явный повтор после исчерпания бюджета (сброс попыток и состояния).
func (s *Supervisor) Reset() {
	s.mu.Lock()
	s.attempts = 0
	s.lastReady = time.Time{}
	s.windowStart = time.Now()
	s.state = StateStopped
	s.mu.Unlock()
}

// Resume — снятие ручной остановки (Halt) для явного возобновления:
// новый halt-канал, сброс бюджета и состояния Stopped. Старый Run должен
// быть завершён до вызова.
func (s *Supervisor) Resume() {
	s.mu.Lock()
	s.halted = false
	s.halt = make(chan struct{})
	s.attempts = 0
	s.lastReady = time.Time{}
	s.windowStart = time.Now()
	s.state = StateStopped
	s.mu.Unlock()
}

// Restart waits for the old worker to exit and its replacement to signal Ready.
func (s *Supervisor) Restart() error {
	return s.RestartContext(context.Background())
}

// RestartContext — Restart с отменой ожидания по ctx: отмена возвращает
// ctx.Err() (не дожидаясь готовности worker'а). Истечение ожидания без
// подтверждения принятия запроса — ErrNotAccepted, не тайм-аут Ready.
func (s *Supervisor) RestartContext(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	req := restartRequest{id: s.nextAttemptID(), done: make(chan error, 1)}
	timer := time.NewTimer(s.cfg.ReadyTimeout + 3*time.Second)
	defer timer.Stop()
	select {
	case s.restart <- req:
	case <-s.haltCh():
		return errHalt
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ErrNotAccepted
	}
	select {
	case err := <-req.done:
		return err
	case <-s.haltCh():
		return errHalt
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ErrReadyTimeout
	}
}
