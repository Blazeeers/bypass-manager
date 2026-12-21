package reachability

import (
	"container/list"
	"sync"
	"time"

	domain "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// CoordinatorOptions — параметры координатора.
type CoordinatorOptions struct {
	Clock           Clock
	Probe           Probe
	EventSink       EventSink
	MaxEntries      int // лимит кеша (256..16384)
	Workers         int
	ProbesPerMinute int
	// TTLDirect/TTLProxy — базовые TTL доказательств (план §5.3).
	TTLDirect time.Duration
	TTLProxy  time.Duration
}

// Coordinator — один координатор на сервер: память доказательств (Tracker +
// LRU-кеш), планировщик, сводка. Decide чистый (домен); координатор хранит
// состояние и связывает его с flowproxy через Route.
type Coordinator struct {
	clock      Clock
	sink       EventSink
	maxEntries int
	ttlDirect  time.Duration
	ttlProxy   time.Duration

	writer    sync.Mutex
	async     bool
	wakeFlush chan struct{}
	stopFlush chan struct{}
	flushed   chan struct{}
	mu        sync.Mutex
	tracker   *domain.Tracker
	order     *list.List // LRU: front — недавно использованные
	index     map[domain.EndpointKey]*list.Element
	sched     *Scheduler

	// счётчики сводки.
	probesRun int64
	dropped   int64
	lastFlush time.Time

	// персистентный кеш (порт SnapshotStore внедряется демоном).
	store   SnapshotStore
	persist bool
	dirty   bool
}

// NewCoordinator создаёт координатор.
func NewCoordinator(opts CoordinatorOptions) *Coordinator {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = 8192
	}
	if opts.TTLDirect <= 0 {
		opts.TTLDirect = 5 * time.Minute
	}
	if opts.TTLProxy <= 0 {
		opts.TTLProxy = 2 * time.Minute
	}
	c := &Coordinator{
		clock: opts.Clock, sink: opts.EventSink, maxEntries: opts.MaxEntries,
		ttlDirect: opts.TTLDirect, ttlProxy: opts.TTLProxy,
		tracker: domain.NewTracker(0), order: list.New(), index: map[domain.EndpointKey]*list.Element{},
	}
	c.sched = NewScheduler(SchedulerOptions{
		Clock: opts.Clock, Probe: opts.Probe, Workers: opts.Workers,
		ProbesPerMinute: opts.ProbesPerMinute,
	})
	return c
}

// Start запускает планировщик фоновых проверок.
func (c *Coordinator) Start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.async {
		return
	}
	c.async = true
	c.wakeFlush = make(chan struct{}, 1)
	c.stopFlush = make(chan struct{})
	c.flushed = make(chan struct{})
	go c.persistLoop()
	c.sched.Start()
}

// Stop останавливает планировщик; штатная остановка делает дополнительный
// снимок кеша в бюджете 1 с (план §6).
func (c *Coordinator) Stop() {
	c.sched.Stop()
	c.mu.Lock()
	if c.async {
		c.async = false
		close(c.stopFlush)
		done := c.flushed
		c.mu.Unlock()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		return
	}
	c.mu.Unlock()
	c.SaveOnStop()
}

// touch обновляет позицию ключа в LRU.
func (c *Coordinator) touch(key domain.EndpointKey) {
	if el, ok := c.index[key]; ok {
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(key)
	c.index[key] = el
	// Вытеснение: только истёкшие записи, иначе самый старый (ленивое
	// обновление при событиях, не при каждом пакете).
	for c.order.Len() > c.maxEntries {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		k := oldest.Value.(domain.EndpointKey)
		c.order.Remove(oldest)
		delete(c.index, k)
		c.tracker.Forget(k)
	}
}

// RecordEvent применяет событие назначения к состоянию.
func (c *Coordinator) RecordEvent(key domain.EndpointKey, ev domain.Event) domain.State {
	c.mu.Lock()
	c.touch(key)
	st := c.tracker.Apply(key, ev)
	c.dirty = true
	if c.async {
		if c.persist && c.store != nil {
			select {
			case c.wakeFlush <- struct{}{}:
			default:
			}
		}
		c.mu.Unlock()
	} else {
		c.mu.Unlock()
		c.flush()
	}
	return st
}

// Decide чистый выбор пути для нового соединения (доменный Decide по
// снимку состояния и доступности путей).
func (c *Coordinator) Decide(key domain.EndpointKey, policy domain.Policy, avail domain.Availability) domain.Decision {
	c.mu.Lock()
	rec := c.tracker.Lookup(key)
	snap := rec.Snapshot()
	now := c.clock.Now()
	if snap.State == domain.StateDirectOK && !snap.Direct.Fresh(now) {
		snap = domain.Snapshot{}
	}
	if snap.State == domain.StateRecovering && now.Sub(snap.Direct.LastGood) >= 10*time.Second {
		snap.State = domain.StateProxyOK
	}
	c.mu.Unlock()
	return domain.Decide(c.clock.Now(), policy, snap, avail)
}

// Snapshot возвращает снимок состояния назначения (для RPC explain).
func (c *Coordinator) Snapshot(key domain.EndpointKey) (domain.State, domain.Path, domain.Path) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rec := c.tracker.Lookup(key)
	return rec.State, rec.Preferred, rec.LastConfirmed
}

// Status — сводка для RPC reachability.status.
type Status struct {
	Mode       string
	Generation int64
	CacheSize  int
	QueueDepth int
	Dropped    int64
	ProbesRun  int64
	LastFlush  time.Time
	ActiveTCP  int64
	ActiveUDP  int64
}

// Status возвращает сводку координатора.
func (c *Coordinator) Status(mode string, generation int64, activeTCP, activeUDP int64) Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{
		Mode: mode, Generation: generation, CacheSize: c.order.Len(),
		QueueDepth: c.sched.Pending(), Dropped: c.dropped, ProbesRun: c.probesRun,
		LastFlush: c.lastFlush, ActiveTCP: activeTCP, ActiveUDP: activeUDP,
	}
}

// Reset очищает состояние назначения (текущей сети или всего кеша) без
// разрыва закреплённых потоков; идемпотентен.
func (c *Coordinator) Reset(all bool) int {
	network := ""
	c.mu.Lock()
	if !all && c.order.Front() != nil {
		network = c.order.Front().Value.(domain.EndpointKey).NetworkID
	}
	c.mu.Unlock()
	return c.ResetScope(network, nil)
}
func (c *Coordinator) ResetScope(network string, target *domain.EndpointKey) int {
	c.mu.Lock()
	removed := 0
	for key, el := range c.index {
		if network != "" && key.NetworkID != network || target != nil && key != *target {
			continue
		}
		c.order.Remove(el)
		delete(c.index, key)
		c.tracker.Forget(key)
		removed++
	}
	c.dirty = true
	c.lastFlush = time.Time{}
	c.mu.Unlock()
	c.flush()
	return removed
}
func (c *Coordinator) Configure(limit int, persist bool) {
	c.writer.Lock()
	defer c.writer.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.persist = persist
	if limit > 0 {
		c.maxEntries = limit
		if el := c.order.Front(); el != nil {
			c.touch(el.Value.(domain.EndpointKey))
		}
	}
}
func (c *Coordinator) ScheduleProbe(key domain.EndpointKey, path domain.Path, due time.Time) bool {
	return c.sched.Schedule(key, path, due)
}
