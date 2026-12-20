package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// fakeHealthProber — фейковый порт проб: считает запуски, состояние
// инъектируемо (офлайн).
type fakeHealthProber struct {
	mu     sync.Mutex
	runs   int
	items  []string
	state  string
	detail string
}

func (f *fakeHealthProber) Run(ctx context.Context, env HealthEnv, items []string) []HealthProbeResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	f.items = items
	state, detail := f.state, f.detail
	if state == "" {
		state = "ok"
	}
	out := make([]HealthProbeResult, 0, len(items))
	for _, id := range items {
		out = append(out, HealthProbeResult{ID: id, Path: "vpn", State: state, Detail: detail, MS: 1, AtMS: time.Now().UnixMilli()})
	}
	return out
}

func (f *fakeHealthProber) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// fakeDPI/fakeTgws — контроллеры механизмов: observable running (сервисные
// пункты здоровья без адаптеров — bad по плану P0.5.3); fakeDPI считает
// вызовы Stop (тест тумблера P1.2.1).
type fakeDPI struct {
	mu       sync.Mutex
	observed string
	stops    int
	starts   int
}

func (f *fakeDPI) Status(ctx context.Context) DPIState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return DPIState{Observed: f.observed}
}
func (f *fakeDPI) Start(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return nil
}
func (f *fakeDPI) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return nil
}
func (f *fakeDPI) Restart(ctx context.Context) error { return nil }
func (f *fakeDPI) Strategies(ctx context.Context) ([]string, error) {
	return nil, nil
}
func (f *fakeDPI) SetStrategy(ctx context.Context, name string) error { return nil }
func (f *fakeDPI) LaunchTrial(ctx context.Context, name string) (func(), error) {
	return nil, nil
}
func (f *fakeDPI) stopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stops
}
func (f *fakeDPI) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

type fakeTgws struct{ observed string }

func (f fakeTgws) Status(ctx context.Context) TgwsState { return TgwsState{Observed: f.observed} }
func (f fakeTgws) Start(ctx context.Context) error      { return nil }
func (f fakeTgws) Stop(ctx context.Context) error       { return nil }
func (f fakeTgws) Restart(ctx context.Context) error    { return nil }

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !cond() {
		t.Fatal("условие не выполнено за 3 с")
	}
}

func healthIdle(t *testing.T, s *Server) {
	t.Helper()
	waitFor(t, func() bool {
		s.healthMu.Lock()
		defer s.healthMu.Unlock()
		return !s.healthRunning
	})
}

// TestHealthCycleSchedule — расписание: второй вызов раньше периода пробайдер
// не запускает; после смены времени (nowFunc) — запускает.
func TestHealthCycleSchedule(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prober := &fakeHealthProber{}
	s.SetHealthProber(prober)
	now := time.Now()
	s.nowFunc = func() time.Time { return now }
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.maybeHealthCycle(st)
	waitFor(t, func() bool { return prober.count() == 1 })
	healthIdle(t, s)
	// Повтор раньше периода — без запуска.
	s.maybeHealthCycle(st)
	healthIdle(t, s)
	if prober.count() != 1 {
		t.Errorf("runs = %d до периода, хотим 1", prober.count())
	}
	// После смены времени — запуск.
	now = now.Add(healthCycleMinutes * time.Minute)
	s.maybeHealthCycle(st)
	waitFor(t, func() bool { return prober.count() == 2 })
	healthIdle(t, s)
}

