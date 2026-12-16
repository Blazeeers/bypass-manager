//go:build perf && (linux || windows)

// Пакетный перф-прогон QR15: измеримые масштабы из GO-PLAN (холодный старт,
// 1000 запросов статуса, 20 конкурентных, 30 перезапусков, простой) и отклонения
// от ориентиров (15 МиБ idle, 300 мс старт, p95 ≤ 5 мс). Тяжёлый прогон —
// отдельный тег `perf`, не входит в дефолтный CI. Длительный прогон (2/8 часов,
// периодическая потеря клиента, 100 циклов worker) — тег `soak` (soak_test.go).
// Хелперы сборки/запуска/метрик — bench_helpers_test.go (тег perf || soak).
package system

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
)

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
