package supervisor

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// TestSupervisorHelperWorker — роль помощника: висит до Ready никогда
// (реальный процесс для проверки остановки без остаточных процессов).
func TestSupervisorHelperWorker(t *testing.T) {
	if os.Getenv("SUPERVISOR_TEST_MODE") != "hang" {
		return
	}
	if pidFile := os.Getenv("SUPERVISOR_PID_FILE"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	// Вечное ожидание: таймер держит рантайм бодрствующим (паттерн C05).
	time.Sleep(100 * 365 * 24 * time.Hour)
}

// realHandle — Handle поверх реального процесса помощника.
type realHandle struct {
	cmd   *exec.Cmd
	ready chan struct{} // не закрывается: помощник висит до Ready
	done  chan error
}

func (h *realHandle) Ready() <-chan struct{} { return h.ready }
func (h *realHandle) Wait() error            { return <-h.done }
func (h *realHandle) Kill() error            { return h.cmd.Process.Kill() }

// TestSupervisor_RealWorkerGracefulStopNoProcessAfter — приёмка Q4-R04:
// штатная остановка надзора с реальным процессом worker'а не оставляет
// после себя процессов (Kill + одиночный владелец Wait).
func TestSupervisor_RealWorkerGracefulStopNoProcessAfter(t *testing.T) {
	pidFile := t.TempDir() + string(os.PathSeparator) + "pid"
	var spawned atomic.Int64
	spawn := func(ctx context.Context) (Handle, error) {
		cmd := exec.Command(os.Args[0], "-test.run=TestSupervisorHelperWorker")
		cmd.Env = []string{"SUPERVISOR_TEST_MODE=hang", "SUPERVISOR_PID_FILE=" + pidFile}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		h := &realHandle{cmd: cmd, ready: make(chan struct{}), done: make(chan error, 1)}
		go func() { h.done <- cmd.Wait() }()
		spawned.Add(1)
		return h, nil
	}
	cfg := fastConfig()
	cfg.ReadyTimeout = 50 * time.Millisecond
	s := New(cfg, spawn)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	// Ждём запуска помощника (pid-файл появился).
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, cerr := strconv.Atoi(string(b)); cerr == nil {
				pid = n
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("помощник не стартовал за 5s")
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("штатная остановка вернула %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run не завершился после отмены")
	}

	// Последний запущенный процесс убит: после остановки его нет.
	if b, err := os.ReadFile(pidFile); err == nil {
		if n, cerr := strconv.Atoi(string(b)); cerr == nil {
			pid = n
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if processAlive(pid) {
		t.Errorf("процесс %d остался после штатной остановки", pid)
	}
	if spawned.Load() == 0 {
		t.Fatal("помощник не запускался")
	}
}
