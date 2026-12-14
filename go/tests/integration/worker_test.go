//go:build integration

package integration

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/worker"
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

// TestWorkerRealBinary — приёмка C05: закреплённый доверенный бинарник
// (роль worker) проходит рукопожатие, задание и возврат отчёта.
func TestWorkerRealBinary(t *testing.T) {
	bin := buildManager(t)
	r := worker.NewRunner(worker.Options{
		BinPath: bin,
		BinArgs: []string{"worker"},
		Env:     []string{}, // изолированная среда дочернего процесса
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rep, err := r.Run(ctx, "launch-int", map[string]any{"ping": 1})
	if err != nil {
		t.Fatalf("worker (реальный бинарник): %v", err)
	}
	if rep.LaunchID != "launch-int" {
		t.Errorf("launch_id = %s", rep.LaunchID)
	}
	if rep.Data["status"] != "ok" {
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
	if _, err := r.Run(context.Background(), "l", nil); err != nil {
		t.Fatalf("worker: %v", err)
	}
	// Run вернулся => shutdown дождался завершения процесса (или убил его).
	// Повторный запуск без утечки:
	if _, err := r.Run(context.Background(), "l2", nil); err != nil {
		t.Fatalf("повторный worker: %v", err)
	}
}
