package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// --- фейки для unit-тестов восстановления сети (§5) без root/админа ---

type fakeChild struct {
	done  chan struct{}
	alive atomic.Bool
	pid   int
	stops atomic.Int32
	once  sync.Once
}

func newFakeChild(pid int) *fakeChild {
	c := &fakeChild{done: make(chan struct{}), pid: pid}
	c.alive.Store(true)
	return c
}

func (c *fakeChild) DoneCh() <-chan struct{} { return c.done }
func (c *fakeChild) Alive() bool             { return c.alive.Load() }
func (c *fakeChild) PID() int                { return c.pid }
func (c *fakeChild) Stop() error {
	c.once.Do(func() {
		c.alive.Store(false)
		c.stops.Add(1)
		close(c.done)
	})
	return nil
}

type fakeRun struct {
	child   *fakeChild
	release atomic.Int32
	cleanup atomic.Int32
	tun     atomic.Bool
}

func newFakeExternalRun(pid int, tun bool) (*externalRun, *fakeRun) {
	fr := &fakeRun{child: newFakeChild(pid)}
	fr.tun.Store(tun)
	run := &externalRun{
		child:      fr.child,
		bridgeName: "",
		addr:       "127.0.0.1:1",
		engine:     "sing-box",
		tun:        tun,
		path:       newPathMonitor(func(context.Context) error { return nil }, nil, nil, time.Hour),
		release:    func() error { fr.release.Add(1); return nil },
		cleanup:    func() { fr.cleanup.Add(1) },
	}
	return run, fr
}

type netKeyBox struct {
	mu sync.Mutex
	k  string
}

func (b *netKeyBox) get() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.k
}
func (b *netKeyBox) set(k string) {
	b.mu.Lock()
	b.k = k
	b.mu.Unlock()
}

type recoveryHarness struct {
	s        *externalSession
	box      *netKeyBox
	events   chan struct{}
	keyReads atomic.Int64
	mu       sync.Mutex
	delays   []time.Duration
	attempts int
	created  []*fakeRun
	initial  *fakeRun
}

func newRecoveryHarness(t *testing.T, initialPID int, tun bool, rebuild func(ctx context.Context, h *recoveryHarness) (*externalRun, error)) *recoveryHarness {
	return newRecoveryHarnessPoll(t, initialPID, tun, time.Hour, rebuild)
}

func newRecoveryHarnessPoll(t *testing.T, initialPID int, tun bool, poll time.Duration, rebuild func(ctx context.Context, h *recoveryHarness) (*externalRun, error)) *recoveryHarness {
	t.Helper()
	h := &recoveryHarness{box: &netKeyBox{k: "net-A"}, events: make(chan struct{}, 16)}
	keyFn := func(context.Context) string {
		h.keyReads.Add(1)
		return h.box.get()
	}
	return startRecoveryHarness(t, h, initialPID, tun, poll, keyFn, rebuild)
}

// newRecoveryHarnessWithKey — вариант с произвольным источником ключа сети
// (например, windowsNetInfo.Snapshot().StableKey() с фикстурами PS/резерва).
func newRecoveryHarnessWithKey(t *testing.T, poll time.Duration, keyFn func(context.Context) string, rebuild func(ctx context.Context, h *recoveryHarness) (*externalRun, error)) *recoveryHarness {
	t.Helper()
	h := &recoveryHarness{box: &netKeyBox{k: "net-A"}, events: make(chan struct{}, 16)}
	wrapped := func(ctx context.Context) string {
		h.keyReads.Add(1)
		return keyFn(ctx)
	}
	return startRecoveryHarness(t, h, 100, false, poll, wrapped, rebuild)
}

