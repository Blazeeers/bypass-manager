package daemon

// TestRecheckStop — C01/ADR-022: гонка между проверкой отмены и публикацией
// running. Stop принимается, пока Start принимает решение о публикации:
// после принятой отмены позднего running нет; если Start уже необратимо
// зафиксировал результат, Stop не объявляется принятым до согласованной
// границы. Все ожидания ограничены тайм-аутом.

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// TestRecheckStopCancelBeforeFinalize — отмена принята до решения о
// фиксации: Start не публикует running (отказ WORKER_START_CANCELLED),
// Stop завершает сеанс, конечное состояние stopped.
func TestRecheckStopCancelBeforeFinalize(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	checkCancelBeforeFinalize(t, s)
}
func checkCancelBeforeFinalize(t *testing.T, s *Server) {
	rev := seedValidProfile(t, s)
	startCh := make(chan dispatchResult, 1)
	stopCh := make(chan dispatchResult, 1)
	// Актуальная ревизия на момент барьера — после записи starting.
	curRev := rev + 1
	s.runningBarrier = func(ctx context.Context, phase string) {
		if phase != "pre-claim" {
			return
		}
		var once sync.Once
		once.Do(func() {
			go func() {
				out, e := s.dispatch("connection.stop", map[string]any{
					"operation_id":        "recheck-stop-a",
					"expected_config_rev": json.Number(fmtRev(curRev)),
				})
				stopCh <- dispatchResult{out, e}
			}()
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Error("отмена Stop не пришла до барьера")
			}
		})
	}
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "recheck-start-a",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	res := awaitDispatch(t, startCh, "старт")
	if res.err == nil {
		t.Fatalf("старт опубликовал running после принятой отмены: %v", res.out)
	}
	if code := failureData(res.err)["reason_code"]; code != ReasonWorkerStartCancelled {
		t.Errorf("старт = %v, хотим WORKER_START_CANCELLED", code)
	}
	stopRes := awaitDispatch(t, stopCh, "stop")
	if stopRes.err != nil {
		t.Fatalf("stop: %v", stopRes.err)
	}
	if stopRes.out["status"] != SessionStopped {
		t.Errorf("stop = %v, хотим stopped", stopRes.out)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != SessionStopped {
		t.Errorf("конечное состояние = %v, хотим stopped", conn)
	}
}

// TestRecheckStopFinalizeClaimed — Start уже захватил право фиксации:
// Stop не объявляется принятым (STALE_REVISION на границе), running
// остаётся до отдельного Stop с актуальной ревизией.
func TestRecheckStopFinalizeClaimed(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	checkFinalizeClaimed(t, s)
}
func checkFinalizeClaimed(t *testing.T, s *Server) {
	rev := seedValidProfile(t, s)
	startCh := make(chan dispatchResult, 1)
	stopCh := make(chan dispatchResult, 1)
	curRev := rev + 1
	s.runningBarrier = func(ctx context.Context, phase string) {
		if phase != "post-claim" {
			return
		}
		var once sync.Once
		once.Do(func() {
			go func() {
				out, e := s.dispatch("connection.stop", map[string]any{
					"operation_id":        "recheck-stop-b",
					"expected_config_rev": json.Number(fmtRev(curRev)),
				})
				stopCh <- dispatchResult{out, e}
			}()
		})
	}
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "recheck-start-b",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	res := awaitDispatch(t, startCh, "старт")
	if res.err != nil {
		t.Fatalf("старт при захваченном праве фиксации = %v", res.err)
	}
	if res.out["status"] != SessionRunning {
		t.Fatalf("старт = %v, хотим running", res.out)
	}
	stopRes := awaitDispatch(t, stopCh, "stop")
	if stopRes.err == nil || stopRes.err.Kind != protocol.KindStaleRevision {
		t.Fatalf("stop при фиксации Start = %v, хотим STALE_REVISION (до согласованной границы)", stopRes.err)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != SessionRunning {
		t.Fatalf("состояние после границы = %v, хотим running", conn)
	}
	// Stop с актуальной ревизии после границы завершает сеанс.
	newRev := intFromValue(snap["revision"])
	out, e := s.dispatch("connection.stop", map[string]any{
		"operation_id":        "recheck-stop-b2",
		"expected_config_rev": json.Number(fmtRev(newRev)),
	})
	if e != nil {
		t.Fatalf("stop после границы: %v", e)
	}
	if out["status"] != SessionStopped {
		t.Errorf("stop после границы = %v, хотим stopped", out)
	}
}

// TestRecheckStopRestart — то же окно в restart: отмена до фиксации
// отменяет перезапуск, Stop с дрейфом ревизии завершает сеанс.
func TestRecheckStopRestart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	checkRestart(t, s)
}
func checkRestart(t *testing.T, s *Server) {
	rev := seedValidProfile(t, s)
	// Перезапуск из stopped: starting -> ... -> running.
	startCh := make(chan dispatchResult, 1)
	stopCh := make(chan dispatchResult, 1)
	curRev := rev + 1
	s.runningBarrier = func(ctx context.Context, phase string) {
		if phase != "pre-claim" {
			return
		}
		var once sync.Once
		once.Do(func() {
			go func() {
				out, e := s.dispatch("connection.stop", map[string]any{
					"operation_id":        "recheck-stop-r",
					"expected_config_rev": json.Number(fmtRev(curRev)),
				})
				stopCh <- dispatchResult{out, e}
			}()
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
				t.Error("отмена Stop не пришла до барьера")
			}
		})
	}
	go func() {
		out, e := s.dispatch("connection.restart", map[string]any{
			"operation_id":        "recheck-restart-r",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	res := awaitDispatch(t, startCh, "restart")
	if res.err == nil {
		t.Fatalf("restart опубликовал running после принятой отмены: %v", res.out)
	}
	if code := failureData(res.err)["reason_code"]; code != ReasonWorkerStartCancelled {
		t.Errorf("restart = %v, хотим WORKER_START_CANCELLED", code)
	}
	stopRes := awaitDispatch(t, stopCh, "stop")
	if stopRes.err != nil {
		t.Fatalf("stop: %v", stopRes.err)
	}
	if stopRes.out["status"] != SessionStopped {
		t.Errorf("stop = %v, хотим stopped", stopRes.out)
	}
}

// Exercise the same barriers independently of the transport. Keep all three
// daemon startup tests above as end-to-end gates.
func TestDispatchStopRace(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(*testing.T, *Server)
	}{
		{"cancel", checkCancelBeforeFinalize}, {"claimed", checkFinalizeClaimed}, {"restart", checkRestart},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s.SetWorkerSpawn(func(context.Context) (supervisor.Handle, error) { return readySpawn(0) })
			if err := s.startSupervisor(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Stop)
			deadline := time.Now().Add(2 * time.Second)
			for !s.supervisorReady() {
				if time.Now().After(deadline) {
					t.Fatal("worker timeout")
				}
				time.Sleep(time.Millisecond)
			}
			c.check(t, s)
		})
	}
}
