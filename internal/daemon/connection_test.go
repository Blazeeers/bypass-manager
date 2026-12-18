package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

func fmtRev(n int) string { return strconv.Itoa(n) }

// readyHandle — помощник с мгновенной готовностью (тесты надзора демона).
type readyHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *readyHandle) Ready() <-chan struct{} { return h.ready }
func (h *readyHandle) Wait() error            { return <-h.done }
func (h *readyHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

// newServerWithFakeWorker — демон в указанном каталоге с фиктивным готовым
// worker'ом (надзор running); регистрирует остановку в t.Cleanup.
func newServerWithFakeWorker(t *testing.T, dir string) *Server {
	t.Helper()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	deadline := time.Now().Add(2 * time.Second)
	for s.supervisor.State() != supervisor.StateRunning && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.supervisor.State() != supervisor.StateRunning {
		t.Fatalf("надзор = %s, хотим running", s.supervisor.State())
	}
	return s
}

// startDaemonWithFakeWorker — демон с фиктивным готовым worker'ом (надзор
// running) для тестов сеанса (Q4-H04/H05).
func startDaemonWithFakeWorker(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	return newServerWithFakeWorker(t, dir), dir
}

// TestConnectionLifecycle — сеанс соединения (Q4-H04): старт с готовностью
// исполнителя, двойной старт без второго сеанса, остановка, перезапуск,
// устаревшая ревизия, исполнитель не готов.
func TestConnectionLifecycle(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	// DS4-01: положительный старт требует валидного профиля.
	seedRev := seedValidProfile(t, s)

	// Старт с верной ревизией.
	out, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "conn-start-1",
		"expected_config_rev": json.Number(fmtRev(seedRev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "running" {
		t.Fatalf("статус = %v", out)
	}
	if intFromValue(out["generation"]) != 1 || out["observation"] != "supervisor_worker" {
		t.Errorf("старт: generation=%v observation=%v, хотим 1/supervisor_worker", out["generation"], out["observation"])
	}
	revAfterStart := revOf(t, out)
	// Независимое наблюдение: state.get подтверждает состояние сеанса.
	snap, perr := s.dispatch("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "running" || intFromValue(conn["generation"]) != 1 || conn["observation"] != "supervisor_worker" {
		t.Errorf("state.get connection = %v", conn)
	}

	// Двойной старт (тот же ключ): повтор, второй сеанс не создан.
	out2, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "conn-start-1",
		"expected_config_rev": json.Number(fmtRev(seedRev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out2["status"] != "running" {
		t.Errorf("повтор старта: %v", out2)
	}

	// Старт иным ключом при запущенном сеансе: already, без второго сеанса.
	out3, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "conn-start-2",
		"expected_config_rev": json.Number(fmtRev(revAfterStart)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out3["already"] != true || out3["status"] != "running" {
		t.Errorf("двойной старт: %v", out3)
	}

	// Перезапуск из running: running -> starting -> running, новое поколение
	// worker'а (регрессия: переход running -> starting должен быть разрешён).
	outRestartRunning, e := s.dispatch("connection.restart", map[string]any{
		"operation_id":        "conn-restart-running",
		"expected_config_rev": json.Number(fmtRev(revAfterStart)),
	})
	if e != nil {
		t.Fatalf("перезапуск из running: %v", e)
	}
	if outRestartRunning["status"] != "running" || intFromValue(outRestartRunning["generation"]) != 2 {
		t.Fatalf("перезапуск из running: %v", outRestartRunning)
	}
	revAfterStart = revOf(t, outRestartRunning)

	// Устаревшая ревизия.
	if _, e := s.dispatch("connection.stop", map[string]any{
		"operation_id":        "conn-stop-1",
		"expected_config_rev": json.Number("0"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("ожидался STALE_REVISION: %v", e)
	}

	// Остановка.
	out, e = s.dispatch("connection.stop", map[string]any{
		"operation_id":        "conn-stop-2",
		"expected_config_rev": json.Number(fmtRev(revAfterStart)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "stopped" {
		t.Fatalf("статус = %v", out)
	}

	// Перезапуск.
	out, e = s.dispatch("connection.restart", map[string]any{
		"operation_id":        "conn-restart-1",
		"expected_config_rev": json.Number(fmtRev(revOf(t, out))),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "running" {
		t.Fatalf("перезапуск: %v", out)
	}
	if intFromValue(out["generation"]) != 3 {
		t.Errorf("перезапуск: generation=%v, хотим 3", out["generation"])
	}
	if !s.supervisorReady() {
		t.Fatal("restart returned before worker ready")
	}
}

// TestConnectionStartExecutorNotReady — исполнитель не готов: BUSY
// (готовность фактическая, Q4-H04).
func TestConnectionStartExecutorNotReady(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "conn-busy",
		"expected_config_rev": json.Number("0"),
	}); e == nil || e.Kind != protocol.KindBusy {
		t.Errorf("ожидался BUSY: %v", e)
	}
}

func failureData(e *protocol.Error) map[string]any {
	if e == nil {
		return nil
	}
	data, _ := e.Data.(map[string]any)
	return data
}

func assertNoSecret(t *testing.T, secret string, errs ...*protocol.Error) {
	t.Helper()
	for _, e := range errs {
		if e == nil {
			continue
		}
		if strings.Contains(e.Message, secret) {
			t.Errorf("секрет в тексте ошибки: %q", e.Message)
		}
		raw, _ := json.Marshal(e.Data)
		if strings.Contains(string(raw), secret) {
			t.Errorf("секрет в error.data: %s", raw)
		}
	}
}

// TestStartFailureReason — причины отказа connection.start различаются
// стабильными кодами, сохраняются в журнале и возвращаются при повторе;
// сырой текст ошибки рестарта не попадает в ответ и журнал.
func TestStartFailureReason(t *testing.T) {
	const secret = "SEC" + "RET-TEST-TOKEN-restart-failure"
	cases := []struct {
		name       string
		reasonCode string
		setup      func(s *Server, calls *int)
	}{
		{
			name:       "restart_failed",
			reasonCode: ReasonWorkerRestartFailed,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error {
					(*calls)++
					return errors.New("worker spawn failed: " + secret)
				}
			},
		},
		{
			name:       "ready_timeout",
			reasonCode: ReasonWorkerReadyTimeout,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error { (*calls)++; return nil }
				s.waitWorkerFn = func(context.Context, int64, time.Duration) (bool, string) {
					return false, ReasonWorkerReadyTimeout
				}
			},
		},
		{
			name:       "cancelled",
			reasonCode: ReasonWorkerStartCancelled,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error { (*calls)++; return nil }
				s.waitWorkerFn = func(context.Context, int64, time.Duration) (bool, string) {
					return false, ReasonWorkerStartCancelled
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := startDaemonWithFakeWorker(t)
			rev := seedValidProfile(t, s)
			calls := 0
			tc.setup(s, &calls)
			params := map[string]any{
				"operation_id":        "start-fail-" + tc.name,
				"expected_config_rev": json.Number(fmtRev(rev)),
			}
			out, e := s.dispatch("connection.start", params)
			if out != nil || e == nil || e.Kind != protocol.KindBusy {
				t.Fatalf("старт: out=%v err=%v, хотим BUSY", out, e)
			}
			if got := failureData(e)["reason_code"]; got != tc.reasonCode {
				t.Fatalf("reason_code = %v, хотим %s", got, tc.reasonCode)
			}
			assertNoSecret(t, secret, e)
			if calls != 1 {
				t.Fatalf("вызовов запуска worker = %d, хотим 1", calls)
			}
			snap, perr := s.dispatch("state.get", nil)
			if perr != nil {
				t.Fatal(perr)
			}
			data, _ := snap["data"].(map[string]any)
			conn, _ := data["connection"].(map[string]any)
			if conn["status"] != SessionDegraded {
				t.Errorf("состояние сеанса = %v, хотим degraded", conn["status"])
			}
			rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
			if perr != nil {
				t.Fatal(perr)
			}
			if rec["status"] != "failed" {
				t.Fatalf("operations.get status = %v, хотим failed", rec["status"])
			}
			result, _ := rec["result"].(map[string]any)
			if result["reason_code"] != tc.reasonCode {
				t.Errorf("journal reason_code = %v, хотим %s", result["reason_code"], tc.reasonCode)
			}
			rawRec, _ := json.Marshal(rec)
			if strings.Contains(string(rawRec), secret) {
				t.Errorf("секрет в operations.get: %s", rawRec)
			}
			// Повтор того же operation_id: тот же безопасный код, без запуска.
			_, e2 := s.dispatch("connection.start", params)
			if e2 == nil || e2.Kind != protocol.KindBusy {
				t.Fatalf("повтор = %v, хотим BUSY", e2)
			}
			if got := failureData(e2)["reason_code"]; got != tc.reasonCode {
				t.Errorf("повтор reason_code = %v, хотим %s", got, tc.reasonCode)
			}
			assertNoSecret(t, secret, e2)
			if calls != 1 {
				t.Fatalf("повтор вызвал запуск worker: calls=%d", calls)
			}
			// Повтор после открытия сохранённого журнала новым экземпляром.
			s2, err := NewServer(dir)
			if err != nil {
				t.Fatal(err)
			}
			rec2, perr := s2.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
			if perr != nil {
				t.Fatal(perr)
			}
			result2, _ := rec2["result"].(map[string]any)
			if rec2["status"] != "failed" || result2["reason_code"] != tc.reasonCode {
				t.Errorf("журнал нового Server: %v", rec2)
			}
			_, e3 := s2.dispatch("connection.start", params)
			if e3 == nil || e3.Kind != protocol.KindBusy {
				t.Fatalf("повтор на новом Server = %v, хотим BUSY", e3)
			}
			if got := failureData(e3)["reason_code"]; got != tc.reasonCode {
				t.Errorf("новый Server reason_code = %v, хотим %s", got, tc.reasonCode)
			}
			assertNoSecret(t, secret, e3)
			if calls != 1 {
				t.Fatalf("повтор на новом Server вызвал запуск worker: calls=%d", calls)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), secret) {
				t.Errorf("секрет в файле журнала")
			}
		})
	}
}

// TestRestartFailureReason — отказ connection.restart: сеанс degraded,
// журнал не pending, причина сохраняется, повтор не перезапускает worker.
func TestRestartFailureReason(t *testing.T) {
	const secret = "SEC" + "RET-TEST-TOKEN-restart-failure"
	cases := []struct {
		name       string
		reasonCode string
		setup      func(s *Server, calls *int)
	}{
		{
			name:       "restart_failed",
			reasonCode: ReasonWorkerRestartFailed,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error {
					(*calls)++
					return errors.New("worker spawn failed: " + secret)
				}
			},
		},
		{
			name:       "ready_timeout",
			reasonCode: ReasonWorkerReadyTimeout,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error { (*calls)++; return nil }
				s.waitWorkerFn = func(context.Context, int64, time.Duration) (bool, string) {
					return false, ReasonWorkerReadyTimeout
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := startDaemonWithFakeWorker(t)
			rev := seedValidProfile(t, s)
			start, e := s.dispatch("connection.start", map[string]any{
				"operation_id":        "restart-prep-" + tc.name,
				"expected_config_rev": json.Number(fmtRev(rev)),
			})
			if e != nil {
				t.Fatal(e)
			}
			calls := 0
			tc.setup(s, &calls)
			params := map[string]any{
				"operation_id":        "restart-fail-" + tc.name,
				"expected_config_rev": json.Number(fmtRev(revOf(t, start))),
			}
			out, e := s.dispatch("connection.restart", params)
			if out != nil || e == nil || e.Kind != protocol.KindBusy {
				t.Fatalf("перезапуск: out=%v err=%v, хотим BUSY", out, e)
			}
			if got := failureData(e)["reason_code"]; got != tc.reasonCode {
				t.Fatalf("reason_code = %v, хотим %s", got, tc.reasonCode)
			}
			assertNoSecret(t, secret, e)
			if calls != 1 {
				t.Fatalf("вызовов запуска worker = %d, хотим 1", calls)
			}
			snap, perr := s.dispatch("state.get", nil)
			if perr != nil {
				t.Fatal(perr)
			}
			data, _ := snap["data"].(map[string]any)
			conn, _ := data["connection"].(map[string]any)
			if conn["status"] != SessionDegraded {
				t.Errorf("состояние сеанса = %v, хотим degraded", conn["status"])
			}
			rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
			if perr != nil {
				t.Fatal(perr)
			}
			if rec["status"] != "failed" {
				t.Fatalf("operations.get status = %v, хотим failed (не pending)", rec["status"])
			}
			result, _ := rec["result"].(map[string]any)
			if result["reason_code"] != tc.reasonCode {
				t.Errorf("journal reason_code = %v, хотим %s", result["reason_code"], tc.reasonCode)
			}
			_, e2 := s.dispatch("connection.restart", params)
			if e2 == nil || e2.Kind != protocol.KindBusy {
				t.Fatalf("повтор = %v, хотим BUSY", e2)
			}
			if got := failureData(e2)["reason_code"]; got != tc.reasonCode {
				t.Errorf("повтор reason_code = %v, хотим %s", got, tc.reasonCode)
			}
			if calls != 1 {
				t.Fatalf("повтор перезапустил worker: calls=%d", calls)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), secret) {
				t.Errorf("секрет в файле журнала")
			}
		})
	}
}

// TestCancelStartDuringDaemonStop — реальная остановка демона: ошибка
// restartWorker при закрытом stopCh классифицируется как WORKER_START_CANCELLED
// (а не WORKER_RESTART_FAILED) и в ответе, и в журнале.
func TestCancelStartDuringDaemonStop(t *testing.T) {
	const secret = "SEC" + "RET-TEST-TOKEN-cancel"
	for _, method := range []string{"connection.start", "connection.restart"} {
		t.Run(method, func(t *testing.T) {
			s, dir := startDaemonWithFakeWorker(t)
			rev := seedValidProfile(t, s)
			opID := "cancel-" + method
			if method == "connection.restart" {
				start, e := s.dispatch("connection.start", map[string]any{
					"operation_id":        "cancel-prep",
					"expected_config_rev": json.Number(fmtRev(rev)),
				})
				if e != nil {
					t.Fatal(e)
				}
				rev = revOf(t, start)
			}
			entered := make(chan struct{})
			calls := 0
			s.restartWorkerFn = func(context.Context) error {
				calls++
				close(entered)
				<-s.stopCh
				return errors.New("worker не запущен: " + secret)
			}
			stopDone := make(chan struct{})
			go func() {
				<-entered
				s.Stop()
				close(stopDone)
			}()
			params := map[string]any{
				"operation_id":        opID,
				"expected_config_rev": json.Number(fmtRev(rev)),
			}
			out, e := s.dispatch(method, params)
			<-stopDone
			if out != nil || e == nil || e.Kind != protocol.KindBusy {
				t.Fatalf("%s: out=%v err=%v, хотим BUSY", method, out, e)
			}
			if got := failureData(e)["reason_code"]; got != ReasonWorkerStartCancelled {
				t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
			}
			assertNoSecret(t, secret, e)
			if calls != 1 {
				t.Fatalf("вызовов запуска worker = %d, хотим 1", calls)
			}
			rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": opID})
			if perr != nil {
				t.Fatal(perr)
			}
			if rec["status"] != "failed" {
				t.Fatalf("operations.get status = %v, хотим failed", rec["status"])
			}
			result, _ := rec["result"].(map[string]any)
			if result["reason_code"] != ReasonWorkerStartCancelled {
				t.Errorf("journal reason_code = %v, хотим %s", result["reason_code"], ReasonWorkerStartCancelled)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), secret) {
				t.Errorf("секрет в файле журнала")
			}
		})
	}
}

// TestStartFailureJournalAppendFails — двойной сбой: намерение записано, а
// финальная запись failed в журнал не удалась. Первый ответ — OUTCOME_UNKNOWN
// с обеими причинами; повтор и новый Server не запускают worker и не выдумывают
// причину.
func TestStartFailureJournalAppendFails(t *testing.T) {
	const secret = "SEC" + "RET-TEST-TOKEN-journal-append"
	cases := []struct {
		name       string
		reasonCode string
		setup      func(s *Server, calls *int)
	}{
		{
			name:       "restart_failed",
			reasonCode: ReasonWorkerRestartFailed,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error {
					(*calls)++
					return errors.New("worker spawn failed: " + secret)
				}
			},
		},
		{
			name:       "ready_timeout",
			reasonCode: ReasonWorkerReadyTimeout,
			setup: func(s *Server, calls *int) {
				s.restartWorkerFn = func(context.Context) error { (*calls)++; return nil }
				s.waitWorkerFn = func(context.Context, int64, time.Duration) (bool, string) {
					return false, ReasonWorkerReadyTimeout
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := startDaemonWithFakeWorker(t)
			rev := seedValidProfile(t, s)
			calls := 0
			tc.setup(s, &calls)
			s.journalAppendFn = func(entry map[string]any) error {
				if entry["status"] == "failed" {
					return errors.New("journal disk full: " + secret)
				}
				return s.journal.Append(entry)
			}
			params := map[string]any{
				"operation_id":        "append-fail-" + tc.name,
				"expected_config_rev": json.Number(fmtRev(rev)),
			}
			out, e := s.dispatch("connection.start", params)
			if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
				t.Fatalf("старт: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
			}
			data := failureData(e)
			if data["reason_code"] != tc.reasonCode {
				t.Errorf("reason_code = %v, хотим %s", data["reason_code"], tc.reasonCode)
			}
			if data["journal_error"] != "не удалось записать итог операции" {
				t.Errorf("journal_error = %v", data["journal_error"])
			}
			if data["reason"] != sessionFailureMessage(tc.reasonCode) {
				t.Errorf("reason = %v", data["reason"])
			}
			assertNoSecret(t, secret, e)
			rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
			if perr != nil {
				t.Fatal(perr)
			}
			if rec["status"] != "pending" || rec["result"] != nil {
				t.Fatalf("operations.get = %v, хотим pending/nil", rec)
			}
			_, e2 := s.dispatch("connection.start", params)
			if e2 == nil || e2.Kind != protocol.KindOutcomeUnknown {
				t.Fatalf("повтор = %v, хотим OUTCOME_UNKNOWN", e2)
			}
			if got := failureData(e2); got["status"] != "pending" || got["reason_code"] != ReasonUnknown {
				t.Errorf("повтор data = %v, хотим pending/UNKNOWN", got)
			}
			assertNoSecret(t, secret, e2)
			if calls != 1 {
				t.Fatalf("повтор вызвал запуск worker: calls=%d", calls)
			}
			s2, err := NewServer(dir)
			if err != nil {
				t.Fatal(err)
			}
			rec2, perr := s2.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
			if perr != nil {
				t.Fatal(perr)
			}
			if rec2["status"] != "pending" || rec2["result"] != nil {
				t.Fatalf("новый Server operations.get = %v, хотим pending/nil", rec2)
			}
			_, e3 := s2.dispatch("connection.start", params)
			if e3 == nil || e3.Kind != protocol.KindOutcomeUnknown {
				t.Fatalf("повтор на новом Server = %v, хотим OUTCOME_UNKNOWN", e3)
			}
			if got := failureData(e3); got["status"] != "pending" || got["reason_code"] != ReasonUnknown {
				t.Errorf("новый Server data = %v, хотим pending/UNKNOWN", got)
			}
			assertNoSecret(t, secret, e3)
			if calls != 1 {
				t.Fatalf("повтор на новом Server вызвал запуск worker: calls=%d", calls)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), secret) {
				t.Errorf("секрет в файле журнала")
			}
		})
	}
}

// TestRestartFailureJournalAppendFails — аналогичный двойной сбой для
// connection.restart: обе причины в первом ответе, повтор не перезапускает worker.
func TestRestartFailureJournalAppendFails(t *testing.T) {
	const secret = "SEC" + "RET-TEST-TOKEN-restart-journal"
	s, dir := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "restart-append-prep",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	s.restartWorkerFn = func(context.Context) error {
		calls++
		return errors.New("worker spawn failed: " + secret)
	}
	s.journalAppendFn = func(entry map[string]any) error {
		if entry["status"] == "failed" {
			return errors.New("journal disk full: " + secret)
		}
		return s.journal.Append(entry)
	}
	params := map[string]any{
		"operation_id":        "restart-append-fail",
		"expected_config_rev": json.Number(fmtRev(revOf(t, start))),
	}
	out, e := s.dispatch("connection.restart", params)
	if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("перезапуск: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
	}
	data := failureData(e)
	if data["reason_code"] != ReasonWorkerRestartFailed || data["journal_error"] != "не удалось записать итог операции" {
		t.Errorf("data = %v", data)
	}
	assertNoSecret(t, secret, e)
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": params["operation_id"]})
	if perr != nil {
		t.Fatal(perr)
	}
	if rec["status"] != "pending" || rec["result"] != nil {
		t.Fatalf("operations.get = %v, хотим pending/nil", rec)
	}
	_, e2 := s.dispatch("connection.restart", params)
	if e2 == nil || e2.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("повтор = %v, хотим OUTCOME_UNKNOWN", e2)
	}
	if got := failureData(e2); got["status"] != "pending" || got["reason_code"] != ReasonUnknown {
		t.Errorf("повтор data = %v, хотим pending/UNKNOWN", got)
	}
	if calls != 1 {
		t.Fatalf("повтор перезапустил worker: calls=%d", calls)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("секрет в файле журнала")
	}
}

// TestStopDuringStoppingIsUnknown — stop при состоянии stopping не пишет
// completed в журнал: OUTCOME_UNKNOWN с status=stopping; после stopped снова
// работает штатный already.
func TestStopDuringStoppingIsUnknown(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, SessionStopping) })
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{
		"operation_id":        "stop-while-stopping",
		"expected_config_rev": json.Number(fmtRev(st.Revision)),
	}
	for _, opID := range []string{"stop-while-stopping", "stop-while-stopping-2"} {
		params["operation_id"] = opID
		out, e := s.dispatch("connection.stop", params)
		if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
			t.Fatalf("%s: out=%v err=%v, хотим OUTCOME_UNKNOWN", opID, out, e)
		}
		if got := failureData(e); got["status"] != SessionStopping || got["operation_id"] != opID {
			t.Errorf("%s data = %v", opID, got)
		}
		if rec, _ := s.journal.FindOperation(opID); rec != nil {
			t.Errorf("%s записал журнал: %v", opID, rec)
		}
	}
	st2, err := s.store.Save(func(st *storage.State) { setConnStatus(st, SessionStopped) })
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.stop", map[string]any{
		"operation_id":        "stop-after-stopped",
		"expected_config_rev": json.Number(fmtRev(st2.Revision)),
	})
	if e != nil || out["status"] != SessionStopped || out["already"] != true {
		t.Fatalf("stop после stopped = %v %v, хотим stopped/already", out, e)
	}
}

