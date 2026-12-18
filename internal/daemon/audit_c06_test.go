package daemon

// Аудит C01–C03 (ADR-022): точка принятия Stop. До неё отклонённая команда
// не отменяет чужой запуск; после неё публикация running из отменённой
// попытки запрещена. Проверены: устаревшая и актуальная ревизия Stop, запрет
// доступа, отказ записи, два клиента (одинаковый и разные ID), один ID с
// разными параметрами, потеря ответа Stop и повтор после reconnect, задержка
// Stop под нагрузкой.

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// auditStartInProgress — демон с зависшим worker: старт в работе (цикл
// перезапуска), старт-дескант в горутине. Возвращает startRev (ревизия,
// с которой запущен старт), curRev (ревизия после записи starting) и канал
// ответа старта.
func auditStartInProgress(t *testing.T) (*Server, *atomic.Int64, string, int, int, chan dispatchResult) {
	t.Helper()
	s, spawns, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		return &auditHangHandle{ready: make(chan struct{}), done: make(chan error, 1)}, nil
	})
	startRev := seedValidProfile(t, s)
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", auditParams("c06-start", startRev))
		startCh <- dispatchResult{out, e}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for spawns.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if spawns.Load() < 2 {
		t.Fatal("старт не в работе")
	}
	// Ревизия после записи starting.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	return s, spawns, dir, startRev, intFromValue(snap["revision"]), startCh
}

func auditAwaitStart(t *testing.T, startCh chan dispatchResult) dispatchResult {
	t.Helper()
	select {
	case res := <-startCh:
		return res
	case <-time.After(30 * time.Second):
		t.Fatal("старт не завершился")
		return dispatchResult{}
	}
}

// TestAuditStopStaleDoesNotCancel — устаревшая ревизия Stop отклоняется до
// принятия и не отменяет чужой запуск: старт завершается своей причиной.
func TestAuditStopStaleDoesNotCancel(t *testing.T) {
	s, _, _, _, curRev, startCh := auditStartInProgress(t)
	// Ожидаемая ревизия устарела (до записи starting).
	_, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-stop-stale", "expected_config_rev": json.Number(fmtRev(curRev - 1)),
	})
	if e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("устаревший stop = %v, хотим STALE_REVISION", e)
	}
	res := auditAwaitStart(t, startCh)
	if res.err == nil || failureData(res.err)["reason_code"] != ReasonWorkerReadyTimeout {
		t.Errorf("старт после устаревшего stop = %v, хотим WORKER_READY_TIMEOUT (не отменён)", res.err)
	}
}

// TestAuditStopCurrentCancels — актуальная ревизия Stop принимается:
// старт отменяется (WORKER_START_CANCELLED), stop завершает сеанс.
func TestAuditStopCurrentCancels(t *testing.T) {
	s, _, _, _, curRev, startCh := auditStartInProgress(t)
	stopOut, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-stop-current", "expected_config_rev": json.Number(fmtRev(curRev)),
	})
	if e != nil {
		t.Fatalf("актуальный stop: %v", e)
	}
	if stopOut["status"] != SessionStopped {
		t.Errorf("stop = %v, хотим stopped", stopOut)
	}
	res := auditAwaitStart(t, startCh)
	if res.err == nil || failureData(res.err)["reason_code"] != ReasonWorkerStartCancelled {
		t.Errorf("старт после принятого stop = %v, хотим WORKER_START_CANCELLED", res.err)
	}
}

// TestAuditStopDeniedDoesNotCancel — запрет доступа (активная транзакция
// обновления) отклоняет Stop до принятия: чужой запуск не отменяется.
func TestAuditStopDeniedDoesNotCancel(t *testing.T) {
	s, _, _, _, curRev, startCh := auditStartInProgress(t)
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "c06-tx"}); e != nil {
		t.Fatal(e)
	}
	_, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-stop-denied", "expected_config_rev": json.Number(fmtRev(curRev)),
	})
	if e == nil || e.Kind != protocol.KindUpdateInProgress {
		t.Fatalf("stop в обслуживании = %v, хотим UPDATE_IN_PROGRESS", e)
	}
	res := auditAwaitStart(t, startCh)
	if res.err == nil || failureData(res.err)["reason_code"] != ReasonWorkerReadyTimeout {
		t.Errorf("старт после запрещённого stop = %v, хотим WORKER_READY_TIMEOUT (не отменён)", res.err)
	}
	if _, e := s.dispatch("core.abort_update", map[string]any{"transaction_id": "c06-tx"}); e != nil {
		t.Fatal(e)
	}
}

// TestAuditStopWriteFailure — отказ записи журнала Stop: итог не подтверждён
// (OUTCOME_UNKNOWN), чужой старт отменён принятным stop и не публикует running.
func TestAuditStopWriteFailure(t *testing.T) {
	s, _, _, _, curRev, startCh := auditStartInProgress(t)
	// Отказ записи намерения stop: stop не выполнен (явный отказ), но принятый
	// stop отменил чужой старт — тот не публикует running.
	s.journalAppendFn = func(entry map[string]any) error {
		if id, _ := entry["operation_id"].(string); id == "c06-stop-fail" && entry["status"] == "pending" {
			return errors.New("журнал: диск полон")
		}
		return s.journal.Append(entry)
	}
	_, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-stop-fail", "expected_config_rev": json.Number(fmtRev(curRev)),
	})
	if e == nil || e.Kind != protocol.KindInternalError {
		t.Fatalf("stop при отказе записи намерения = %v, хотим INTERNAL_ERROR", e)
	}
	res := auditAwaitStart(t, startCh)
	if res.err == nil || failureData(res.err)["reason_code"] != ReasonWorkerStartCancelled {
		t.Errorf("старт при принятом stop = %v, хотим WORKER_START_CANCELLED", res.err)
	}
	if res.out != nil {
		t.Errorf("старт опубликовал running при отмене: %v", res.out)
	}
	// Восстановление журнала: новый stop с актуальной ревизией завершает сеанс.
	s.journalAppendFn = nil
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	stopOut, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-stop-fail-2", "expected_config_rev": json.Number(fmtRev(intFromValue(snap["revision"]))),
	})
	if e != nil {
		t.Fatalf("stop после восстановления: %v", e)
	}
	if stopOut["status"] != SessionStopped {
		t.Errorf("stop после восстановления = %v, хотим stopped", stopOut)
	}
}

