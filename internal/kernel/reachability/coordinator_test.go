package reachability

import (
	"context"
	"sync"
	"testing"
	"time"

	domain "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// fakeClock — детерминированные часы (тесты без sleep).
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) Now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.t }
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

func TestSchedulerDedupAndLimit(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	s := NewScheduler(SchedulerOptions{Clock: clk, Workers: 1, ProbesPerMinute: 60, MaxPending: 2})
	key, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "a.example", 443)
	// Дедупликация по ключу и пути.
	if !s.Schedule(key, domain.PathDirect, clk.Now().Add(time.Minute)) {
		t.Fatal("первая задача должна ставиться")
	}
	if s.Schedule(key, domain.PathDirect, clk.Now().Add(time.Minute)) {
		t.Error("дубликат не должен ставиться")
	}
	// Лимит maxPending=2.
	key2, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "b.example", 443)
	key3, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "c.example", 443)
	if !s.Schedule(key2, domain.PathDirect, clk.Now().Add(time.Minute)) {
		t.Fatal("вторая задача должна ставиться")
	}
	if s.Schedule(key3, domain.PathDirect, clk.Now().Add(time.Minute)) {
		t.Error("превышение maxPending должно отбрасывать задачу")
	}
	if s.Pending() != 2 {
		t.Errorf("ожидалось 2 в очереди, получено %d", s.Pending())
	}
}

func TestSchedulerTokenBucket(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	s := NewScheduler(SchedulerOptions{Clock: clk, Workers: 1, ProbesPerMinute: 60})
	now := clk.Now()
	// Burst 2: первые две попытки проходят, третья — нет (до пополнения).
	if !s.takeToken(now) {
		t.Error("первый токен должен быть")
	}
	if !s.takeToken(now) {
		t.Error("второй токен (burst) должен быть")
	}
	if s.takeToken(now) {
		t.Error("третий токен должен отклоняться до пополнения")
	}
	// После часа — пополнение.
	if !s.takeToken(now.Add(time.Hour)) {
		t.Error("после пополнения токен должен быть")
	}
}

func TestCoordinatorDecideAndRecord(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	c := NewCoordinator(CoordinatorOptions{Clock: clk, MaxEntries: 100})
	key, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "game.example", 10830)
	// Нет истории → direct.
	d := c.Decide(key, domain.Policy{DirectAllowed: true, ProxyAllowed: true}, domain.Availability{DirectOK: true, ProxyOK: true})
	if d.Route != domain.PathDirect {
		t.Errorf("ожидался direct, получен %v", d.Route)
	}
	// Успех direct → direct_ok.
	c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	st, _, _ := c.Snapshot(key)
	if st != domain.StateDirectOK {
		t.Errorf("ожидался direct_ok, получен %v", st)
	}
}

func TestCoordinatorLRUEviction(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	c := NewCoordinator(CoordinatorOptions{Clock: clk, MaxEntries: 2})
	k1, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "a.example", 443)
	k2, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "b.example", 443)
	k3, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "c.example", 443)
	c.RecordEvent(k1, domain.Event{Type: domain.EventOpen, Now: clk.Now()})
	c.RecordEvent(k2, domain.Event{Type: domain.EventOpen, Now: clk.Now()})
	c.RecordEvent(k3, domain.Event{Type: domain.EventOpen, Now: clk.Now()})
	if c.Status("", 0, 0, 0).CacheSize != 2 {
		t.Errorf("кеш должен вытеснить до 2 записей, размер %d", c.Status("", 0, 0, 0).CacheSize)
	}
}

func TestCoordinatorReset(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	key, _ := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "a.example", 443)
	c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	c.Reset(true)
	if c.Status("", 0, 0, 0).CacheSize != 0 {
		t.Error("Reset(true) должен очистить кеш")
	}
	// Идемпотентность повторного Reset.
	c.Reset(true)
}

func TestSchedulerProbeNotRunWhenIdle(t *testing.T) {
	// В простое без используемых целей — ноль активных проверок.
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	ran := false
	probe := probeFunc(func(ctx context.Context, key domain.EndpointKey, path domain.Path) ProbeResult {
		ran = true
		return ProbeResult{}
	})
	s := NewScheduler(SchedulerOptions{Clock: clk, Probe: probe, Workers: 1, ProbesPerMinute: 60})
	s.Start()
	defer s.Stop()
	// Нет задач — проба не запускается.
	time.Sleep(50 * time.Millisecond)
	if ran {
		t.Error("в простое проба не должна запускаться")
	}
}

type probeFunc func(ctx context.Context, key domain.EndpointKey, path domain.Path) ProbeResult

func (f probeFunc) Probe(ctx context.Context, key domain.EndpointKey, path domain.Path) ProbeResult {
	return f(ctx, key, path)
}
