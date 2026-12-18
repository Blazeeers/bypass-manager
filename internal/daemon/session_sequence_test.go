package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// TestSessionBehaviorActionsReachable — каждое действие из session.json
// достижимо через dispatch (не METHOD_NOT_FOUND и не «обработчик не
// реализован»), а состояния таблицы совпадают с константами Session*.
func TestSessionBehaviorActionsReachable(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/behavior/session.json")
	if err != nil {
		t.Fatalf("чтение session.json: %v", err)
	}
	var doc sessionBehaviorDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("разбор session.json: %v", err)
	}
	wantStates := map[string]bool{
		SessionStopped: true, SessionStarting: true, SessionRunning: true,
		SessionStopping: true, SessionDegraded: true, SessionRecovery: true,
	}
	if len(doc.States) != len(wantStates) {
		t.Errorf("states = %v, хотим %d констант Session*", doc.States, len(wantStates))
	}
	for _, st := range doc.States {
		if !wantStates[st] {
			t.Errorf("состояние %q не совпадает с константами Session*", st)
		}
	}
	for _, action := range doc.Actions {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_, e := s.dispatch(action, map[string]any{})
		if e != nil {
			if e.Kind == protocol.KindMethodNotFound {
				t.Errorf("%s: METHOD_NOT_FOUND", action)
			}
			if e.Kind == protocol.KindInternalError && strings.Contains(e.Message, "обработчик не реализован") {
				t.Errorf("%s: обработчик не реализован", action)
			}
		}
		switch action {
		case "connection.start", "connection.stop", "connection.restart", "panic.disable_all":
			if e == nil || e.Kind != protocol.KindInvalidParams {
				t.Errorf("%s с пустыми params: err=%v, хотим INVALID_PARAMS", action, e)
			}
		default:
			if e == nil {
				t.Logf("%s принял пустые params (ok=%v)", action, true)
			}
		}
	}
}

type sessionStepTrace struct {
	Seed       int
	Step       int
	Action     string
	Outcome    string
	Status     string
	Generation int
	Revision   int
}

type sessionSequenceRun struct {
	Actions []string
	Trace   []sessionStepTrace
}

// TestSessionSequenceInvariants — детерминированные последовательности
// команд с фиксированными seed. При нарушении печатается seed, шаг и префикс
// действий для воспроизведения.
func TestSessionSequenceInvariants(t *testing.T) {
	for _, seed := range []int{1, 2, 3, 42} {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			first := runSessionSequence(t, seed)
			second := runSessionSequence(t, seed)
			if len(first.Actions) != len(second.Actions) {
				t.Fatalf("seed=%d: разная длина последовательностей: %d != %d", seed, len(first.Actions), len(second.Actions))
			}
			for i := range first.Actions {
				if first.Actions[i] != second.Actions[i] {
					t.Fatalf("seed=%d step=%d: последовательность недетерминирована: %q != %q; actions[:%d]=%v",
						seed, i, first.Actions[i], second.Actions[i], i+1, first.Actions[:i+1])
				}
			}
			if len(first.Trace) != len(second.Trace) {
				t.Fatalf("seed=%d: разная длина трасс: %d != %d; actions=%v", seed, len(first.Trace), len(second.Trace), first.Actions)
			}
			for i := range first.Trace {
				if first.Trace[i] != second.Trace[i] {
					t.Fatalf("seed=%d: трасса недетерминирована на шаге %d: %+v != %+v; actions[:%d]=%v",
						seed, i, first.Trace[i], second.Trace[i], i+1, first.Actions[:i+1])
				}
			}
		})
	}
}

