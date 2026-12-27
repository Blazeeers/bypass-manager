package daemon

import (
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// fakeSysProxy — фейковый SystemProxyPort: записывает вызовы, состояние
// инъектируемо (офлайн: без системных эффектов).
type fakeSysProxy struct {
	mu       sync.Mutex
	state    SystemProxyView
	applies  []SystemProxyView
	restores []SystemProxyView
	foreign  bool
	denied   bool
	applyErr error
}

func (f *fakeSysProxy) Read() (SystemProxyView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, nil
}

func (f *fakeSysProxy) Apply(desired SystemProxyView) (SystemProxyOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, desired)
	if f.applyErr != nil {
		return SystemProxyOutcome{}, f.applyErr
	}
	if f.foreign {
		return SystemProxyOutcome{Foreign: true, Reason: "чужой прокси", Previous: f.state}, nil
	}
	if f.denied {
		return SystemProxyOutcome{Denied: true, Reason: "отказ прав"}, nil
	}
	prev := f.state
	f.state = desired
	return SystemProxyOutcome{OK: true, Previous: prev}, nil
}

func (f *fakeSysProxy) Restore(prev SystemProxyView) (SystemProxyOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restores = append(f.restores, prev)
	old := f.state
	f.state = prev
	return SystemProxyOutcome{OK: true, Previous: old}, nil
}

func (f *fakeSysProxy) counts() (applies, restores int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applies), len(f.restores)
}

// routingTestServer — сервер с фейковым исполнителем (сеанс running,
// путь verified) и фейковым портом системного прокси.
func routingTestServer(t *testing.T) (*Server, *fakeExecutor, *fakeSysProxy) {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	sp := &fakeSysProxy{}
	s.SetSystemProxyPort(sp)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionRunning, "generation": 1}
	}); err != nil {
		t.Fatal(err)
	}
	ex.mu.Lock()
	ex.status = ExecutorStatus{Running: true, Path: "verified", ListenAddr: "127.0.0.1:10818", Generation: 1}
	ex.mu.Unlock()
	return s, ex, sp
}

// TestRoutingTickSystemProxyOn — сеанс running+verified, xray_system_proxy
// по умолчанию true: Apply вызван с Server=ListenAddr; Previous сохранён.
func TestRoutingTickSystemProxyOn(t *testing.T) {
	s, _, sp := routingTestServer(t)
	s.routingTick()
	applies, _ := sp.counts()
	if applies != 1 {
		t.Fatalf("Apply = %d, хотим 1", applies)
	}
	sp.mu.Lock()
	got := sp.applies[0]
	sp.mu.Unlock()
	if got.Server != "127.0.0.1:10818" || !got.Enabled {
		t.Errorf("Apply = %+v, хотим Server=127.0.0.1:10818", got)
	}
	if got.Bypass == "" {
		t.Errorf("bypass-лист пуст: %+v", got)
	}
	prev, ok := s.loadProxyPrevious()
	if !ok || prev.Server != "" {
		t.Errorf("proxy_previous: %+v, ok=%v", prev, ok)
	}
}

// TestRoutingTickSystemProxyOff — xray_system_proxy=false: Restore
// с сохранённым Previous; ключ очищен.
func TestRoutingTickSystemProxyOff(t *testing.T) {
	s, _, sp := routingTestServer(t)
	s.routingTick() // включение
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-loop-off",
		"patch":               map[string]any{"xray_system_proxy": false},
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	}); e != nil {
		t.Fatal(e)
	}
	s.routingTick() // выключение
	_, restores := sp.counts()
	if restores != 1 {
		t.Fatalf("Restore = %d, хотим 1", restores)
	}
	if _, ok := s.loadProxyPrevious(); ok {
		t.Errorf("proxy_previous не очищен")
	}
}

// TestRoutingTickPanicDisabled — panic_disabled: прокси не включается;
// если Previous сохранён — снимается (безопасное состояние).
func TestRoutingTickPanicDisabled(t *testing.T) {
	s, _, sp := routingTestServer(t)
	s.routingTick() // включение
	if _, e := s.store.Save(func(st *storage.State) { st.Data["panic_disabled"] = true }); e != nil {
		t.Fatal(e)
	}
	s.routingTick()
	applies, restores := sp.counts()
	if applies != 1 {
		t.Errorf("Apply = %d при panic_disabled, хотим 1 (только первичное включение)", applies)
	}
	if restores != 1 {
		t.Errorf("Restore = %d при panic_disabled, хотим 1 (снятие)", restores)
	}
	if _, ok := s.loadProxyPrevious(); ok {
		t.Errorf("proxy_previous не очищен после снятия")
	}
}

