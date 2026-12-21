// Package reachability — координатор адаптивной маршрутизации ядра: память
// доказательств, планировщик фоновых проверок (min-heap сроков, ограниченный
// пул workers, глобальный token bucket), breaker, очереди и сводка. Зависит
// от internal/domain/reachability; порты Clock/Probe/SnapshotStore/EventSink
// внедряются (граница internal/kernel, план §1.3).
package reachability

import (
	"container/heap"
	"context"
	"sync"
	"time"

	domain "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// Clock — порт часов (внедряется для детерминированных тестов).
type Clock interface {
	Now() time.Time
}

// realClock — часы ОС по умолчанию.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// ProbeResult — результат одной фоновой проверки пути.
type ProbeResult struct {
	Key   domain.EndpointKey
	Path  domain.Path
	OK    bool
	RTTMS float64
	Err   string
}

// Probe — порт фоновой проверки (внедряется; пробы не проходят через auto и
// не попадают в пассивные наблюдения, план §5.5).
type Probe interface {
	Probe(ctx context.Context, key domain.EndpointKey, path domain.Path) ProbeResult
}

// Event — событие координатора для EventSink.
type Event struct {
	Type   string
	Reason string
}

// EventSink — приёмник событий (внедряется; максимум одно reachability.changed
// в секунду, план §7).
type EventSink interface {
	Emit(Event)
}

// task — отложенная фоновая задача (проверка пути назначения).
type task struct {
	key   domain.EndpointKey
	path  domain.Path
	due   time.Time
	index int
}

// taskHeap — min-heap по сроку выполнения.
type taskHeap struct{ items []*task }

func (h *taskHeap) Len() int           { return len(h.items) }
func (h *taskHeap) Less(i, j int) bool { return h.items[i].due.Before(h.items[j].due) }
func (h *taskHeap) Swap(i, j int) {
	h.items[i], h.items[j] = h.items[j], h.items[i]
	h.items[i].index = i
	h.items[j].index = j
}
func (h *taskHeap) Push(x any) { t := x.(*task); t.index = len(h.items); h.items = append(h.items, t) }
func (h *taskHeap) Pop() any {
	old := h.items
	n := len(old)
	t := old[n-1]
	h.items = old[:n-1]
	t.index = -1
	return t
}

// Scheduler — ограниченный пул фоновых проверок: min-heap сроков, максимум
// maxPending задач в ожидании, workers по умолчанию 2, глобальный token bucket
// (probesPerMinute попыток в минуту, burst 2). Каждое сетевое соединение пробы
// расходует отдельный токен.
type Scheduler struct {
	clock           Clock
	probe           Probe
	workers         int
	probesPerMinute int
	maxPending      int

	mu       sync.Mutex
	h        taskHeap
	timer    *time.Timer
	inFlight map[string]bool // дедупликация по ключу и пути

	tokens     int
	tokenReset time.Time

	wake     chan struct{}
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// SchedulerOptions — параметры планировщика.
type SchedulerOptions struct {
	Clock           Clock
	Probe           Probe
	Workers         int
	ProbesPerMinute int
	MaxPending      int
}

// NewScheduler создаёт планировщик (без запуска workers).
func NewScheduler(opts SchedulerOptions) *Scheduler {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Workers <= 0 {
		opts.Workers = 2
	}
	if opts.ProbesPerMinute <= 0 {
		opts.ProbesPerMinute = 12
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = 512
	}
	return &Scheduler{
		clock: opts.Clock, probe: opts.Probe, workers: opts.Workers,
		probesPerMinute: opts.ProbesPerMinute, maxPending: opts.MaxPending,
		inFlight: map[string]bool{}, wake: make(chan struct{}, 1), stopCh: make(chan struct{}),
	}
}

// Start запускает workers.
func (s *Scheduler) Start() {
	for i := 0; i < s.workers; i++ {
		s.wg.Add(1)
		go s.worker()
	}
}

// Schedule откладывает проверку пути назначения к сроку due. Дедупликация по
// ключу и пути; при превышении maxPending — отбрасывание с метрикой (без
// скрытого direct). Возвращает, поставлена ли задача.
func (s *Scheduler) Schedule(key domain.EndpointKey, path domain.Path, due time.Time) bool {
	id := key.String() + "|" + string(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight[id] {
		return false
	}
	if s.h.Len() >= s.maxPending {
		return false
	}
	s.inFlight[id] = true
	heap.Push(&s.h, &task{key: key, path: path, due: due})
	s.signalTimerLocked()
	return true
}

func (s *Scheduler) signalTimerLocked() {
	if s.h.Len() == 0 {
		if s.timer != nil {
			s.timer.Stop()
			s.timer = nil
		}
		return
	}
	next := s.h.items[0].due
	d := time.Until(next)
	if d < 0 {
		d = 0
	}
	if s.timer == nil {
		s.timer = time.AfterFunc(d, func() {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		})
	} else {
		s.timer.Reset(d)
	}
}

func (s *Scheduler) worker() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.wake:
			s.dueTasks()
		}
	}
}

func (s *Scheduler) dueTasks() {
	now := s.clock.Now()
	for {
		s.mu.Lock()
		if s.h.Len() == 0 || s.h.items[0].due.After(now) {
			s.mu.Unlock()
			return
		}
		t := heap.Pop(&s.h).(*task)
		delete(s.inFlight, t.key.String()+"|"+string(t.path))
		s.signalTimerLocked()
		s.mu.Unlock()

		// Token bucket: каждая проба расходует токен.
		if !s.takeToken(now) {
			// Бюджет исчерпан — задача переносится на следующий интервал.
			s.Schedule(t.key, t.path, now.Add(time.Minute))
			continue
		}
		if s.probe != nil {
			res := s.probe.Probe(context.Background(), t.key, t.path)
			_ = res
		}
	}
}

// takeToken — проверка и списание токена (burst 2, пополнение раз в минуту).
func (s *Scheduler) takeToken(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.After(s.tokenReset) {
		s.tokens = s.probesPerMinute // burst: не более probesPerMinute, старт с 2
		if s.tokens > 2 {
			s.tokens = 2
		}
		s.tokenReset = now.Add(time.Minute)
	}
	if s.tokens <= 0 {
		return false
	}
	s.tokens--
	return true
}

// Stop останавливает workers и ждёт их завершения.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

// Pending — число задач в ожидании.
func (s *Scheduler) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h.Len()
}
