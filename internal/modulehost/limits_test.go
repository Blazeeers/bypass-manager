package modulehost

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
)

// M05: ресурсные лимиты модулей. Helper-роль — бинарник модуля (перезапуск
// тестового бинарника): режимы по окружению BYPASS_MODULE_MODE.
const helperModuleEnv = "BYPASS_MODULEHOST_HELPER"

func TestModuleHostHelper(t *testing.T) {
	if os.Getenv(helperModuleEnv) != "1" {
		return
	}
	mode := os.Getenv("BYPASS_MODULE_MODE")
	switch mode {
	case "noop":
		os.Exit(0)
	case "memory":
		// Выделение сверх лимита задания: при достижении предела память
		// не выдаётся — процесс завершается аварийно (ненулевой выход).
		chunks := make([][]byte, 0, 256)
		for range 256 {
			chunks = append(chunks, make([]byte, 1<<20))
		}
		// Удерживаем выделенное, чтобы пик не опал до проверки.
		total := 0
		for _, c := range chunks {
			total += len(c)
		}
		if total < 256<<20 {
			os.Exit(1)
		}
		os.Exit(0)
	case "spawn":
		// Конкурентный spawn сверх предела процессов: часть запусков
		// отклоняется заданием — выходим с кодом 1.
		var wg sync.WaitGroup
		var mu sync.Mutex
		failed := false
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cmd := exec.Command(os.Args[0], "-test.run=TestModuleHostHelper", "--")
				cmd.Env = append(os.Environ(), helperModuleEnv+"=1", "BYPASS_MODULE_MODE=noop")
				if err := cmd.Start(); err != nil {
					mu.Lock()
					failed = true
					mu.Unlock()
					return
				}
				_ = cmd.Wait()
			}()
		}
		wg.Wait()
		if failed {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(1)
}

// launchHelper — запуск helper-роли как бинарника модуля с лимитами.
func launchHelper(t *testing.T, mode string, lim modulelimits.Limits) (*Process, error) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	spec := Spec{
		Binary: binary,
		Args:   []string{"-test.run=TestModuleHostHelper", "--"},
		Dir:    t.TempDir(),
		Env:    []string{helperModuleEnv + "=1", "BYPASS_MODULE_MODE=" + mode},
		Limits: lim,
	}
	return Launch(t.Context(), spec)
}

// TestModuleLimitsInvalidRejected — отрицательный лимит: отказ до эффекта
// (процесс не запускается).
func TestModuleLimitsInvalidRejected(t *testing.T) {
	_, err := launchHelper(t, "noop", modulelimits.Limits{MaxMemoryBytes: -1})
	if err == nil {
		t.Fatal("отрицательный лимит должен отклоняться до запуска")
	}
}

// TestModuleMemoryLimitWindows — давление памяти: процесс с выделением
// сверх лимита задания завершается неуспешно (лимит применяется).
func TestModuleMemoryLimitWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("тест памяти — Windows Job Objects")
	}
	p, err := launchHelper(t, "memory", modulelimits.Limits{MaxMemoryBytes: 8 << 20})
	if err != nil {
		t.Fatalf("запуск с лимитом памяти: %v", err)
	}
	if waitErr := p.Wait(); waitErr == nil {
		t.Error("процесс с выделением сверх лимита должен завершаться неуспешно")
	}
}

// TestModuleSpawnLimitWindows — предел числа процессов: конкурентный spawn
// сверх ActiveProcessLimit нарушается (часть запусков отклоняется).
func TestModuleSpawnLimitWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("тест предела процессов — Windows Job Objects")
	}
	p, err := launchHelper(t, "spawn", modulelimits.Limits{MaxProcesses: 2})
	if err != nil {
		t.Fatalf("запуск с пределом процессов: %v", err)
	}
	if waitErr := p.Wait(); waitErr == nil {
		t.Error("предел процессов должен нарушаться при конкурентном spawn сверх лимита")
	}
}

// TestModuleCleanupAfterParent — kill-on-close: после Stop процесс модуля
// завершён (нет сирот); задание освобождено.
func TestModuleCleanupAfterParent(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("тест очистки — Windows Job Objects")
	}
	p, err := launchHelper(t, "noop", modulelimits.Limits{MaxProcesses: 4})
	if err != nil {
		t.Skipf("helper-запуск недоступен: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	_ = p.Stop()
	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Error("процесс модуля не завершился после Stop (сирота)")
	}
}

// TestModuleCPUDiagnosticWindows — применённая квота CPU на Windows:
// явная диагностика (не ложный успех).
func TestModuleCPUDiagnosticWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("диагностика CPU — Windows")
	}
	p, err := launchHelper(t, "noop", modulelimits.Limits{MaxCPUPercent: 50})
	if err != nil {
		t.Skipf("helper-запуск недоступен: %v", err)
	}
	_ = p.Stop()
	if !p.Applied.CPU || p.Diag == nil {
		t.Fatal("квота CPU не подтверждена")
	}
	found := false
	for _, note := range p.Diag.Notes {
		if strings.Contains(note, "cpu") {
			found = true
		}
	}
	if !found {
		t.Errorf("нет явной диагностики по CPU: %v", p.Diag.Notes)
	}
}

// TestModuleLimitsValidate — валидация лимитов (чистая функция).
func TestModuleLimitsValidate(t *testing.T) {
	if err := (modulelimits.Limits{MaxMemoryBytes: 1, MaxCPUPercent: 50, MaxProcesses: 2}).Validate(); err != nil {
		t.Errorf("валидные лимиты отклонены: %v", err)
	}
	if err := (modulelimits.Limits{MaxCPUPercent: 101}).Validate(); err == nil {
		t.Error("процент CPU > 100 должен отклоняться")
	}
	if !(modulelimits.Limits{}).Empty() {
		t.Error("пустые лимиты не помечены пустыми")
	}
}
