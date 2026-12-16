package kernel

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeModule struct {
	name     string
	caps     []string
	initErr  error
	initRuns int
}

func (m *fakeModule) Name() string           { return m.name }
func (m *fakeModule) Capabilities() []string { return m.caps }
func (m *fakeModule) Init(ctx context.Context) error {
	m.initRuns++
	return m.initErr
}

func TestRegistryLazyInit(t *testing.T) {
	r := NewRegistry()
	m := &fakeModule{name: "alpha", caps: []string{"state.read"}}
	if err := r.Register(m); err != nil {
		t.Fatalf("register: %v", err)
	}
	if m.initRuns != 0 {
		t.Fatal("регистрация не должна инициализировать модуль")
	}
	st, _ := r.State("alpha")
	if st != StateRegistered {
		t.Errorf("состояние = %s, хотим registered", st)
	}
	got, err := r.Get("alpha")
	if err != nil || got != m {
		t.Fatalf("get = %v, %v", got, err)
	}
	if m.initRuns != 1 {
		t.Errorf("initRuns = %d, хотим 1", m.initRuns)
	}
	st, _ = r.State("alpha")
	if st != StateReady {
		t.Errorf("состояние = %s, хотим ready", st)
	}
	// Повторное обращение — без повторной инициализации.
	if _, err := r.Get("alpha"); err != nil || m.initRuns != 1 {
		t.Errorf("повторный get: initRuns = %d", m.initRuns)
	}
}

func TestRegistryInitFailureRetry(t *testing.T) {
	r := NewRegistry()
	m := &fakeModule{name: "beta", initErr: errors.New("сбой")}
	r.Register(m)
	if _, err := r.Get("beta"); err == nil {
		t.Fatal("ожидали ошибку инициализации")
	}
	st, _ := r.State("beta")
	if st != StateFailed {
		t.Errorf("состояние = %s, хотим failed", st)
	}
	// Повторное обращение повторяет Init (политика retry).
	if _, err := r.Get("beta"); err == nil || m.initRuns != 2 {
		t.Errorf("retry: err=%v initRuns=%d", err, m.initRuns)
	}
}

func TestRegistryDuplicateAndUnknown(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeModule{name: "x"})
	if err := r.Register(&fakeModule{name: "x"}); err == nil {
		t.Error("дубликат имени должен отвергаться")
	}
	if err := r.Register(&fakeModule{name: ""}); err == nil {
		t.Error("пустое имя должно отвергаться")
	}
	if _, err := r.Get("nope"); err == nil {
		t.Error("неизвестный модуль — ошибка")
	}
}

func TestRegistryCapabilities(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeModule{name: "a", caps: []string{"events", "jobs"}})
	r.Register(&fakeModule{name: "b", caps: []string{"events", "update"}})
	caps := r.Capabilities()
	want := []string{"events", "jobs", "update"}
	if len(caps) != len(want) {
		t.Fatalf("capabilities = %v, хотим %v", caps, want)
	}
	for i := range want {
		if caps[i] != want[i] {
			t.Errorf("capabilities[%d] = %s, хотим %s", i, caps[i], want[i])
		}
	}
}

func TestBusPublishSubscribe(t *testing.T) {
	b := NewBus()
	sub, err := b.Subscribe(0, 8)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	ev1 := b.Publish("test.a", 1)
	ev2 := b.Publish("test.b", 2)
	if ev1.Seq != 1 || ev2.Seq != 2 {
		t.Fatalf("seq = %d,%d", ev1.Seq, ev2.Seq)
	}
	select {
	case ev := <-sub.Events():
		if ev.Type != "test.a" {
			t.Errorf("первое событие = %s", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("событие не доставлено")
	}
	select {
	case ev := <-sub.Events():
		if ev.Type != "test.b" {
			t.Errorf("второе событие = %s", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("второе событие не доставлено")
	}
}

func TestBusHistoryAndResync(t *testing.T) {
	b := NewBus()
	b.Publish("a", nil)
	b.Publish("b", nil)
	// Подписка с after_seq=1 получает только более новые.
	sub, err := b.Subscribe(1, 8)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	ev := <-sub.Events()
	if ev.Seq != 2 {
		t.Errorf("seq = %d, хотим 2", ev.Seq)
	}
	// after_seq вне буфера — ErrResync.
	if _, err := b.Subscribe(0, 8); err != ErrResync {
		// Буфер ещё держит seq 1..2, afterSeq=0 >= oldest-1=0 — не resync.
		if err != nil {
			t.Fatalf("неожиданная ошибка: %v", err)
		}
	}
	// Вытеснение из буфера: after_seq старее oldest — ErrResync.
	big := NewBus()
	big.limit = 2
	big.Publish("a", nil)
	big.Publish("b", nil)
	big.Publish("c", nil) // вытесняет a
	if _, err := big.Subscribe(0, 8); err != ErrResync {
		t.Errorf("ожидали ErrResync, получили %v", err)
	}
}

func TestBusOverflowResync(t *testing.T) {
	b := NewBus()
	sub, _ := b.Subscribe(0, 2) // очередь на 2
	b.Publish("a", nil)
	b.Publish("b", nil)
	b.Publish("c", nil) // переполнение
	// Drain очереди.
	<-sub.Events()
	<-sub.Events()
	if !sub.Resynced() {
		t.Error("подписка должна быть помечена resynced после переполнения")
	}
	// Resynced-подписка больше не получает события.
	b.Publish("d", nil)
	select {
	case ev := <-sub.Events():
		t.Errorf("resynced-подписка получила событие %v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestBusUnsubscribe(t *testing.T) {
	b := NewBus()
	sub, _ := b.Subscribe(0, 4)
	b.Unsubscribe(sub)
	b.Publish("a", nil)
	// Канал подписки закрыт при unsubscribe: приём даёт ok=false.
	if ev, ok := <-sub.Events(); ok {
		t.Errorf("после unsubscribe событие %v", ev)
	}
}
