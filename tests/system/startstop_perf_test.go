//go:build perf && (linux || windows)

// Измерение базовой реакции Start/Stop для карты Start (PR 01, этап 0):
// p50/p95/p99 и число прогонов через реальный бинарник и IPC; отдельно —
// длительность отказа start при зависшем worker (надзор по умолчанию).
// Тяжёлый прогон — тег `perf`, не входит в дефолтный CI. Хелперы —
// bench_helpers_test.go.
package system

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// TestPerfStartStopLatency — p50/p95/p99 connection.start/stop через IPC
// (реальный демон, реальный worker-процесс), число прогонов и условия замера.
func TestPerfStartStopLatency(t *testing.T) {
	bin := perfBin(t)
	dir := t.TempDir()
	cmd, c, cold := perfStart(t, bin, dir)
	// Дерево процессов: дочерние worker-процессы держат exe до завершения
	// TempDir-очистки.
	t.Cleanup(func() {
		if cmd.Process != nil {
			pid := fmt.Sprintf("%d", cmd.Process.Pid)
			if runtime.GOOS == "windows" {
				_ = exec.Command("taskkill", "/T", "/F", "/PID", pid).Run()
			} else {
				_ = exec.Command("kill", "-TERM", "-"+pid).Run()
			}
		}
	})
	t.Logf("условия: ОС=%s/%s Go=%s CPU=%d холодный старт=%v", runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU(), cold)
	if sha, err := exec.Command("git", "rev-parse", "HEAD").Output(); err == nil {
		t.Logf("SHA=%s", strings.TrimSpace(string(sha)))
	}
	point := seedProfile(t, c, dir)
	defer point.Close()
	// Дедлайн щедрый: замер отдельно на каждый вызов, внутренние бюджеты
	// операций — в демоне.
	c.SetDeadline(time.Now().Add(5 * time.Minute))

	// Число циклов: по умолчанию 20; BYPASS_PERF_CYCLES — для прогона M17
	// (100 циклов Start/Stop).
	cycles := 20
	if v := os.Getenv("BYPASS_PERF_CYCLES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cycles = n
		}
	}
	startSamples := make([]time.Duration, 0, cycles)
	stopSamples := make([]time.Duration, 0, cycles)
	rev := 4 // после seed: patch->1, apply->2, catalog->3, select->4
	for i := 0; i < cycles; i++ {
		s := time.Now()
		start := callOK(t, c, "connection.start", map[string]any{
			"operation_id":        fmt.Sprintf("lat-start-%d", i),
			"expected_config_rev": rev,
		})
		startSamples = append(startSamples, time.Since(s))
		rev = revOfMap(t, start)
		s = time.Now()
		stop := callOK(t, c, "connection.stop", map[string]any{
			"operation_id":        fmt.Sprintf("lat-stop-%d", i),
			"expected_config_rev": rev,
		})
		stopSamples = append(stopSamples, time.Since(s))
		rev = revOfMap(t, stop)
	}
	p50, p95, p99 := perfPercentiles(t, "start", startSamples)
	t.Logf("connection.start ×%d: p50=%v p95=%v p99=%v", cycles, p50, p95, p99)
	p50, p95, p99 = perfPercentiles(t, "stop", stopSamples)
	t.Logf("connection.stop ×%d: p50=%v p95=%v p99=%v", cycles, p50, p95, p99)
}

