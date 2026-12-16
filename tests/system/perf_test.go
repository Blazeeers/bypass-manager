//go:build perf && (linux || windows)

// Пакетный перф-прогон QR15: измеримые масштабы из GO-PLAN (холодный старт,
// 1000 запросов статуса, 20 конкурентных, 30 перезапусков, простой) и отклонения
// от ориентиров (15 МиБ idle, 300 мс старт, p95 ≤ 5 мс). Тяжёлый прогон —
// отдельный тег `perf`, не входит в дефолтный CI. Прогон 8 часов с периодической
// потерей клиента и 100 циклов worker в этом прогоне не выполняются (требуют
// долгого прогона) — отмечено в отчёте.
package system

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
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

// TestPerfQR15 — измеримые масштабы QR15 и отклонения от ориентиров GO-PLAN.
func TestPerfQR15(t *testing.T) {
	bin := perfBin(t)
	dir := t.TempDir()

	// Холодный старт: отсчёт до успешного hello+health. Orientir 300 мс.
	cmd, c, coldStart := perfStart(t, bin, dir)
	t.Logf("холодный старт: %v (ориентир 300ms)", coldStart)

	// 1000 запросов статуса: перцентили задержки. Orientir p95 ≤ 5 мс.
	statusSamples := make([]time.Duration, 0, 1000)
	for i := 0; i < 1000; i++ {
		s := time.Now()
		if _, e := c.Call("core.health", nil); e != nil {
			t.Fatalf("статус %d: %v", i, e)
		}
		statusSamples = append(statusSamples, time.Since(s))
	}
	p50, p95, p99 := perfPercentiles(t, "статус", statusSamples)
	t.Logf("1000 статусов: p50=%v p95=%v p99=%v (ориентир p95 ≤ 5ms)", p50, p95, p99)

	// 20 конкурентных запросов одной возможности. Демон ограничивает
	// соединения (max_connections=8): сверхлимитные соединения отклоняются
	// чисто (без зависаний и порчи). Считаем успехи и отказы.
	var wg sync.WaitGroup
	results := make([]error, 20)
	start := time.Now()
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cc, e := client.Dial(dir)
			if e != nil {
				results[i] = e
				return
			}
			defer cc.Close()
			cc.SetDeadline(time.Now().Add(5 * time.Second))
			if _, e := cc.Hello("perf", "1", "commands", cc.Token(dir)); e != nil {
				results[i] = e
				return
			}
			// Call возвращает *protocol.Error: проверяем указатель до записи
			// в error-интерфейс (иначе nil-указатель боксится в ненулевой).
			if _, e := cc.Call("core.health", nil); e != nil {
				results[i] = e
			}
		}(i)
	}
	wg.Wait()
	concurrent := time.Since(start)
	ok, refused := 0, 0
	for i, e := range results {
		if e == nil {
			ok++
		} else {
			refused++
			t.Logf("конкурентный запрос %d отклонён: %v", i, e)
		}
	}
	if ok == 0 {
		t.Fatal("ни один конкурентный запрос не прошёл")
	}
	t.Logf("20 конкурентных запросов за %v: успех=%d отказ=%d (лимит соединений демона)", concurrent, ok, refused)

	// 30 перезапусков: каждый демон готов.
	for i := 0; i < 30; i++ {
		cmd.Process.Kill()
		cmd.Wait()
		restartDir := filepath.Join(t.TempDir(), "restart")
		os.MkdirAll(restartDir, 0o700)
		cmd, c, _ = perfStart(t, bin, restartDir)
	}
	t.Logf("30 перезапусков: все готовы")

	// Простой: RSS после стабилизации. Ориентир 15 МиБ.
	time.Sleep(2 * time.Second)
	rss := perfRSS(t, cmd.Process.Pid)
	t.Logf("RSS после простоя: %d байт (ориентир 15 МиБ = %d)", rss, 15*1024*1024)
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
