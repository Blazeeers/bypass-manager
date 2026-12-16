//go:build perf || soak

// Общие хелперы перф- и soak-прогонов: сборка бинарника, запуск демона,
// перцентили, метрики процесса (Windows working set / Linux VmRSS).
package system

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
)

func perfBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir() + string(os.PathSeparator)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", dir, "./cmd/bypass-manager")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("сборка: %v\n%s", err, out)
	}
	bin := filepath.Join(dir, "bypass-manager")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	return bin
}

func perfStart(t *testing.T, bin, dir string) (*exec.Cmd, *client.Client, time.Duration) {
	t.Helper()
	start := time.Now()
	cmd := exec.Command(bin, "serve", "-data-dir", dir)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	for time.Since(start) < 15*time.Second {
		time.Sleep(20 * time.Millisecond)
		c, err := client.Dial(dir)
		if err != nil {
			continue
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, e := c.Hello("perf", "1", "commands", c.Token(dir)); e != nil {
			c.Close()
			continue
		}
		if _, e := c.Call("core.health", nil); e != nil {
			c.Close()
			continue
		}
		t.Cleanup(func() { c.Close() })
		return cmd, c, time.Since(start)
	}
	t.Fatal("демон не готов")
	return nil, nil, 0
}

func perfPercentiles(t *testing.T, name string, samples []time.Duration) (p50, p95, p99 time.Duration) {
	t.Helper()
	if len(samples) == 0 {
		t.Fatalf("%s: нет замеров", name)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	pick := func(q float64) time.Duration {
		i := int(q * float64(len(samples)-1))
		return samples[i]
	}
	return pick(0.50), pick(0.95), pick(0.99)
}

func perfRSS(t *testing.T, pid int) int64 {
	t.Helper()
	if runtime.GOOS != "windows" {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			return 0
		}
		for _, line := range splitLines(string(data)) {
			if len(line) > 7 && line[:6] == "VmRSS:" {
				var kb int64
				fmt.Sscanf(line[6:], "%d", &kb)
				return kb * 1024
			}
		}
		return 0
	}
	// Windows: working set через PowerShell (GO-PLAN: private bytes и
	// working set отдельно; здесь working set как устойчивая метрика).
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		fmt.Sprintf("(Get-Process -Id %d).WorkingSet64", pid)).Output()
	if err != nil {
		return 0
	}
	var n int64
	fmt.Sscanf(string(out), "%d", &n)
	return n
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