// TestCancelWaitWorkerReady — отменённый ctx или закрытый stopCh отменяет
// ожидание Ready до дедлайна с кодом WORKER_START_CANCELLED.
func TestCancelWaitWorkerReady(t *testing.T) {
	t.Run("ctx_cancelled", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		ready, code := s.waitWorkerReady(ctx, 1, time.Hour)
		if ready || code != ReasonWorkerStartCancelled {
			t.Fatalf("ready=%v code=%q, хотим false/%s", ready, code, ReasonWorkerStartCancelled)
		}
		if time.Since(start) > time.Second {
			t.Errorf("отмена не мгновенная: %v", time.Since(start))
		}
	})
	t.Run("stop_ch", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s.Stop()
		start := time.Now()
		ready, code := s.waitWorkerReady(context.Background(), 1, time.Hour)
		if ready || code != ReasonWorkerStartCancelled {
			t.Fatalf("ready=%v code=%q, хотим false/%s", ready, code, ReasonWorkerStartCancelled)
		}
		if time.Since(start) > time.Second {
			t.Errorf("отмена по stopCh не мгновенная: %v", time.Since(start))
		}
	})
}

type dispatchResult struct {
	out map[string]any
	err *protocol.Error
}

func awaitDispatch(t *testing.T, ch <-chan dispatchResult, what string) dispatchResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(2 * time.Second):
		t.Fatalf("%s не завершился за 2 с", what)
		return dispatchResult{}
	}
}