func runSessionSequence(t *testing.T, seed int) sessionSequenceRun {
	t.Helper()
	s, dir := startDaemonWithFakeWorker(t)
	seedValidProfile(t, s)

	foreignContent := []byte("foreign-control-resource-do-not-touch")
	foreignPath := filepath.Join(dir, "foreign-resource.bin")
	if err := os.WriteFile(foreignPath, foreignContent, 0600); err != nil {
		t.Fatal(err)
	}
	foreignInfo, err := os.Stat(foreignPath)
	if err != nil {
		t.Fatal(err)
	}
	foreignMode := foreignInfo.Mode().Perm()

	rng := rand.New(rand.NewSource(int64(seed)))
	pool := []string{
		"connection.start", "connection.stop", "connection.restart",
		"panic.disable_all", "panic.resume",
	}
	const steps = 30
	actions := make([]string, 0, steps)
	for range steps {
		actions = append(actions, pool[rng.Intn(len(pool))])
	}
	validStates := map[string]bool{
		SessionStopped: true, SessionStarting: true, SessionRunning: true,
		SessionStopping: true, SessionDegraded: true, SessionRecovery: true,
	}
	st0, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	prevRev := st0.Revision
	prevGen := connGeneration(st0)
	trace := make([]sessionStepTrace, 0, steps)
	for i, action := range actions {
		stBefore, err := s.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		opID := fmt.Sprintf("seq-%d-%d-%s", seed, i, action)
		params := map[string]any{"operation_id": opID}
		if strings.HasPrefix(action, "connection.") {
			params["expected_config_rev"] = json.Number(fmtRev(stBefore.Revision))
		}
		_, e := s.dispatch(action, params)
		outcome := "ok"
		if e != nil {
			outcome = string(e.Kind)
		}
		loaded, err := s.store.Load()
		if err != nil {
			t.Fatalf("seed=%d step=%d action=%s: чтение состояния: %v; actions[:%d]=%v",
				seed, i, action, err, i+1, actions[:i+1])
		}
		status := normalizeSessionState(connStatus(loaded))
		if !validStates[status] {
			t.Fatalf("seed=%d step=%d action=%s: недопустимое состояние %q; actions[:%d]=%v",
				seed, i, action, status, i+1, actions[:i+1])
		}
		gen := connGeneration(loaded)
		if loaded.Revision < prevRev {
			t.Fatalf("seed=%d step=%d action=%s: revision уменьшилась %d -> %d; actions[:%d]=%v",
				seed, i, action, prevRev, loaded.Revision, i+1, actions[:i+1])
		}
		if gen < prevGen {
			t.Fatalf("seed=%d step=%d action=%s: generation уменьшилась %d -> %d; actions[:%d]=%v",
				seed, i, action, prevGen, gen, i+1, actions[:i+1])
		}
		prevRev, prevGen = loaded.Revision, gen
		trace = append(trace, sessionStepTrace{
			Seed: seed, Step: i, Action: action, Outcome: outcome,
			Status: status, Generation: gen, Revision: loaded.Revision,
		})
	}

	after, err := os.ReadFile(foreignPath)
	if err != nil {
		t.Fatalf("seed=%d: чтение чужого ресурса: %v", seed, err)
	}
	if string(after) != string(foreignContent) {
		t.Fatalf("seed=%d: чужой ресурс изменён", seed)
	}
	afterInfo, err := os.Stat(foreignPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != foreignMode {
		t.Fatalf("seed=%d: права чужого ресурса изменены %o -> %o", seed, foreignMode, afterInfo.Mode().Perm())
	}
	return sessionSequenceRun{Actions: actions, Trace: trace}
}

// TestSessionRepeatDoesNotDuplicateEffect — повтор operation_id возвращает
// сохранённый ответ и не повторяет запуск/остановку worker или исполнителя.
func TestSessionRepeatDoesNotDuplicateEffect(t *testing.T) {
	t.Run("start_and_stop_with_executor", func(t *testing.T) {
		s, _ := startDaemonWithFakeWorker(t)
		ex := &fakeExecutor{}
		s.SetSessionExecutor(ex)
		rev := seedEndpointProfile(t, s)
		startParams := map[string]any{
			"operation_id":        "repeat-start",
			"expected_config_rev": json.Number(fmtRev(rev)),
		}
		start, e := s.dispatch("connection.start", startParams)
		if e != nil {
			t.Fatal(e)
		}
		ex.mu.Lock()
		starts := len(ex.starts)
		ex.mu.Unlock()
		if starts != 1 {
			t.Fatalf("starts после start = %d, хотим 1", starts)
		}
		repeat, e := s.dispatch("connection.start", startParams)
		if e != nil || repeat["status"] != start["status"] || repeat["already"] == true {
			t.Fatalf("повтор start = %v %v", repeat, e)
		}
		ex.mu.Lock()
		if len(ex.starts) != starts {
			t.Errorf("повтор start запустил исполнитель: %d -> %d", starts, len(ex.starts))
		}
		ex.mu.Unlock()

		stopParams := map[string]any{
			"operation_id":        "repeat-stop",
			"expected_config_rev": json.Number(fmtRev(revOf(t, start))),
		}
		stop, e := s.dispatch("connection.stop", stopParams)
		if e != nil || stop["status"] != SessionStopped {
			t.Fatalf("stop = %v %v", stop, e)
		}
		ex.mu.Lock()
		stops := ex.stops
		ex.mu.Unlock()
		if stops != 1 {
			t.Fatalf("stops после stop = %d, хотим 1", stops)
		}
		repeatStop, e := s.dispatch("connection.stop", stopParams)
		if e != nil || repeatStop["status"] != SessionStopped {
			t.Fatalf("повтор stop = %v %v", repeatStop, e)
		}
		ex.mu.Lock()
		if ex.stops != stops {
			t.Errorf("повтор stop остановил исполнитель повторно: %d -> %d", stops, ex.stops)
		}
		ex.mu.Unlock()
	})

	t.Run("failed_command_repeat", func(t *testing.T) {
		s, _ := startDaemonWithFakeWorker(t)
		rev := seedValidProfile(t, s)
		calls := 0
		s.restartWorkerFn = func(context.Context) error {
			calls++
			return errors.New("worker restart failed")
		}
		params := map[string]any{
			"operation_id":        "repeat-failed",
			"expected_config_rev": json.Number(fmtRev(rev)),
		}
		if _, e := s.dispatch("connection.start", params); e == nil || e.Kind != protocol.KindBusy {
			t.Fatalf("первый отказ = %v, хотим BUSY", e)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, хотим 1", calls)
		}
		before, err := s.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if _, e := s.dispatch("connection.start", params); e == nil || e.Kind != protocol.KindBusy {
			t.Fatalf("повтор отказа = %v, хотим BUSY", e)
		}
		after, err := s.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("повтор вызвал worker: calls=%d", calls)
		}
		if after.Revision != before.Revision || connGeneration(after) != connGeneration(before) {
			t.Errorf("повтор отказа изменил состояние: rev %d->%d gen %d->%d",
				before.Revision, after.Revision, connGeneration(before), connGeneration(after))
		}
	})
}

