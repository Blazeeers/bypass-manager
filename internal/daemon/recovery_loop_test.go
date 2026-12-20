package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"testing"
	"time"
)

func TestRecoveryThroughRestart(t *testing.T) {
	dir := t.TempDir()
	s, e := NewServer(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.SetWorkerSpawn(fakeSpawnForUpdate)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	g := &testGuard{scope: "namespace", armed: 1}
	s.SetGuardAdapter(g)
	s.SetFailoverEnabled(true)
	s.failover.permit = func(*storage.State, ExecutorStatus) (bool, map[string]bool) {
		return true, map[string]bool{"n1": true, "n2": true}
	}
	if e := s.startSupervisor(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(s.Stop)
	deadline := time.Now().Add(time.Second)
	for !s.supervisorReady() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !s.supervisorReady() {
		t.Fatal("worker not ready")
	}
	_, e = s.store.Save(func(st *storage.State) {
		fullSessionConfig(st)
		st.Data["selection_mode"] = "auto"
		st.Data["catalog"] = map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "n1", "endpoint": "127.0.0.1:443"}, map[string]any{"id": "n2", "endpoint": "127.0.0.1:444"}}}
		setSessionState(st, SessionRunning, ObsSupervisorWorker, 5)
	})
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	s.nowFunc = func() time.Time { return now }
	sample := func() {
		st, _ := s.store.Load()
		ex.mu.Lock()
		ex.status = ExecutorStatus{Generation: int64(connGeneration(st)), Path: "unavailable", Running: true, PathMeasuredAt: now}
		ex.mu.Unlock()
		s.recoveryTick()
	}
	sample()
	sample()
	sample()
	if len(ex.starts) != 0 {
		t.Fatal("one observation counted repeatedly")
	}
	now = now.Add(time.Second)
	sample()
	now = now.Add(time.Second)
	sample()
	if len(ex.starts) != 1 {
		t.Fatalf("expected one restart: %+v", s.failover.last)
	}
	// Окно бюджета (10 мин) истекло — бюджет сброшен, первая попытка —
	// переподключение текущего узла (кулдаун автосмены реконнект не
	// блокирует).
	now = now.Add(11 * time.Minute)
	for i := 0; i < 3; i++ {
		now = now.Add(time.Second)
		sample()
	}
	st, _ := s.store.Load()
	if len(ex.starts) != 2 || activeNodeOf(st) != "n1" || connStatus(st) != SessionRunning {
		t.Fatalf("reconnect after cooldown failed: %+v %v node=%s", s.failover.last, ex.starts, activeNodeOf(st))
	}
	// Следующее подтверждение деградации — переключение на альтернативу
	// (пауза между действиями 30 с выдержана; кулдаун автосмены не
	// мешает: автосмен ещё не было).
	for i := 0; i < 3; i++ {
		now = now.Add(15 * time.Second)
		sample()
	}
	st, _ = s.store.Load()
	if len(ex.starts) != 3 || activeNodeOf(st) != "n2" || connStatus(st) != SessionRunning {
		t.Fatalf("switch failed: %+v %v node=%s", s.failover.last, ex.starts, activeNodeOf(st))
	}
	g.disconnect = true
	for i := 0; i < 4; i++ {
		now = now.Add(time.Minute)
		sample()
	}
	if len(ex.starts) != 3 {
		t.Fatal("restart without guard")
	}
}

type switchingGuard struct {
	testGuard
	index int
}

func (g *switchingGuard) GuardCall(q guardipc.Request) (guardipc.Report, error) {
	r, e := g.testGuard.GuardCall(q)
	r.Counters = &guardipc.Reading{Index: g.index}
	return r, e
}
func TestGuardGenerationChange(t *testing.T) {
	g := &switchingGuard{testGuard: testGuard{scope: "namespace", armed: 1}, index: 1}
	s, _ := NewServer(t.TempDir())
	s.SetGuardAdapter(g)
	a, ok := s.statsSource.ReadStats()
	if !ok {
		t.Fatal("missing source")
	}
	g.index++
	b, ok := s.statsSource.ReadStats()
	if !ok || b.Generation == a.Generation || b.DurationMS != 0 {
		t.Fatal("interface change not detected")
	}
	g.scope = "ipv4-host"
	if _, ok := s.namespaceProof(); ok {
		t.Fatal("host rule accepted as namespace protection")
	}
}

type strictExecutor struct{ fakeExecutor }

func (*strictExecutor) RequireNamespaceGuard() bool { return true }
func TestStrictExecutorRejectsNarrowGuard(t *testing.T) {
	s, e := NewServer(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &strictExecutor{}
	s.SetSessionExecutor(f)
	g := &testGuard{scope: "ipv4-host", armed: 1}
	s.SetGuardAdapter(g)
	if _, e = s.store.Save(func(st *storage.State) { fullSessionConfig(st); setSessionState(st, SessionStarting, ObsPending, 1) }); e != nil {
		t.Fatal(e)
	}
	if s.confirmSessionExecutor(nil) == nil || len(f.starts) != 0 {
		t.Fatal("started without strict scope")
	}
	g.scope = "namespace"
	if pe := s.confirmSessionExecutor(nil); pe != nil || len(f.starts) != 1 {
		t.Fatalf("expected protected start: %v", pe)
	}
}