// TestPanicPreemptsStart — panic.disable_all имеет приоритет над ожиданием
// старта: старт отменяется с WORKER_START_CANCELLED, panic завершается без
// ожидания таймаута старта.
func TestPanicPreemptsStart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	entered := make(chan struct{})
	s.restartWorkerFn = func(context.Context) error { return nil }
	s.waitWorkerFn = func(ctx context.Context, _ int64, _ time.Duration) (bool, string) {
		close(entered)
		<-ctx.Done()
		return false, ""
	}
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "panic-priority-start",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("старт не дошёл до ожидания worker")
	}
	panicCh := make(chan dispatchResult, 1)
	started := time.Now()
	go func() {
		out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-priority"})
		panicCh <- dispatchResult{out, e}
	}()
	pres := awaitDispatch(t, panicCh, "panic.disable_all")
	if pres.err != nil {
		t.Fatalf("panic: %v", pres.err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("panic ждал старт %v", elapsed)
	}
	if pres.out["panic_disabled"] != true || pres.out["session"] != SessionStopped {
		t.Errorf("итог panic = %v", pres.out)
	}
	sres := awaitDispatch(t, startCh, "connection.start")
	if sres.err == nil || sres.err.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", sres.err)
	}
	if got := failureData(sres.err)["reason_code"]; got != ReasonWorkerStartCancelled {
		t.Errorf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
	}
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": "panic-priority-start"})
	if perr != nil {
		t.Fatal(perr)
	}
	result, _ := rec["result"].(map[string]any)
	if rec["status"] != "failed" || result["reason_code"] != ReasonWorkerStartCancelled {
		t.Errorf("журнал старта = %v", rec)
	}
}

