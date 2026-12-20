//go:build linux

package modulelimits

import (
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/childproc"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// cgroup2Root — точка монтирования unified hierarchy (cgroups v2).
const cgroup2Root = "/sys/fs/cgroup"

// scopePrefix — каталог заданий модулей внутри unified hierarchy.
const scopePrefix = "bypass-modules"

// Require a pre-delegated subtree. CLONE_INTO_CGROUP applies limits before exec.
func startLimited(cmd *exec.Cmd, lim Limits) (func(), Applied, *Diagnostics, error) {
	applied := Applied{}
	diag := &Diagnostics{}
	parent := filepath.Join(cgroup2Root, scopePrefix)
	if info, e := os.Lstat(parent); e != nil || !info.IsDir() {
		return nil, applied, diag, ErrUnsupported
	}
	scope, err := os.MkdirTemp(parent, "module-")
	if err != nil {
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
	group, err := os.Open(scope)
	if err != nil {
		remove()
		return nil, applied, diag, err
	}
	defer group.Close()
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd())}
	release, err := childproc.Start(cmd)
	if err != nil {
		remove()
		return nil, applied, diag, err
	}
	return func() {
		release()
		_ = os.WriteFile(filepath.Join(scope, "cgroup.kill"), []byte("1"), 0600)
		queryCgroupDiagnostics(scope, lim, diag)
		remove()
	}, applied, diag, nil
}

func writeCgroupFile(scope, name, value string) error {
	path := filepath.Join(scope, name)
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(b)) != value {
		return fmt.Errorf("controller rejected %s", name)
	}
	return nil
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