func startRecoveryHarness(t *testing.T, h *recoveryHarness, initialPID int, tun bool, poll time.Duration, keyFn func(context.Context) string, rebuild func(ctx context.Context, h *recoveryHarness) (*externalRun, error)) *recoveryHarness {
	t.Helper()
	initial, fr := newFakeExternalRun(initialPID, tun)
	h.initial = fr
	ctx, cancel := context.WithCancel(context.Background())
	h.s = &externalSession{
		run: initial,
		state: daemon.ExecutorStatus{
			Generation: 3, Running: true, Path: "verified", PathMeasuredAt: time.Now(),
			Engine: "sing-box", TUN: tun, PID: initialPID, ListenAddr: "127.0.0.1:1",
		},
		finished:    make(chan struct{}),
		watchCtx:    ctx,
		watchCancel: cancel,
		netKey:      keyFn,
		netEvents:   h.events,
		netPoll:     poll,
		netDebounce: 15 * time.Millisecond,
		retryDelays: []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond},
	}
	h.s.sleep = func(_ context.Context, d time.Duration) bool {
		h.mu.Lock()
		h.delays = append(h.delays, d)
		h.mu.Unlock()
		return true
	}
	h.s.rebuild = func(c context.Context) (*externalRun, error) {
		h.mu.Lock()
		h.attempts++
		h.mu.Unlock()
		return rebuild(c, h)
	}
	go func() {
		defer close(h.s.finished)
		h.s.watch(false, func(string, time.Duration) {})
	}()
	// Дожидаемся фиксации начального ключа сети наблюдателем, чтобы тест не
	// поменял сеть раньше, чем watch запомнил исходную.
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.s.mu.Lock()
		k := h.s.lastNetKey
		h.s.mu.Unlock()
		if k != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("наблюдатель не зафиксировал начальный ключ сети")
		}
		time.Sleep(time.Millisecond)
	}
	t.Cleanup(func() {
		sctx, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel2()
		_ = h.s.stop(sctx)
	})
	return h
}

func (h *recoveryHarness) attemptCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.attempts
}

func (h *recoveryHarness) delayCopy() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Duration(nil), h.delays...)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("не дождались: %s", what)
}

// --- чистый coalescer: серия уведомлений → один пересмотр ---

func TestNetworkEventCoalescer(t *testing.T) {
	base := time.Unix(1000, 0)
	c := networkEventCoalescer{quiet: 50 * time.Millisecond, max: 200 * time.Millisecond}
	c.notify(base.Add(0))
	c.notify(base.Add(10 * time.Millisecond))
	dl := c.notify(base.Add(30 * time.Millisecond))
	if want := base.Add(80 * time.Millisecond); !dl.Equal(want) {
		t.Fatalf("deadline = %v, хотим %v", dl, want)
	}
	if c.due(base.Add(79 * time.Millisecond)) {
		t.Fatal("сработало раньше тихого окна")
	}
	if !c.due(base.Add(80 * time.Millisecond)) {
		t.Fatal("не сработало по тихому окну")
	}
	c.reset()
	if c.armed || c.due(base.Add(time.Hour)) {
		t.Fatal("после reset не armed")
	}
	// Непрерывный поток: тихое окно не наступает, верхняя граница max.
	c.notify(base.Add(100 * time.Millisecond))
	for i := 1; i <= 20; i++ {
		dl = c.notify(base.Add(100*time.Millisecond + time.Duration(i*20)*time.Millisecond))
	}
	if want := base.Add(300 * time.Millisecond); !dl.Equal(want) {
		t.Fatalf("deadline при непрерывном потоке = %v, хотим %v (first+max)", dl, want)
	}
	if !c.due(base.Add(300*time.Millisecond)) || c.due(base.Add(299*time.Millisecond)) {
		t.Fatal("верхняя граница max не соблюдена")
	}
}

// --- смена сети: серия уведомлений = один пересмотр, пересборка и
// подтверждение до Running, старое поколение остановлено ---

