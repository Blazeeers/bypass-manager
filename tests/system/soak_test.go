//go:build soak && (linux || windows)

// Длительный прогон QR15/R11 (soak): непрерывная работа заданной длительности
// (по умолчанию 8h; согласованный прогон — 2h через BYPASS_SOAK_DURATION),
// периодическая потеря клиента, 100 циклов worker (checks.run), 30 перезапусков
// демона, непрерывные метрики (RSS, дескрипторы, CPU, очередь, ошибки,
// p50/p95/p99, холодный старт). W0: изолированный каталог вне репозитория
// (лаборатория в LocalAppData), loopback, синтетические данные, управляемые
// дочерние процессы; запись в настройки ОС не выполняется.
// Результаты и run-id — в каталоге лаборатории (вне репозитория); при
// прерывании отсчёт начинается заново (прогоны не суммируются).
// Итоги: canaries утечки/зависания (RSS, дескрипторы, максимум задержки,
// терминальные состояния циклов); ориентиры GO-PLAN логируются с отклонениями.
package system

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func soakDuration(t *testing.T) time.Duration {
	t.Helper()
	s := os.Getenv("BYPASS_SOAK_DURATION")
	if s == "" {
		return 8 * time.Hour
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		t.Fatalf("BYPASS_SOAK_DURATION: %q", s)
	}
	return d
}

func soakLabDir(t *testing.T) string {
	t.Helper()
	if s := os.Getenv("BYPASS_SOAK_DIR"); s != "" {
		return s
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "bypass-manager-lab", "soak-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func soakEnvInt(t *testing.T, name string, def int) int {
	t.Helper()
	s := os.Getenv(name)
	if s == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil || n <= 0 {
		t.Fatalf("%s: %q", name, s)
	}
	return n
}

// soakSampleProcess — метрики процесса: Windows (working set, дескрипторы,
// CPU-время) и Linux (VmRSS, fd).
func soakSampleProcess(t *testing.T, pid int) (rss, handles int64, cpu float64) {
	t.Helper()
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command",
			fmt.Sprintf("$p=Get-Process -Id %d; Write-Output ('{0}|{1}|{2}' -f $p.WorkingSet64, $p.Handles, $p.CPU)", pid)).Output()
		if err != nil {
			return 0, 0, 0
		}
		parts := strings.Split(strings.TrimSpace(string(out)), "|")
		if len(parts) == 3 {
			fmt.Sscanf(parts[0], "%d", &rss)
			fmt.Sscanf(parts[1], "%d", &handles)
			fmt.Sscanf(parts[2], "%f", &cpu)
		}
		return rss, handles, cpu
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, 0
	}
	for _, line := range splitLines(string(data)) {
		if strings.HasPrefix(line, "VmRSS:") {
			var kb int64
			fmt.Sscanf(line[6:], "%d", &kb)
			rss = kb * 1024
		}
	}
	fds, _ := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	handles = int64(len(fds))
	return rss, handles, 0
}