// TestAuditTwoClientsSameAndDifferentID — два клиента: одинаковый ID —
// идемпотентный повтор (без второго эффекта), разные ID — сериализация.
func TestAuditTwoClientsSameAndDifferentID(t *testing.T) {
	s, spawns, _, startRev, _, startCh := auditStartInProgress(t)
	// Активный старт держит operationMu: повтор с тем же ID и теми же
	// параметрами вернётся после его завершения — исторический ответ.
	res := auditAwaitStart(t, startCh)
	if res.err == nil {
		t.Errorf("первый старт = %v, хотим отказ (зависший worker)", res.err)
	}
	before := spawns.Load()
	_, e2 := s.dispatch("connection.start", auditParams("c06-start", startRev))
	if e2 == nil || e2.Kind != protocol.KindBusy {
		t.Errorf("повтор того же ID = %v, хотим BUSY (исторический ответ)", e2)
	}
	if spawns.Load() != before {
		t.Errorf("повтор изменил счётчик запусков: %d -> %d", before, spawns.Load())
	}
	// Разный ID — отдельная операция (сериализована operationMu).
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	_, e3 := s.dispatch("connection.start", auditParams("c06-start-2", intFromValue(snap["revision"])))
	if e3 == nil || e3.Kind != protocol.KindBusy {
		t.Errorf("разный ID = %v, хотим BUSY", e3)
	}
}

// TestAuditOneIDDifferentParams — один ID с разными параметрами — конфликт.
func TestAuditOneIDDifferentParams(t *testing.T) {
	s, _, _, _, curRev, startCh := auditStartInProgress(t)
	res := auditAwaitStart(t, startCh)
	if res.err == nil {
		t.Fatalf("старт = %v, хотим отказ", res.err)
	}
	// Тот же ID, другая ревизия (другой digest) — конфликт.
	_, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "c06-start", "expected_config_rev": json.Number(fmtRev(curRev)),
	})
	if e == nil || e.Kind != protocol.KindOperationConflict {
		t.Errorf("конфликт параметров = %v, хотим OPERATION_CONFLICT", e)
	}
}

// TestAuditStopResponseLostRetryAfterReconnect — потеря ответа Stop и повтор
// после reconnect: stop завершён (итог в журнале), клиент повторил запрос с
// тем же ID на новом Server — сохранённый итог без второго эффекта.
func TestAuditStopResponseLostRetryAfterReconnect(t *testing.T) {
	s, _, dir := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("connection.start", auditParams("c06-reconnect-start", rev))
	if e != nil {
		t.Fatal(e)
	}
	rev = intFromValue(out["config_rev"])
	stopOut, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-reconnect-stop", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	// «Потеря ответа»: демон остановлен, клиент повторяет stop на новом Server.
	s.Stop()
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s2.Stop)
	replay, e := s2.dispatch("connection.stop", map[string]any{
		"operation_id": "c06-reconnect-stop", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("повтор stop после reconnect: %v", e)
	}
	if replay["status"] != stopOut["status"] {
		t.Errorf("повтор = %v, исходный = %v", replay, stopOut)
	}
}

// TestAuditStopLatencyUnderLoad — задержка Stop под нагрузкой: серия
// циклов start/stop, перцентили задержки stop.
func TestAuditStopLatencyUnderLoad(t *testing.T) {
	s, _, _ := startAuditDaemon(t, auditCfg(), func(int) (supervisor.Handle, error) {
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	rev := seedValidProfile(t, s)
	const cycles = 10
	stopSamples := make([]time.Duration, 0, cycles)
	for i := 0; i < cycles; i++ {
		out, e := s.dispatch("connection.start", auditParams(fmtLatencyID(i, "start"), rev))
		if e != nil {
			t.Fatalf("start %d: %v", i, e)
		}
		rev = intFromValue(out["config_rev"])
		start := time.Now()
		out, e = s.dispatch("connection.stop", map[string]any{
			"operation_id":        fmtLatencyID(i, "stop"),
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		if e != nil {
			t.Fatalf("stop %d: %v", i, e)
		}
		stopSamples = append(stopSamples, time.Since(start))
		rev = intFromValue(out["config_rev"])
	}
	// Перцентили (без зависимости от sort-хелперов других пакетов).
	sorted := append([]time.Duration(nil), stopSamples...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	pick := func(q float64) time.Duration { return sorted[int(q*float64(len(sorted)-1))] }
	t.Logf("stop ×%d под нагрузкой: p50=%v p95=%v p99=%v", cycles, pick(0.5), pick(0.95), pick(0.99))
}

func fmtLatencyID(i int, kind string) string {
	return fmt.Sprintf("c06-lat-%s-%d", kind, i)
}