func TestExternalNetworkChangeCoalescesAndRebuilds(t *testing.T) {
	var h *recoveryHarness
	h = newRecoveryHarness(t, 100, true, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		run, fr := newFakeExternalRun(200, true)
		h.mu.Lock()
		h.created = append(h.created, fr)
		h.mu.Unlock()
		return run, nil
	})
	// Смена сети + серия из 10 уведомлений ОС.
	h.box.set("net-B")
	for i := 0; i < 10; i++ {
		h.events <- struct{}{}
		time.Sleep(2 * time.Millisecond)
	}
	waitFor(t, "восстановление после смены сети", 2*time.Second, func() bool {
		st := h.s.health()
		return st.Running && st.PID == 200
	})
	time.Sleep(120 * time.Millisecond) // возможные лишние пересмотры
	if n := h.attemptCount(); n != 1 {
		t.Fatalf("пересборок = %d, хотим 1 (серия уведомлений объединена)", n)
	}
	if n := h.s.netGen.Load(); n != 1 {
		t.Fatalf("поколений сети = %d, хотим 1", n)
	}
	// Старое поколение остановлено: процесс, TUN, adaptive relay.
	if h.initial.child.stops.Load() != 1 || h.initial.release.Load() != 1 || h.initial.cleanup.Load() != 1 {
		t.Fatalf("старый run не остановлен: stops=%d release=%d cleanup=%d", h.initial.child.stops.Load(), h.initial.release.Load(), h.initial.cleanup.Load())
	}
	if h.initial.child.Alive() {
		t.Fatal("старый процесс жив после смены сети")
	}
	st := h.s.health()
	if !st.Running || st.Path != "verified" || st.Generation != 3 || !st.TUN || st.PID != 200 || st.Reason != "" {
		t.Fatalf("состояние после восстановления: %+v", st)
	}
	if len(h.delays) != 0 {
		t.Fatalf("задержки не ожидались (успех с первой попытки): %v", h.delayCopy())
	}
	// Новый TUN/движок сохраняет строгий режим (TUN=true), Stop гасит новое
	// поколение и освобождает ресурсы, повторный Stop идемпотентен.
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.s.stop(stopCtx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if len(h.created) != 1 || h.created[0].child.Alive() || h.created[0].release.Load() != 1 || h.created[0].cleanup.Load() != 1 {
		t.Fatalf("новый run не освобождён при Stop: alive=%v release=%d cleanup=%d", h.created[0].child.Alive(), h.created[0].release.Load(), h.created[0].cleanup.Load())
	}
	if err := h.s.stop(stopCtx); err != nil {
		t.Fatalf("повторный stop не идемпотентен: %v", err)
	}
}

// --- недоступная сеть: ограниченный backoff, затем ожидание следующей
// смены сети (нет бесконечного цикла перезапусков) ---

func TestExternalRecoveryBackoffBounded(t *testing.T) {
	calls := 0
	h := newRecoveryHarness(t, 100, false, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		calls++
		return nil, errors.New("сеть недоступна")
	})
	h.box.set("net-offline")
	h.events <- struct{}{}
	// attempts = len(retryDelays)+1 = 4
	waitFor(t, "исчерпание попыток", 2*time.Second, func() bool { return h.attemptCount() == 4 })
	time.Sleep(150 * time.Millisecond)
	if n := h.attemptCount(); n != 4 {
		t.Fatalf("перезапуски продолжились после исчерпания: attempts=%d", n)
	}
	if got := h.delayCopy(); len(got) != 3 || got[0] != 10*time.Millisecond || got[1] != 20*time.Millisecond || got[2] != 40*time.Millisecond {
		t.Fatalf("последовательность backoff = %v, хотим [10ms 20ms 40ms]", got)
	}
	st := h.s.health()
	if st.Running || st.Path != "unavailable" || !strings.Contains(st.Reason, "исчерпало попытки") {
		t.Fatalf("состояние после исчерпания: %+v", st)
	}
	if st.Generation != 3 {
		t.Fatalf("поколение сессии потеряно: %+v", st)
	}
	// Старый run остановлен, активного процесса нет.
	if h.initial.child.Alive() || h.s.currentRun() != nil {
		t.Fatal("остался активный run при недоступной сети")
	}
	// Возврат сети — новая смена: новая серия попыток с тем же лимитом.
	h.box.set("net-A2")
	h.events <- struct{}{}
	waitFor(t, "повтор после возврата сети", 2*time.Second, func() bool { return h.attemptCount() == 8 })
	time.Sleep(100 * time.Millisecond)
	if n := h.attemptCount(); n != 8 {
		t.Fatalf("лимит попыток на цикл не соблюдён: attempts=%d", n)
	}
}

// --- успех после недоступности: повторы идут по backoff и Running только
// после подтверждения пересборки ---