// TestStopPreemptsStart — connection.stop во время старта не ждёт таймаут
// старта: старт получает WORKER_START_CANCELLED, сеанс остановлен.
func TestStopPreemptsStart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	entered := make(chan struct{})
	s.restartWorkerFn = func(context.Context) error { return nil }
	s.waitWorkerFn = func(ctx context.Context, _ int64, _ time.Duration) (bool, string) {
		close(entered)
		<-ctx.Done()
		return false, ""
	}
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "stop-priority-start",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("старт не дошёл до ожидания worker")
	}
	// Клиент видит состояние starting: stop передаёт актуальную ревизию,
	// а не ревизию после будущего degraded.
	snap0, perr0 := s.dispatch("state.get", nil)
	if perr0 != nil {
		t.Fatal(perr0)
	}
	data0, _ := snap0["data"].(map[string]any)
	conn0, _ := data0["connection"].(map[string]any)
	if conn0["status"] != SessionStarting {
		t.Fatalf("состояние во время старта = %v, хотим starting", conn0["status"])
	}
	stopCh := make(chan dispatchResult, 1)
	started := time.Now()
	go func() {
		out, e := s.dispatch("connection.stop", map[string]any{
			"operation_id":        "stop-priority",
			"expected_config_rev": json.Number(fmtRev(intFromValue(snap0["revision"]))),
		})
		stopCh <- dispatchResult{out, e}
	}()
	pres := awaitDispatch(t, stopCh, "connection.stop")
	if pres.err != nil {
		t.Fatalf("stop: %v", pres.err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("stop ждал старт %v", elapsed)
	}
	if pres.out["status"] != SessionStopped {
		t.Errorf("итог stop = %v", pres.out)
	}
	sres := awaitDispatch(t, startCh, "connection.start")
	if sres.err == nil || sres.err.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", sres.err)
	}
	if got := failureData(sres.err)["reason_code"]; got != ReasonWorkerStartCancelled {
		t.Errorf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
	}
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": "stop-priority-start"})
	if perr != nil {
		t.Fatal(perr)
	}
	result, _ := rec["result"].(map[string]any)
	if rec["status"] != "failed" || result["reason_code"] != ReasonWorkerStartCancelled {
		t.Errorf("журнал старта = %v", rec)
	}
	snap, perr := s.dispatch("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != SessionStopped {
		t.Errorf("состояние сеанса = %v, хотим stopped", conn["status"])
	}
}