type gatedHandle struct {
	ready chan struct{}
	done  chan error
	once  sync.Once
}

func (h *gatedHandle) Ready() <-chan struct{} { return h.ready }
func (h *gatedHandle) Wait() error            { return <-h.done }
func (h *gatedHandle) Kill() error {
	h.once.Do(func() { close(h.done) })
	return nil
}

// TestLateReadyOldGenerationDoesNotConfirmNew — поздний/старый workerGen не
// подтверждает новое поколение: waitWorkerReady(minGen=3) не проходит при
// workerGen=2, пока новый Handle не закроет Ready. Supervisor при Restart
// сначала убивает старый Handle, поэтому отдельный «поздний Ready» старого
// канала невозможен; эквивалентная защита — счётчик workerGen и minGen.
func TestLateReadyOldGenerationDoesNotConfirmNew(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	thirdCh := make(chan *gatedHandle, 1)
	var count atomic.Int32
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		n := count.Add(1)
		h := &gatedHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		switch n {
		case 1, 2:
			close(h.ready)
		case 3:
			thirdCh <- h
		default:
			close(h.ready)
		}
		return h, nil
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	waitSupervisorRunning(t, s)
	rev := seedValidProfile(t, s)

	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "late-start",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil || start["status"] != SessionRunning {
		t.Fatalf("start = %v %v", start, e)
	}
	if got := s.workerGen.Load(); got != 2 {
		t.Fatalf("workerGen после start = %d, хотим 2", got)
	}

	restartCh := make(chan dispatchResult, 1)
	go func() {
		out, perr := s.dispatch("connection.restart", map[string]any{
			"operation_id":        "late-restart",
			"expected_config_rev": json.Number(fmtRev(revOf(t, start))),
		})
		restartCh <- dispatchResult{out, perr}
	}()
	var third *gatedHandle
	select {
	case third = <-thirdCh:
	case <-time.After(2 * time.Second):
		t.Fatal("третье поколение worker не заспавнено")
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := normalizeSessionState(connStatus(st)); got != SessionStarting {
		t.Fatalf("во время ожидания Ready состояние = %q, хотим starting", got)
	}
	if got := connGeneration(st); got != 2 {
		t.Fatalf("generation сеанса = %d, хотим 2", got)
	}
	if got := s.workerGen.Load(); got != 2 {
		t.Fatalf("workerGen = %d, хотим 2 (старое поколение)", got)
	}
	ready, code := s.waitWorkerReady(context.Background(), 3, 30*time.Millisecond)
	if ready || code != ReasonWorkerReadyTimeout {
		t.Fatalf("waitWorkerReady(minGen=3) при workerGen=2 = %v/%s, хотим false/%s", ready, code, ReasonWorkerReadyTimeout)
	}
	select {
	case res := <-restartCh:
		t.Fatalf("restart завершился без Ready нового поколения: %v %v", res.out, res.err)
	default:
	}
	close(third.ready)
	res := awaitDispatch(t, restartCh, "connection.restart")
	if res.err != nil || res.out["status"] != SessionRunning || intFromValue(res.out["generation"]) != 2 {
		t.Fatalf("restart после Ready нового поколения = %v %v", res.out, res.err)
	}
	if got := s.workerGen.Load(); got != 3 {
		t.Errorf("workerGen после нового Ready = %d, хотим 3", got)
	}
}