func TestExternalRecoveryRetriesThenRunning(t *testing.T) {
	h := newRecoveryHarness(t, 100, false, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		if h.attemptCount() < 3 {
			return nil, errors.New("интерфейс ещё не готов")
		}
		run, _ := newFakeExternalRun(300, false)
		return run, nil
	})
	h.box.set("net-B")
	h.events <- struct{}{}
	waitFor(t, "восстановление с третьей попытки", 2*time.Second, func() bool {
		st := h.s.health()
		return st.Running && st.PID == 300 && st.Path == "verified"
	})
	if n := h.attemptCount(); n != 3 {
		t.Fatalf("attempts = %d, хотим 3", n)
	}
	got := h.delayCopy()
	if len(got) != 2 || got[0] != 10*time.Millisecond || got[1] != 20*time.Millisecond {
		t.Fatalf("backoff = %v, хотим [10ms 20ms]", got)
	}
	// Во время восстановления Running=false (проверяем через состояние до
	// успеха в отдельном тесте ниже), после — verified.
	if st := h.s.health(); !st.Running || st.Path != "verified" || st.PID != 300 {
		t.Fatalf("итог восстановления: %+v", st)
	}
}

// --- Stop во время восстановления: в ожидании backoff и в блокирующей
// пересборке; выхода горутины и процессов без зависаний ---

func TestExternalStopDuringRecoveryBackoff(t *testing.T) {
	h := newRecoveryHarness(t, 100, true, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		return nil, errors.New("сеть недоступна")
	})
	// Настоящее ожидание (без инъекции сна), но маленькая задержка: Stop
	// должен прервать его, а не ждать.
	h.s.sleep = nil
	h.s.retryDelays = []time.Duration{time.Hour}
	h.box.set("net-offline")
	h.events <- struct{}{}
	waitFor(t, "первая неудачная попытка", 2*time.Second, func() bool { return h.attemptCount() >= 1 })
	time.Sleep(30 * time.Millisecond) // вход в ожидание backoff
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.s.stop(ctx); err != nil {
		t.Fatalf("stop во время backoff: %v", err)
	}
	if d := time.Since(started); d > time.Second {
		t.Fatalf("stop ждал %v (ожидание backoff не прервано)", d)
	}
	if n := h.attemptCount(); n != 1 {
		t.Fatalf("после Stop попытки продолжились: %d", n)
	}
	if h.s.health().Running || h.s.currentRun() != nil {
		t.Fatal("сессия осталась активной после Stop")
	}
	if h.initial.child.Alive() {
		t.Fatal("старый процесс жив после Stop во время восстановления")
	}
}