// TestStopStaleDoesNotPreemptStart — stop с заведомо неверной ревизией во
// время старта отклоняется STALE_REVISION и не отменяет старт.
func TestStopStaleDoesNotPreemptStart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	entered := make(chan struct{})
	release := make(chan struct{})
	s.restartWorkerFn = func(context.Context) error { return nil }
	s.waitWorkerFn = func(ctx context.Context, _ int64, _ time.Duration) (bool, string) {
		close(entered)
		select {
		case <-release:
			return true, ""
		case <-ctx.Done():
			return false, ReasonWorkerStartCancelled
		}
	}
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "stop-stale-start",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("старт не дошёл до ожидания worker")
	}
	snap, perr := s.dispatch("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	wrongRev := intFromValue(snap["revision"]) + 99
	if _, e := s.dispatch("connection.stop", map[string]any{
		"operation_id":        "stop-stale",
		"expected_config_rev": json.Number(fmtRev(wrongRev)),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("stop с неверной ревизией = %v, хотим STALE_REVISION", e)
	}
	select {
	case res := <-startCh:
		t.Fatalf("отклонённый stop отменил старт: %v %v", res.out, res.err)
	default:
	}
	close(release)
	sres := awaitDispatch(t, startCh, "connection.start")
	if sres.err != nil || sres.out["status"] != SessionRunning {
		t.Fatalf("старт после отклонённого stop = %v %v, хотим running", sres.out, sres.err)
	}
}

// TestCancelWhenSupervisorHalted — если panic успел вызвать Halt до
// restartWorker, ошибка рестарта классифицируется как WORKER_START_CANCELLED.
func TestCancelWhenSupervisorHalted(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	s.restartWorkerFn = func(context.Context) error {
		s.supervisor.Halt()
		return errors.New("halt")
	}
	out, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "cancel-halted",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if out != nil || e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("старт: out=%v err=%v, хотим BUSY", out, e)
	}
	if got := failureData(e)["reason_code"]; got != ReasonWorkerStartCancelled {
		t.Fatalf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
	}
	rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": "cancel-halted"})
	if perr != nil {
		t.Fatal(perr)
	}
	result, _ := rec["result"].(map[string]any)
	if rec["status"] != "failed" || result["reason_code"] != ReasonWorkerStartCancelled {
		t.Errorf("журнал старта = %v", rec)
	}
}

