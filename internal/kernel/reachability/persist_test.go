package reachability

import (
	"sync"
	"testing"
	"time"

	domain "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// fakeStore — фейковый SnapshotStore (тесты без диска).
type fakeStore struct {
	mu      sync.Mutex
	records map[domain.EndpointKey]PersistedRecord
	saves   int
	failOn  bool
}

func (f *fakeStore) Load() (map[domain.EndpointKey]PersistedRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn {
		return nil, errFakeDisk
	}
	out := map[domain.EndpointKey]PersistedRecord{}
	for k, v := range f.records {
		out[k] = v
	}
	return out, nil
}

func (f *fakeStore) Save(records map[domain.EndpointKey]PersistedRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves++
	if f.failOn {
		return errFakeDisk
	}
	f.records = records
	return nil
}

var errFakeDisk = &fakeDiskError{}

type fakeDiskError struct{}

func (e *fakeDiskError) Error() string { return "имитация ошибки диска" }

func testKey(t *testing.T) domain.EndpointKey {
	t.Helper()
	k, err := domain.NewEndpointKey("n", "p", "s", domain.TransportTCP, "game.example", 10830)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCoordinatorPersistRoundtrip(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	c.SetStore(store, true)
	key := testKey(t)
	c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	c.Stop() // SaveOnStop
	if store.saves == 0 {
		t.Fatal("штатная остановка должна сохранять кеш")
	}
	// Новый координатор с тем же хранилищем восстанавливает состояние.
	c2 := NewCoordinator(CoordinatorOptions{Clock: clk})
	c2.SetStore(store, true)
	st, preferred, last := c2.Snapshot(key)
	if st != domain.StateDirectOK || last != domain.PathDirect || preferred != domain.PathDirect {
		t.Errorf("состояние не восстановлено: state=%v preferred=%v last=%v", st, preferred, last)
	}
}

func TestCoordinatorPersistFalseNoWrite(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	c.SetStore(store, false) // persist=false — не писать
	key := testKey(t)
	c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	c.Stop()
	if store.saves != 0 {
		t.Errorf("persist=false не должен писать, сохранений: %d", store.saves)
	}
}

func TestCoordinatorFlushThrottle(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	c.SetStore(store, true)
	key := testKey(t)
	// Серия событий в пределах 60 с — не более одного снимка.
	for i := 0; i < 10; i++ {
		c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	}
	if store.saves > 1 {
		t.Errorf("снимок не чаще раза в 60 с, сохранений: %d", store.saves)
	}
	clk.Advance(61 * time.Second)
	c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	if store.saves < 2 {
		t.Errorf("после интервала снимок должен сохраняться, сохранений: %d", store.saves)
	}
}

func TestCoordinatorDiskErrorKeepsRAM(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{failOn: true}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	c.SetStore(store, true) // ошибка загрузки — чистый старт в RAM
	key := testKey(t)
	st := c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: clk.Now(), Quality: domain.QualityStrong})
	if st != domain.StateDirectOK {
		t.Error("ошибка диска не должна мешать работе в RAM")
	}
	c.Stop() // ошибка сохранения — не паника
}

func TestCoordinatorLoadDropsFuture(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	store := &fakeStore{records: map[domain.EndpointKey]PersistedRecord{
		testKey(t): {State: domain.StateDirectOK, LastConfirmed: domain.PathDirect, LastGood: clk.Now().Add(time.Hour)},
	}}
	c := NewCoordinator(CoordinatorOptions{Clock: clk})
	c.SetStore(store, true)
	st, _, _ := c.Snapshot(testKey(t))
	if st != domain.StateUnknown {
		t.Errorf("будущая метка должна отбрасываться, получено %v", st)
	}
}

func TestCoordinatorLiveWriterDrainsOnStop(t *testing.T) {
	store := &fakeStore{}
	c := NewCoordinator(CoordinatorOptions{})
	c.SetStore(store, true)
	c.Start()
	key := testKey(t)
	for i := 0; i < 100; i++ {
		c.RecordEvent(key, domain.Event{Type: domain.EventFirstReply, Path: domain.PathDirect, Now: time.Now(), Quality: domain.QualityStrong})
	}
	c.Stop()
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.saves < 1 || store.saves > 2 || store.records[key].State != domain.StateDirectOK {
		t.Fatal("missing or excessive snapshots", store.saves)
	}
}
