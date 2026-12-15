package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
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