// blockingStartExecutor — исполнитель, который сигналит о входе и ждёт
// отмены ctx; после отмены считает себя запустившимся (проверка гашения).
type blockingStartExecutor struct {
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	status  ExecutorStatus
	stops   int
}

func (e *blockingStartExecutor) Start(ctx context.Context, cand ExecutorCandidate) (ExecutorStatus, error) {
	e.once.Do(func() { close(e.entered) })
	<-ctx.Done()
	est := ExecutorStatus{Running: true, Generation: cand.Generation, ListenAddr: "127.0.0.1:9"}
	e.mu.Lock()
	e.status = est
	e.mu.Unlock()
	return est, nil
}

func (e *blockingStartExecutor) Stop(context.Context) (ExecutorStatus, error) {
	e.mu.Lock()
	e.stops++
	e.status = ExecutorStatus{}
	st := e.status
	e.mu.Unlock()
	return st, nil
}

func (e *blockingStartExecutor) Status() ExecutorStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// TestStopDuringConfirmExecutor — Server.Stop отменяет confirmSessionExecutor
// быстро, не публикует running с успевшим стартовать исполнителем и гасит его.
func TestStopDuringConfirmExecutor(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &blockingStartExecutor{entered: make(chan struct{})}
	s.SetSessionExecutor(ex)
	rev := seedEndpointProfile(t, s)
	startCh := make(chan dispatchResult, 1)
	go func() {
		out, e := s.dispatch("connection.start", map[string]any{
			"operation_id":        "stop-confirm-start",
			"expected_config_rev": json.Number(fmtRev(rev)),
		})
		startCh <- dispatchResult{out, e}
	}()
	select {
	case <-ex.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("исполнитель не получил Start")
	}
	stopDone := make(chan struct{})
	started := time.Now()
	go func() {
		s.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Stop не вернулся за 2 с")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("Server.Stop занял %v", elapsed)
	}
	sres := awaitDispatch(t, startCh, "connection.start")
	if sres.err == nil || sres.err.Kind != protocol.KindBusy {
		t.Fatalf("старт: err=%v, хотим BUSY", sres.err)
	}
	if got := failureData(sres.err)["reason_code"]; got != ReasonWorkerStartCancelled {
		t.Errorf("reason_code = %v, хотим %s", got, ReasonWorkerStartCancelled)
	}
	ex.mu.Lock()
	running, stops := ex.status.Running, ex.stops
	ex.mu.Unlock()
	if running {
		t.Error("исполнитель остался запущен после отмены")
	}
	if stops == 0 {
		t.Error("ограниченный Stop не вызван для отменившегося запуска")
	}
}

// TestPanicDisableAll — аварийная остановка (Q4-H05): надзор остановлен
// (автоперезапуск исключён), сеанс остановлен, повтор безопасен, статус
// подтверждается независимым наблюдением (state.get).
func TestPanicDisableAll(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	seedRev := seedValidProfile(t, s)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "panic-prep",
		"expected_config_rev": json.Number(fmtRev(seedRev)),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["supervisor"] != "halted" || out["session"] != "stopped" || out["panic_disabled"] != true {
		t.Fatalf("итог = %v", out)
	}
	// Надзор остановлен: автоперезапуск исключён.
	deadline := time.Now().Add(2 * time.Second)
	for s.supervisor.State() == supervisor.StateRunning && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.supervisor.State() != supervisor.StateStopped {
		t.Errorf("надзор = %s, хотим stopped", s.supervisor.State())
	}
	// Повтор безопасен: тот же результат (журнал).
	out2, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": "panic-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out2["session"] != "stopped" || out2["panic_disabled"] != true {
		t.Errorf("повтор = %v", out2)
	}
	// Независимое наблюдение: state.get.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "stopped" || data["panic_disabled"] != true {
		t.Errorf("state.get = %v", snap)
	}
}