// TestSoakQR15 — длительный прогон: see package comment.
func TestSoakQR15(t *testing.T) {
	duration := soakDuration(t)
	lab := soakLabDir(t)
	runID := filepath.Base(lab)
	resultsPath := filepath.Join(lab, "results-"+runID+".txt")
	resFile, err := os.OpenFile(resultsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer resFile.Close()
	logf := func(format string, a ...any) {
		line := fmt.Sprintf(format, a...)
		_, _ = fmt.Fprintln(resFile, line)
		t.Log(line)
	}
	logf("soak run-id=%s duration=%v", runID, duration)

	bin := perfBin(t)
	// Синтетическая тестовая точка (loopback): цель checks.run.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"marker":"soak-target"}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	target := "http://" + ln.Addr().String() + "/probe"

	dir := filepath.Join(lab, "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd, c, cold1 := perfStart(t, bin, dir)
	logf("cold start #1: %v", cold1)

	warmRSS, warmHandles, _ := soakSampleProcess(t, cmd.Process.Pid)
	time.Sleep(10 * time.Second)
	logf("warmup: rss=%d handles=%d", warmRSS, warmHandles)

	deadline := time.Now().Add(duration)
	cyclesTarget := soakEnvInt(t, "BYPASS_SOAK_CYCLES", 100)
	restartsTarget := soakEnvInt(t, "BYPASS_SOAK_RESTARTS", 30)
	var (
		mu          sync.Mutex
		samples     []time.Duration
		errors      int
		refused     int
		reconnects  int
		cycles      int
		restarts    int
		sampleCount int
		maxStatus   time.Duration
		lastRSS     int64
		lastHandles int64
	)
	nextStatus, nextBurst, nextCycle, nextLoss, nextRestart, nextMetrics :=
		time.Now(), time.Now(), time.Now(), time.Now(), time.Now(), time.Now()
	cycleEvery := duration / time.Duration(cyclesTarget)
	restartEvery := duration / time.Duration(restartsTarget)

	for time.Now().Before(deadline) {
		now := time.Now()
		if now.After(nextStatus) {
			nextStatus = now.Add(2 * time.Second)
			s := time.Now()
			if _, e := soakCall(c, "core.health", nil); e != nil {
				mu.Lock()
				errors++
				mu.Unlock()
				logf("status error: %v", e)
			} else {
				d := time.Since(s)
				mu.Lock()
				samples = append(samples, d)
				if d > maxStatus {
					maxStatus = d
				}
				mu.Unlock()
			}
		}
		if now.After(nextBurst) {
			nextBurst = now.Add(60 * time.Second)
			var wg sync.WaitGroup
			res := make([]error, 20)
			for i := 0; i < 20; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					cc, e := client.Dial(dir)
					if e != nil {
						res[i] = e
						return
					}
					defer cc.Close()
					cc.SetDeadline(time.Now().Add(5 * time.Second))
					if _, e := cc.Hello("soak", "1", "commands", cc.Token(dir)); e != nil {
						res[i] = e
						return
					}
					if _, e := cc.Call("core.health", nil); e != nil {
						res[i] = e
					}
				}(i)
			}
			wg.Wait()
			for _, e := range res {
				if e != nil {
					mu.Lock()
					refused++
					mu.Unlock()
				}
			}
		}
		if now.After(nextCycle) && cycles < cyclesTarget {
			nextCycle = now.Add(cycleEvery)
			cycles++
			out, e := soakCall(c, "checks.run", map[string]any{
				"operation_id": fmt.Sprintf("soak-cycle-%d", cycles), "targets": []any{target},
			})
			if e != nil {
				mu.Lock()
				errors++
				mu.Unlock()
				logf("checks.run error: %v", e)
				continue
			}
			jobID, _ := out["job_id"].(string)
			term := time.Now().Add(30 * time.Second)
			for time.Now().Before(term) {
				res, e := soakCall(c, "jobs.get", map[string]any{"job_id": jobID})
				if e != nil {
					mu.Lock()
					errors++
					mu.Unlock()
					logf("jobs.get error: %v", e)
					break
				}
				state, _ := res["state"].(string)
				if state == "succeeded" || state == "failed" || state == "cancelled" {
					if state != "succeeded" {
						mu.Lock()
						errors++
						mu.Unlock()
						logf("cycle %d state=%s result=%v", cycles, state, res["result"])
					}
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		if now.After(nextLoss) {
			nextLoss = now.Add(30 * time.Second)
			c.Close()
			nc, e := soakReconnect(t, dir)
			if e != nil {
				mu.Lock()
				reconnects++
				mu.Unlock()
			} else {
				c = nc
			}
		}
		if now.After(nextRestart) && restarts < restartsTarget {
			nextRestart = now.Add(restartEvery)
			restarts++
			cmd.Process.Kill()
			cmd.Wait()
			var cold time.Duration
			cmd, c, cold = perfStart(t, bin, dir)
			logf("cold start restart #%d: %v", restarts, cold)
		}
		if now.After(nextMetrics) {
			nextMetrics = now.Add(60 * time.Second)
			sampleCount++
			rss, handles, cpu := soakSampleProcess(t, cmd.Process.Pid)
			lastRSS, lastHandles = rss, handles
			queue := 0
			if res, e := soakCall(c, "jobs.list", map[string]any{"limit": 200}); e == nil {
				if list, ok := res["jobs"].([]any); ok {
					queue = len(list)
				}
			}
			logf("metric #%d: t=%v rss=%d handles=%d cpu=%g queue=%d", sampleCount,
				time.Since(deadline.Add(-duration)).Round(time.Second), rss, handles, cpu, queue)
		}
		time.Sleep(100 * time.Millisecond)
	}

	mu.Lock()
	p50, p95, p99 := perfPercentiles(t, "статус", samples)
	logf("итог: статусов=%d p50=%v p95=%v p99=%v max=%v (ориентир p95 ≤ 5ms)", len(samples), p50, p95, p99, maxStatus)
	logf("итог: циклов=%d перезапусков=%d ошибок=%d конкурентных-отказов=%d переподключений-провалов=%d",
		cycles, restarts, errors, refused, reconnects)
	mu.Unlock()

	if cycles != cyclesTarget {
		t.Fatalf("циклов worker %d, хотим %d", cycles, cyclesTarget)
	}
	if restarts != restartsTarget {
		t.Fatalf("перезапусков %d, хотим %d", restarts, restartsTarget)
	}
	if errors != 0 {
		t.Fatalf("ошибок %d, хотим 0", errors)
	}
	if reconnects != 0 {
		t.Fatalf("провалов переподключения %d, хотим 0", reconnects)
	}
	if maxStatus > 5*time.Second {
		t.Fatalf("зависание: максимум статуса %v", maxStatus)
	}
	logf("итог: canary утечки — rss final/warmup=%d/%d handles final/warmup=%d/%d",
		lastRSS, warmRSS, lastHandles, warmHandles)
}

// soakCall — вызов с собственным дедлайном на каждый запрос (дедлайн клиента
// из perfStart не обновляется между вызовами).
func soakCall(c *client.Client, method string, params map[string]any) (map[string]any, *protocol.Error) {
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c.Call(method, params)
}

func soakReconnect(t *testing.T, dir string) (*client.Client, error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		cc, err := client.Dial(dir)
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		cc.SetDeadline(time.Now().Add(2 * time.Second))
		if _, e := cc.Hello("soak", "1", "commands", cc.Token(dir)); e != nil {
			cc.Close()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return cc, nil
	}
	return nil, fmt.Errorf("переподключение не удалось")
}
