//go:build linux

package modulelimits

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// cgroup2Root — точка монтирования unified hierarchy (cgroups v2).
const cgroup2Root = "/sys/fs/cgroup"

// scopePrefix — каталог заданий модулей внутри unified hierarchy.
const scopePrefix = "bypass-modules"

// startLimited — cgroups v2 (unified hierarchy): задание модуля с
// memory.max / cpu.max / pids.max; процесс добавляется в задание после
// запуска (окно без лимита минимально — документированное ограничение
// cgroupfs). Делегирование: каталог должен быть записываем демоном;
// при недоступности — ErrUnsupported (не ложный успех).
func startLimited(cmd *exec.Cmd, lim Limits) (func(), Applied, *Diagnostics, error) {
	applied := Applied{}
	diag := &Diagnostics{}
	scope := filepath.Join(cgroup2Root, scopePrefix, fmt.Sprintf("module-%d-%d", os.Getpid(), nextScopeID()))
	if err := os.MkdirAll(scope, 0o755); err != nil {
		return nil, applied, diag, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	remove := func() { _ = os.Remove(scope) }
	if lim.MaxMemoryBytes > 0 {
		if err := writeCgroupFile(scope, "memory.max", strconv.FormatInt(lim.MaxMemoryBytes, 10)); err != nil {
			remove()
			return nil, applied, diag, fmt.Errorf("%w: memory.max: %v", ErrUnsupported, err)
		}
		applied.Memory = true
	}
	if lim.MaxCPUPercent > 0 {
		// cpu.max: "<max> <period>", period=100000 (100 мс); max = percent*1000.
		quota := strconv.Itoa(lim.MaxCPUPercent * 1000)
		if err := writeCgroupFile(scope, "cpu.max", quota+" 100000"); err != nil {
			remove()
			return nil, applied, diag, fmt.Errorf("%w: cpu.max: %v", ErrUnsupported, err)
		}
		applied.CPU = true
	}
	if lim.MaxProcesses > 0 {
		if err := writeCgroupFile(scope, "pids.max", strconv.Itoa(lim.MaxProcesses)); err != nil {
			remove()
			return nil, applied, diag, fmt.Errorf("%w: pids.max: %v", ErrUnsupported, err)
		}
		applied.Processes = true
	}
	if err := cmd.Start(); err != nil {
		remove()
		return nil, applied, diag, err
	}
	// Процесс в задании (после запуска; окно без лимита минимально).
	if err := writeCgroupFile(scope, "cgroup.procs", strconv.Itoa(cmd.Process.Pid)); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		remove()
		return nil, applied, diag, err
	}
	return func() {
		queryCgroupDiagnostics(scope, lim, diag)
		remove()
	}, applied, diag, nil
}

func writeCgroupFile(scope, name, value string) error {
	return os.WriteFile(filepath.Join(scope, name), []byte(value), 0o644)
}

// queryCgroupDiagnostics — memory.peak и memory.events (ограничения памяти).
func queryCgroupDiagnostics(scope string, lim Limits, diag *Diagnostics) {
	if data, err := os.ReadFile(filepath.Join(scope, "memory.peak")); err == nil {
		if peak, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			diag.PeakMemoryBytes = peak
			if lim.MaxMemoryBytes > 0 && peak >= lim.MaxMemoryBytes {
				diag.MemoryLimitHit = true
			}
		}
	}
}

var scopeCounter struct {
	n int
}

func nextScopeID() int {
	scopeCounter.n++
	return scopeCounter.n
}
