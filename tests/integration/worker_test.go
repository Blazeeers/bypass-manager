//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/worker"
)

func buildManager(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bypass-manager")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command(goBinary(t), "build", "-o", bin, "./cmd/bypass-manager")
	cmd.Dir = moduleRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("сборка bypass-manager: %v\n%s", err, out)
	}
	return bin
}

// probeTask — типизированное задание диагностики (Q4-R02) для контролируемого
// стенда с известным ответом.
func probeTask(url string) map[string]any {
	return map[string]any{"v": 1, "kind": "probe", "target": url, "timeout_ms": 5000}
}

// TestWorkerRealBinary — приёмка C05: закреплённый доверенный бинарник
// (роль worker) проходит рукопожатие, задание и возврат отчёта.
func TestWorkerRealBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	bin := buildManager(t)
	r := worker.NewRunner(worker.Options{
		BinPath: bin,
		BinArgs: []string{"worker"},
		Env:     []string{}, // изолированная среда дочернего процесса
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rep, err := r.Run(ctx, "launch-int", probeTask(srv.URL))
	if err != nil {
		t.Fatalf("worker (реальный бинарник): %v", err)
	}
	if rep.LaunchID != "launch-int" {
		t.Errorf("launch_id = %s", rep.LaunchID)
	}
	if rep.Data["outcome"] != "ok" || rep.Data["status_code"] != float64(200) {
		t.Errorf("report = %v", rep.Data)
	}
}

// TestWorkerRealBinaryNoProcessAfter — после завершения процесса worker'а
// не остаётся (одиночный владелец Wait + shutdown).
func TestWorkerRealBinaryNoProcessAfter(t *testing.T) {
	bin := buildManager(t)
	r := worker.NewRunner(worker.Options{
		BinPath: bin, BinArgs: []string{"worker"}, Env: []string{},
	})
	// Недоступная цель: отчёт возвращается без ошибки, процесс завершается.
	task := probeTask("http://127.0.0.1:1")
	if _, err := r.Run(context.Background(), "l", task); err != nil {
		t.Fatalf("worker: %v", err)
	}
	// Run вернулся => shutdown дождался завершения процесса (или убил его).
	// Повторный запуск без утечки:
	if _, err := r.Run(context.Background(), "l2", task); err != nil {
		t.Fatalf("повторный worker: %v", err)
	}
}