func TestExternalStopDuringRecoveryRebuild(t *testing.T) {
	entered := make(chan struct{}, 1)
	h := newRecoveryHarness(t, 100, true, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	h.box.set("net-B")
	h.events <- struct{}{}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("пересборка не началась")
	}
	// Во время восстановления Running=false, путь не подтверждён.
	if st := h.s.health(); st.Running || st.Path == "verified" {
		t.Fatalf("Running до подтверждения пути: %+v", st)
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.s.stop(ctx); err != nil {
		t.Fatalf("stop во время пересборки: %v", err)
	}
	if d := time.Since(started); d > time.Second {
		t.Fatalf("stop ждал %v (пересборка не отменена)", d)
	}
	select {
	case <-h.s.finished:
	default:
		t.Fatal("watch goroutine не завершилась")
	}
	if h.s.currentRun() != nil || h.s.health().Running {
		t.Fatal("активный run после Stop")
	}
	// Повторный Stop идемпотентен и не висит.
	if err := h.s.stop(context.Background()); err != nil {
		t.Fatalf("повторный Stop: %v", err)
	}
	if n := h.attemptCount(); n != 1 {
		t.Fatalf("попытки после Stop: %d", n)
	}
}

// --- сон и пробуждение: симуляция инъекцией времени/событий (реальный сон
// на этой машине недоступен — см. docs/progress/tun-readiness.md §5) ---

func TestExternalWakeSimulated(t *testing.T) {
	newWakeHarness := func(t *testing.T, probeOK *atomic.Bool, probes *atomic.Int32, rebuild func(context.Context) (*externalRun, error)) (*externalSession, *fakeRun, chan struct{}, func(time.Duration)) {
		t.Helper()
		var mu sync.Mutex
		cur := time.Unix(1000, 0)
		nowFn := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return cur
		}
		advance := func(d time.Duration) {
			mu.Lock()
			cur = cur.Add(d)
			mu.Unlock()
		}
		box := &netKeyBox{k: "net-A"}
		events := make(chan struct{}, 8)
		initial, fr := newFakeExternalRun(100, false)
		initial.path = newPathMonitor(func(ctx context.Context) error {
			probes.Add(1)
			if probeOK.Load() {
				return nil
			}
			return errors.New("путь недоступен после сна")
		}, nil, nil, time.Hour)
		ctx, cancel := context.WithCancel(context.Background())
		s := &externalSession{
			run: initial,
			state: daemon.ExecutorStatus{
				Generation: 3, Running: true, Path: "verified", PathMeasuredAt: time.Now(),
				Engine: "sing-box", PID: 100, ListenAddr: "127.0.0.1:1",
			},
			finished:    make(chan struct{}),
			watchCtx:    ctx,
			watchCancel: cancel,
			netKey:      func(context.Context) string { return box.get() },
			netEvents:   events,
			netPoll:     time.Hour,
			netDebounce: 5 * time.Millisecond,
			retryDelays: []time.Duration{10 * time.Millisecond},
			now:         nowFn,
			wakeGap:     45 * time.Second,
			rebuild:     rebuild,
		}
		s.sleep = func(context.Context, time.Duration) bool { return true }
		go func() {
			defer close(s.finished)
			s.watch(false, func(string, time.Duration) {})
		}()
		// Дожидаемся начальной фиксации ключа сети.
		deadline := time.Now().Add(2 * time.Second)
		for {
			s.mu.Lock()
			k := s.lastNetKey
			s.mu.Unlock()
			if k == "net-A" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("нет начального ключа")
			}
			time.Sleep(time.Millisecond)
		}
		t.Cleanup(func() {
			c, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel2()
			_ = s.stop(c)
		})
		return s, fr, events, advance
	}

	t.Run("wake_path_dead_rebuilds", func(t *testing.T) {
		var probeOK atomic.Bool
		probeOK.Store(true)
		var probes atomic.Int32
		var attempts atomic.Int32
		s, initial, events, advance := newWakeHarness(t, &probeOK, &probes, func(ctx context.Context) (*externalRun, error) {
			attempts.Add(1)
			run, _ := newFakeExternalRun(500, false)
			return run, nil
		})
		probeOK.Store(false) // после сна путь мёртв
		// Инъекция сна: скачок времени на 10 минут + уведомление ОС.
		advance(10 * time.Minute)
		events <- struct{}{}
		waitFor(t, "пробуждение: пересборка после мёртвого пути", 2*time.Second, func() bool {
			st := s.health()
			return st.Running && st.PID == 500 && st.Path == "verified"
		})
		if attempts.Load() != 1 {
			t.Fatalf("пересборок после пробуждения = %d, хотим 1", attempts.Load())
		}
		if initial.child.Alive() {
			t.Fatal("прежний процесс не остановлен после пробуждения")
		}
		if s.netGen.Load() != 1 {
			t.Fatalf("поколений сети = %d, хотим 1", s.netGen.Load())
		}
		if s.health().Generation != 3 {
			t.Fatalf("поколение сессии потеряно: %+v", s.health())
		}
	})

	t.Run("wake_path_alive_keeps_running_without_rebuild", func(t *testing.T) {
		var probeOK atomic.Bool
		probeOK.Store(true)
		var probes atomic.Int32
		var attempts atomic.Int32
		s, _, events, advance := newWakeHarness(t, &probeOK, &probes, func(ctx context.Context) (*externalRun, error) {
			attempts.Add(1)
			run, _ := newFakeExternalRun(600, false)
			return run, nil
		})
		advance(10 * time.Minute)
		events <- struct{}{}
		waitFor(t, "пробуждение: повторная проба пути", 2*time.Second, func() bool { return probes.Load() >= 1 })
		waitFor(t, "пробуждение: Running восстановлен", 2*time.Second, func() bool {
			st := s.health()
			return st.Running && st.Path == "verified" && st.Reason == ""
		})
		if attempts.Load() != 0 || s.netGen.Load() != 0 || s.health().PID != 100 {
			t.Fatalf("пересборка не требовалась: attempts=%d gen=%d state=%+v", attempts.Load(), s.netGen.Load(), s.health())
		}
	})
}