// TestHealthReportAndEvent — отчёт сохраняется; health.updated публикуется.
func TestHealthReportAndEvent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prober := &fakeHealthProber{}
	s.SetHealthProber(prober)
	s.SetDPIController(&fakeDPI{observed: "running"})
	s.SetTgwsController(fakeTgws{observed: "running"})
	sub, err := s.bus.Subscribe(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.maybeHealthCycle(st)
	waitFor(t, func() bool { return prober.count() == 1 })
	healthIdle(t, s)
	// Событие.
	var found bool
	deadline := time.Now().Add(time.Second)
	for !found && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if ev.Type == "health.updated" {
				found = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !found {
		t.Error("health.updated не опубликовано")
	}
	// Отчёт в хранилище.
	saved, err := s.healthStore().Load()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := saved.Data["report"].(string)
	if raw == "" {
		t.Fatal("отчёт не сохранён")
	}
	var report struct {
		AtMS         int64            `json:"at_ms"`
		FreshUntilMS int64            `json:"fresh_until_ms"`
		Verdict      string           `json:"verdict"`
		Level        string           `json:"level"`
		Trial        bool             `json:"trial"`
		Items        []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	if report.Verdict != "ok" || report.Level != "ok" {
		t.Errorf("verdict/level = %s/%s, хотим ok/ok", report.Verdict, report.Level)
	}
	if len(report.Items) == 0 {
		t.Error("отчёт пуст")
	}
}

// TestHealthGet — health.get возвращает отчёт и fresh; фильтр items.
func TestHealthGet(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetHealthProber(&fakeHealthProber{})
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.maybeHealthCycle(st)
	waitFor(t, func() bool {
		saved, err := s.healthStore().Load()
		if err != nil {
			return false // транзитный сбой чтения: продолжаем опрос
		}
		raw, _ := saved.Data["report"].(string)
		return raw != ""
	})
	healthIdle(t, s)
	out, e := s.dispatch("health.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["fresh"] != true {
		t.Errorf("fresh = %v, хотим true", out["fresh"])
	}
	report, _ := out["report"].(map[string]any)
	if report == nil {
		t.Fatal("report пуст")
	}
	out, e = s.dispatch("health.get", map[string]any{"items": []any{"youtube"}})
	if e != nil {
		t.Fatal(e)
	}
	report, _ = out["report"].(map[string]any)
	items, _ := report["items"].([]any)
	if len(items) != 1 {
		t.Errorf("фильтр items: %v", items)
	}
}

// TestHealthRun — health.run создаёт задание; итог обновляет отчёт.
func TestHealthRun(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prober := &fakeHealthProber{}
	s.SetHealthProber(prober)
	out, e := s.dispatch("health.run", map[string]any{"operation_id": "op-health-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["state"] != "queued" || out["job_id"] == "" {
		t.Fatalf("health.run = %+v", out)
	}
	waitFor(t, func() bool { return prober.count() == 1 })
	if _, _, err := waitTerminal(t, s, out["job_id"].(string)); err != nil {
		t.Fatal(err)
	}
	// Повтор с тем же operation_id — идемпотентно.
	out2, e := s.dispatch("health.run", map[string]any{"operation_id": "op-health-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out2["job_id"] != out["job_id"] {
		t.Errorf("повтор: %+v", out2)
	}
	// Без operation_id — INVALID_PARAMS.
	if _, e := s.dispatch("health.run", map[string]any{}); e == nil || e.Kind != "INVALID_PARAMS" {
		t.Errorf("без operation_id: %v", e)
	}
}

// TestHealthVerdictLevel — критичный bad → fail/down; только warn → warn/degraded.
func TestHealthVerdictLevel(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prober := &fakeHealthProber{state: "bad", detail: "плохо"}
	s.SetHealthProber(prober)
	s.SetDPIController(&fakeDPI{observed: "running"})
	s.SetTgwsController(fakeTgws{observed: "running"})
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.maybeHealthCycle(st)
	waitFor(t, func() bool { return prober.count() == 1 })
	healthIdle(t, s)
	out, e := s.dispatch("health.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	report, _ := out["report"].(map[string]any)
	if report["verdict"] != "fail" || report["level"] != "down" {
		t.Errorf("critical bad: verdict=%v level=%v, хотим fail/down", report["verdict"], report["level"])
	}
	// Только warn (minor-пункт): telegram — minor.
	prober.mu.Lock()
	prober.state = "warn"
	prober.mu.Unlock()
	now := s.nowFunc().Add(healthCycleMinutes * time.Minute)
	s.nowFunc = func() time.Time { return now }
	s.maybeHealthCycle(st)
	waitFor(t, func() bool { return prober.count() == 2 })
	healthIdle(t, s)
	out, e = s.dispatch("health.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	report, _ = out["report"].(map[string]any)
	if report["verdict"] != "warn" || report["level"] != "degraded" {
		t.Errorf("warn: verdict=%v level=%v, хотим warn/degraded", report["verdict"], report["level"])
	}
}
