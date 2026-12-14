package kernel

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type fakeStore struct {
	summary ProfileSummary
	err     error
}

func (s *fakeStore) Summary() (ProfileSummary, error) { return s.summary, s.err }

// failFirstModule — модуль, падающий на первом Init (для «нового запуска»).
type failFirstModule struct {
	mu       sync.Mutex
	initRuns int
	inited   bool
}

func (m *failFirstModule) Name() string           { return "fail-first" }
func (m *failFirstModule) Capabilities() []string { return []string{"state.read"} }
func (m *failFirstModule) Init(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initRuns++
	if m.initRuns == 1 {
		return errors.New("первый запуск упал")
	}
	m.inited = true
	return nil
}
func (m *failFirstModule) runs() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.initRuns
}

// TestC04_LazyCounters — приёмка C04: ноль фабрик после старта и status,
// одна инициализация на конкурентную группу, новый запуск после отказа.
func TestC04_LazyCounters(t *testing.T) {
	r := NewRegistry()
	store := &fakeStore{summary: ProfileSummary{ProfileID: "default", Revision: 3, Nodes: 2}}
	mod := NewSummaryModule(store)
	if err := r.Register(mod); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Ноль фабрик после регистрации.
	if mod.InitRuns() != 0 {
		t.Fatalf("после регистрации InitRuns = %d, хотим 0", mod.InitRuns())
	}
	// Ноль после status (State не инициализирует).
	if _, err := r.State("profile-summary"); err != nil {
		t.Fatalf("state: %v", err)
	}
	if mod.InitRuns() != 0 {
		t.Fatalf("после status InitRuns = %d, хотим 0", mod.InitRuns())
	}

	// 20 одновременных запросов — одна инициализация.
	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = r.Get("profile-summary")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("get[%d]: %v", i, err)
		}
	}
	if mod.InitRuns() != 1 {
		t.Fatalf("после %d конкурентных запросов InitRuns = %d, хотим 1", n, mod.InitRuns())
	}

	// Сводка из инъецированного хранилища.
	sum, err := mod.Summary()
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if sum.ProfileID != "default" || sum.Revision != 3 || sum.Nodes != 2 {
		t.Errorf("summary = %+v", sum)
	}
}

// TestC04_FreshRunAfterFailure — ошибка инициализации разрешает следующую
// попытку (новый запуск после отказа).
func TestC04_FreshRunAfterFailure(t *testing.T) {
	r := NewRegistry()
	m := &failFirstModule{}
	r.Register(m)
	if _, err := r.Get("fail-first"); err == nil {
		t.Fatal("ожидали ошибку первого запуска")
	}
	if m.runs() != 1 {
		t.Fatalf("runs = %d, хотим 1", m.runs())
	}
	// Повторное обращение — новый запуск (успешный).
	if _, err := r.Get("fail-first"); err != nil {
		t.Fatalf("второй запуск: %v", err)
	}
	if m.runs() != 2 {
		t.Fatalf("runs = %d, хотим 2 (новый запуск после отказа)", m.runs())
	}
}

func TestC04_CapabilityIndex(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeModule{name: "alpha", caps: []string{"state.read", "events"}})
	r.Register(&fakeModule{name: "beta", caps: []string{"events", "jobs"}})
	idx := r.CapabilityIndex()
	// state.read только у alpha; jobs только у beta; events — у обоих,
	// детерминированно выигрывает меньшее имя (alpha).
	if idx["state.read"] != "alpha" {
		t.Errorf("state.read = %s, хотим alpha", idx["state.read"])
	}
	if idx["jobs"] != "beta" {
		t.Errorf("jobs = %s, хотим beta", idx["jobs"])
	}
	if idx["events"] != "alpha" {
		t.Errorf("events = %s, хотим alpha (детерминизм по имени)", idx["events"])
	}
	// Индекс — снимок: изменение не влияет на реестр и обратно.
	idx["state.read"] = "podmeneno"
	if r.CapabilityIndex()["state.read"] != "alpha" {
		t.Error("индекс не является независимым снимком")
	}
	// Индекс не инициализирует модули.
	for _, name := range r.Names() {
		if st, _ := r.State(name); st != StateRegistered {
			t.Errorf("модуль %s инициализирован построением индекса (%s)", name, st)
		}
	}
}

func TestC04_SummaryModuleNoStore(t *testing.T) {
	r := NewRegistry()
	r.Register(NewSummaryModule(nil))
	if _, err := r.Get("profile-summary"); err == nil {
		t.Fatal("модуль без хранилища должен падать при инициализации")
	}
}
