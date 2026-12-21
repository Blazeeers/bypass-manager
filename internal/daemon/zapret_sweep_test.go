package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// fakeSweepDPI — DPI-контроллер со стратегиями и записью trial-запусков.
type fakeSweepDPI struct {
	mu         sync.Mutex
	strategies []string
	previous   string
	setted     []string
	trials     []string
	stopped    int
	restarts   int
	probe      *fakeStreamProbe
}

func (f *fakeSweepDPI) Status(ctx context.Context) DPIState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return DPIState{Observed: "running", Strategy: f.previous}
}
func (f *fakeSweepDPI) Start(ctx context.Context) error { return nil }
func (f *fakeSweepDPI) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped++
	return nil
}
func (f *fakeSweepDPI) Restart(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	return nil
}
func (f *fakeSweepDPI) Strategies(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.strategies, nil
}
func (f *fakeSweepDPI) SetStrategy(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setted = append(f.setted, name)
	return nil
}
func (f *fakeSweepDPI) LaunchTrial(ctx context.Context, name string) (func(), error) {
	f.mu.Lock()
	f.trials = append(f.trials, name)
	if f.probe != nil {
		f.probe.mu.Lock()
		f.probe.current = name
		f.probe.mu.Unlock()
	}
	f.mu.Unlock()
	return func() {}, nil
}
func (f *fakeSweepDPI) settled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.setted...)
}

// fakeStreamProbe — результаты замеров по кандидатам.
type fakeStreamProbe struct {
	mu      sync.Mutex
	current string
	ytOK    map[string]bool
	ytMS    map[string]int
	dcOK    map[string]bool
}

func (f *fakeStreamProbe) Baseline(ctx context.Context) (bool, int) { return true, 1 }

func (f *fakeStreamProbe) YouTube(ctx context.Context, viaProxy bool) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ytOK[f.current] {
		return "ok", f.ytMS[f.current]
	}
	return "bad", 9999
}

func (f *fakeStreamProbe) Discord(ctx context.Context, viaProxy bool) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dcOK[f.current] {
		return "ok", 1
	}
	return "bad", 9999
}

func zeroSweepWait(t *testing.T) {
	t.Helper()
	old := sweepWait
	sweepWait = 0
	t.Cleanup(func() { sweepWait = old })
}

// TestZapretSweepWinner — рейтинг: ok-кандидаты по скорости; победитель
// установлен и запомнен; trial-маркер снят.
func TestZapretSweepWinner(t *testing.T) {
	zeroSweepWait(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	probe := &fakeStreamProbe{
		ytOK: map[string]bool{"slow": true, "fast": true, "bad": false},
		ytMS: map[string]int{"slow": 500, "fast": 100},
		dcOK: map[string]bool{"slow": true, "fast": true, "bad": true},
	}
	dpi := &fakeSweepDPI{strategies: []string{"slow", "fast", "bad"}, previous: "old", probe: probe}
	s.SetDPIController(dpi)
	s.SetStreamProbe(probe)
	if _, e := s.dispatch("zapret.sweep", map[string]any{"operation_id": "op-sweep-1"}); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return len(dpi.settled()) > 0 && !s.trialActive() })
	if got := dpi.settled(); len(got) != 1 || got[0] != "fast" {
		t.Errorf("SetStrategy = %v, хотим [fast]", got)
	}
}

// TestZapretSweepAllBad — все кандидаты bad: прежняя стратегия
// восстановлена.
func TestZapretSweepAllBad(t *testing.T) {
	zeroSweepWait(t)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	probe := &fakeStreamProbe{ytOK: map[string]bool{}, dcOK: map[string]bool{}}
	dpi := &fakeSweepDPI{strategies: []string{"a", "b"}, previous: "old", probe: probe}
	s.SetDPIController(dpi)
	s.SetStreamProbe(probe)
	if _, e := s.dispatch("zapret.sweep", map[string]any{"operation_id": "op-sweep-2"}); e != nil {
		t.Fatal(e)
	}
	// Ждём и завершения задания: defer clearTrial() пишет в routing-хранилище,
	// и без этого TempDir мог удаляться прямо во время записи.
	waitFor(t, func() bool { return len(dpi.settled()) > 0 && !s.trialActive() })
	if got := dpi.settled(); len(got) != 1 || got[0] != "old" {
		t.Errorf("SetStrategy = %v, хотим восстановление [old]", got)
	}
}

// TestZapretTrialNoSwitch — trial активен: bad-evidence не переключает
// YouTube (даже после grace).
func TestZapretTrialNoSwitch(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	s.saveTrial(s.nowFunc().Add(time.Hour).UnixMilli())
	now := time.Now()
	report := map[string]any{
		"at_ms":          now.UnixMilli(),
		"fresh_until_ms": now.Add(time.Hour).UnixMilli(),
		"items": []map[string]any{
			{"id": "youtube", "path": "direct", "state": "bad", "at_ms": now.UnixMilli()},
		},
	}
	raw, _ := json.Marshal(report)
	if _, e := s.healthStore().Save(func(st *storage.State) { st.Data["report"] = string(raw) }); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now)
	s.routingTick()
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick()
	if *restarts != 0 {
		t.Errorf("reconfigure при trial = %d, хотим 0", *restarts)
	}
}

// TestZapretSetStrategyRemembers — set_strategy запоминает сеть и
// публикует zapret.changed.
func TestZapretSetStrategyRemembers(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetNetworkDetector(&fakeNetDetector{ssid: "home", gateway: "10.0.0.1"})
	s.routingTick() // зафиксировать ключ сети
	dpi := &fakeSweepDPI{previous: "old"}
	s.SetDPIController(dpi)
	sub, e := s.bus.Subscribe(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	if _, perr := s.dispatch("zapret.set_strategy", map[string]any{"operation_id": "op-strat-1", "name": "bat2"}); perr != nil {
		t.Fatal(perr)
	}
	out, perr := s.dispatch("networks.list", map[string]any{})
	if perr != nil {
		t.Fatal(perr)
	}
	networks, _ := out["networks"].(map[string]any)
	if len(networks) != 1 {
		t.Fatalf("networks = %v", networks)
	}
	var changed bool
	deadline := time.Now().Add(time.Second)
	for !changed && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if ev.Type == "zapret.changed" {
				changed = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !changed {
		t.Error("zapret.changed не опубликовано")
	}
}

// TestHealthTrialFlag — trial-маркер активен: отчёт здоровья trial=true.
func TestHealthTrialFlag(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetHealthProber(&fakeHealthProber{})
	s.saveTrial(s.nowFunc().Add(time.Hour).UnixMilli())
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.maybeHealthCycle(st)
	waitFor(t, func() bool {
		saved, err := s.healthStore().Load()
		if err != nil {
			return false
		}
		raw, _ := saved.Data["report"].(string)
		return raw != ""
	})
	healthIdle(t, s)
	out, e := s.dispatch("health.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	report, _ := out["report"].(map[string]any)
	if report == nil || report["trial"] != true {
		t.Errorf("report = %v, хотим trial=true", report)
	}
}

// TestZapretNoAdapter — без DPI-адаптера методы возвращают
// FEATURE_UNAVAILABLE.
func TestZapretNoAdapter(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"zapret.sweep", "zapret.set_strategy", "zapret.restart"} {
		params := map[string]any{"operation_id": "op-no-adapter"}
		if method == "zapret.set_strategy" {
			params["name"] = "x"
		}
		if _, e := s.dispatch(method, params); e == nil || e.Kind != protocol.KindFeatureUnavailable {
			t.Errorf("%s: %v, хотим FEATURE_UNAVAILABLE", method, e)
		}
	}
}