// TestRoutingTickForeignNotRepeated — Foreign: Apply не повторяется, пока
// наблюдаемое состояние не изменится.
func TestRoutingTickForeignNotRepeated(t *testing.T) {
	s, _, sp := routingTestServer(t)
	sp.mu.Lock()
	sp.foreign = true
	sp.mu.Unlock()
	s.routingTick()
	s.routingTick()
	s.routingTick()
	applies, _ := sp.counts()
	if applies != 1 {
		t.Errorf("Apply = %d при Foreign, хотим 1 (без повторов)", applies)
	}
	if s.sysproxyBlockReasonText() == "" {
		t.Errorf("причина Foreign не видна (routing.state.system_proxy.reason)")
	}
	// Изменение наблюдаемого состояния — подавление снято, новый Apply.
	sp.mu.Lock()
	sp.state = SystemProxyView{Enabled: true, Server: "http=corp:8080", Owner: "foreign"}
	sp.foreign = false
	sp.mu.Unlock()
	s.routingTick()
	applies, _ = sp.counts()
	if applies != 2 {
		t.Errorf("Apply = %d после изменения состояния, хотим 2", applies)
	}
}

// TestRoutingTickNoRepeatWhenApplied — повторный такт при уже применённом
// прокси: Apply не вызывается.
func TestRoutingTickNoRepeatWhenApplied(t *testing.T) {
	s, _, sp := routingTestServer(t)
	s.routingTick()
	s.routingTick()
	s.routingTick()
	applies, _ := sp.counts()
	if applies != 1 {
		t.Errorf("Apply = %d, хотим 1 (состояние уже применено)", applies)
	}
}

// TestRoutingTickNoPort — порт не подключён: такт безопасен (no-op).
func TestRoutingTickNoPort(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.routingTick() // не паникует, эффектов нет
}

// orphanProxySetup — сиротский системный прокси после падения демона:
// сеанс stopped, proxy_previous сохранён (disabled), наблюдаемый прокси
// включён на наш ListenAddr.
func orphanProxySetup(t *testing.T) (*Server, *fakeSysProxy) {
	t.Helper()
	s, _, sp := routingTestServer(t)
	s.saveProxyPrevious(SystemProxyView{Enabled: false})
	sp.mu.Lock()
	sp.state = SystemProxyView{Enabled: true, Server: "127.0.0.1:10818"}
	sp.mu.Unlock()
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionStopped, "generation": 1}
	}); err != nil {
		t.Fatal(err)
	}
	return s, sp
}

// TestRoutingTickOrphanProxyRestored — сиротский прокси: такт восстанавливает
// сохранённое Previous (Restore) и очищает ключ proxy_previous.
func TestRoutingTickOrphanProxyRestored(t *testing.T) {
	s, sp := orphanProxySetup(t)
	s.routingTick()
	_, restores := sp.counts()
	if restores != 1 {
		t.Fatalf("Restore = %d, хотим 1", restores)
	}
	sp.mu.Lock()
	got := sp.restores[0]
	sp.mu.Unlock()
	if got.Enabled {
		t.Errorf("Restore = %+v, хотим Previous (disabled)", got)
	}
	if _, ok := s.loadProxyPrevious(); ok {
		t.Errorf("proxy_previous не очищен")
	}
}

// TestRoutingLoopFirstTickImmediate — первый такт случается сразу при
// старте цикла, без ожидания 5-секундного тикера.
func TestRoutingLoopFirstTickImmediate(t *testing.T) {
	s, sp := orphanProxySetup(t)
	done := make(chan struct{})
	go func() { s.routingLoop(); close(done) }()
	t.Cleanup(func() { close(s.stopCh); <-done })
	deadline := time.Now().Add(1 * time.Second)
	for {
		_, restores := sp.counts()
		if restores >= 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, restores := sp.counts(); restores < 1 {
		t.Fatalf("первый такт не случился за 1 с (тикер %v): Restore = %d", routingTickEvery, restores)
	}
}