// TestExternalWatchCancelOnChildDone — при падении движка наблюдатель
// выходит по <-childDoneC и обязан отменить watchCtx (подписки ОС
// src.Watch не должны жить до Stop).
func TestExternalWatchCancelOnChildDone(t *testing.T) {
	h := newRecoveryHarness(t, 100, false, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		return nil, errors.New("не вызывается")
	})
	_ = h.initial.child.Stop() // имитация падения процесса движка
	select {
	case <-h.s.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("наблюдатель не завершился после выхода процесса")
	}
	if h.s.watchCtx.Err() == nil {
		t.Fatal("watchCtx не отменён при выходе наблюдателя по childDone")
	}
	if st := h.s.health(); st.Running || st.Path != "unavailable" {
		t.Fatalf("состояние после падения движка: %+v", st)
	}
}

// --- закрытый канал событий ОС (API недоступен) не должен крутить watch ---

func TestExternalClosedEventChannelNoSpin(t *testing.T) {
	t.Run("closed_without_events_no_reviews", func(t *testing.T) {
		h := newRecoveryHarnessPoll(t, 100, true, time.Hour, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
			run, _ := newFakeExternalRun(200, true)
			return run, nil
		})
		// Источник событий закрыл канал сразу (iphlpapi недоступен).
		close(h.events)
		time.Sleep(200 * time.Millisecond)
		// Начальный съём ключа — один; резервный опрос раз в час. До фикса
		// закрытый канал крутил select и пересматривал сеть каждые ~max
		// (2×15 мс), счётчик рос бы до десятков.
		if n := h.keyReads.Load(); n != 1 {
			t.Fatalf("закрытый канал событий вызвал пересмотры: чтений ключа %d, хотим 1", n)
		}
		if st := h.s.health(); !st.Running || st.Path != "verified" {
			t.Fatalf("состояние сессии испорчено закрытым каналом: %+v", st)
		}
		// ctx.Done по-прежнему останавливает наблюдатель без зависаний.
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := h.s.stop(ctx); err != nil {
			t.Fatalf("stop: %v", err)
		}
		if d := time.Since(started); d > time.Second {
			t.Fatalf("stop после закрытого канала ждал %v", d)
		}
		if h.initial.child.Alive() || h.s.currentRun() != nil {
			t.Fatal("после Stop остался активный run")
		}
	})

	t.Run("closed_channel_poll_still_detects_change", func(t *testing.T) {
		h := newRecoveryHarnessPoll(t, 100, false, 20*time.Millisecond, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
			run, _ := newFakeExternalRun(400, false)
			return run, nil
		})
		close(h.events)
		h.box.set("net-B")
		waitFor(t, "poll после закрытого канала", 2*time.Second, func() bool {
			st := h.s.health()
			return h.s.netGen.Load() >= 1 && st.Running && st.PID == 400 && st.Path == "verified"
		})
		// Исчезновение/возврат сети через poll.
		h.box.set("net-offline")
		waitFor(t, "poll: offline после закрытого канала", 2*time.Second, func() bool {
			return h.s.netGen.Load() >= 2
		})
		h.box.set("net-A")
		waitFor(t, "poll: возврат после закрытого канала", 2*time.Second, func() bool {
			return h.s.netGen.Load() >= 3
		})
	})
}

// --- исчезновение и возврат сети через polling (без событий) ---

func TestExternalNetworkChangeViaFallbackPoll(t *testing.T) {
	// Событий ОС нет (events не шлём) — срабатывает редкий резервный опрос
	// (в тесте период уменьшен до 20 мс).
	h := newRecoveryHarnessPoll(t, 100, false, 20*time.Millisecond, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		run, _ := newFakeExternalRun(400, false)
		return run, nil
	})
	// Сеть исчезла: offline-ключ.
	h.box.set("net-offline")
	waitFor(t, "poll: смена после исчезновения сети", 2*time.Second, func() bool {
		return h.s.netGen.Load() >= 1
	})
	// Возврат сети — следующая смена и следующее поколение.
	h.box.set("net-A")
	waitFor(t, "poll: смена после возврата сети", 2*time.Second, func() bool {
		return h.s.netGen.Load() >= 2
	})
	if n := h.attemptCount(); n < 2 {
		t.Fatalf("пересборок = %d, хотим >= 2", n)
	}
}