// TestPerfHungWorkerStart — длительность отказа start при зависшем worker
// (надзор по умолчанию: ReadyTimeout 5s, бюджет 3): пользовательский итог
// приходит по тайм-ауту ожидания подтверждения (RestartContext), не дожидаясь
// исчерпания бюджета надзора.
func TestPerfHungWorkerStart(t *testing.T) {
	t.Logf("условия: ОС=%s/%s Go=%s CPU=%d", runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU())
	const runs = 3
	samples := make([]time.Duration, 0, runs)
	for i := 0; i < runs; i++ {
		dir := t.TempDir()
		s, err := daemon.NewServer(dir)
		if err != nil {
			t.Fatal(err)
		}
		var first atomic.Bool
		s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
			if first.CompareAndSwap(false, true) {
				h := &perfReadyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
				close(h.ready)
				return h, nil
			}
			return &perfHangHandle{ready: make(chan struct{}), done: make(chan error, 1)}, nil
		})
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		c, err := client.Dial(dir)
		if err != nil {
			s.Stop()
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, e := c.Hello("perf", "1", "commands", c.Token(dir)); e != nil {
			c.Close()
			s.Stop()
			t.Fatal(e)
		}
		point := seedProfile(t, c, dir)
		defer point.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		start := time.Now()
		_, e := c.Call("connection.start", map[string]any{
			"operation_id":        fmt.Sprintf("hung-%d", i),
			"expected_config_rev": 4,
		})
		elapsed := time.Since(start)
		samples = append(samples, elapsed)
		t.Logf("прогон %d: %v (итог: %v)", i, elapsed, e)
		c.Close()
		s.Stop()
	}
	p50, p95, p99 := perfPercentiles(t, "зависший worker", samples)
	t.Logf("отказ start при зависшем worker ×%d: p50=%v p95=%v p99=%v", runs, p50, p95, p99)
}

// perfReadyHandle — worker с мгновенной готовностью.
type perfReadyHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *perfReadyHandle) Ready() <-chan struct{} { return h.ready }
func (h *perfReadyHandle) Wait() error            { return <-h.done }
func (h *perfReadyHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

// perfHangHandle — worker, который никогда не готов.
type perfHangHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *perfHangHandle) Ready() <-chan struct{} { return h.ready }
func (h *perfHangHandle) Wait() error            { return <-h.done }
func (h *perfHangHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

// seedProfile настраивает профиль и возвращает живую контрольную точку:
// исполнитель подтверждает путь probe-запросом, точка должна остаться
// доступна до конца замеров.
func seedProfile(t *testing.T, c *client.Client, dir string) *httptest.Server {
	t.Helper()
	callOK(t, c, "settings.patch", map[string]any{
		"operation_id": "seed-settings",
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
			"catalog":  map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": 0,
	})
	callOK(t, c, "profiles.apply", map[string]any{
		"operation_id": "seed-profile", "profile_id": "default", "expected_config_rev": 1,
	})
	point := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	src := filepath.Join(dir, "catalog-src.json")
	if err := os.WriteFile(src, []byte(fmt.Sprintf(`{"rev":2,"nodes":[{"id":"node-a","name":"Node A","endpoint":"%s"}]}`, point.Listener.Addr())), 0o600); err != nil {
		t.Fatal(err)
	}
	upd := callOK(t, c, "catalog.update", map[string]any{
		"operation_id": "seed-endpoint", "expected_config_rev": 2, "source": src,
	})
	jobID, _ := upd["job_id"].(string)
	for i := 0; i < 100; i++ {
		j := callOK(t, c, "jobs.get", map[string]any{"job_id": jobID})
		if st, _ := j["state"].(string); st == "succeeded" || st == "failed" {
			if st != "succeeded" {
				t.Fatal("seed catalog.update:", j)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	callOK(t, c, "connection.select", map[string]any{
		"operation_id": "seed-node", "node_id": "node-a", "expected_config_rev": 3, "catalog_rev": 2,
	})
	return point
}

func callOK(t *testing.T, c *client.Client, method string, params map[string]any) map[string]any {
	t.Helper()
	out, e := c.Call(method, params)
	if e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	return out
}

func revOfMap(t *testing.T, out map[string]any) int {
	t.Helper()
	v, ok := out["config_rev"]
	if !ok {
		t.Fatalf("config_rev отсутствует: %v", out)
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			t.Fatalf("config_rev: %v", err)
		}
		return int(i)
	}
	t.Fatalf("config_rev: %T %v", v, v)
	return 0
}
