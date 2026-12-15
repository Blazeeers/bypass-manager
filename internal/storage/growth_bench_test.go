package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// rawJournal — журнал с n записями отмен, записанный одним файлом
// (сидирование без fsync на запись: замеряется чтение, не запись).
func rawJournal(t testing.TB, n int) *Journal {
	t.Helper()
	dir := t.TempDir()
	var buf []byte
	for i := range n {
		line, _ := json.Marshal(map[string]any{
			"operation_id": "op-" + strconv.Itoa(i),
			"method":       "jobs.cancel",
			"status":       "completed",
			"digest":       fmt.Sprintf("%064x", i),
		})
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "operations.jsonl"), buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return NewJournal(dir)
}

// BenchmarkFindOperation — поиск по ID при росте журнала (Q4-D01):
// линейный скан JSONL. Замеры для отчёта ADR.
func BenchmarkFindOperation(b *testing.B) {
	for _, n := range []int{1000, 10000, 100000} {
		b.Run(fmt.Sprintf("size-%d", n), func(b *testing.B) {
			j := rawJournal(b, n)
			target := "op-" + strconv.Itoa(n-1) // худший случай: последний
			b.ResetTimer()
			for b.Loop() {
				if _, err := j.FindOperation(target); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestFindOperationGrowthLatency — задержка поиска по ID при росте
// журнала (измерение для ADR, Q4-D01). Печатает таблицу в лог теста.
func TestFindOperationGrowthLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("измерение роста журнала")
	}
	for _, n := range []int{1000, 10000, 30000} {
		j := rawJournal(t, n)
		start := time.Now()
		const rounds = 10
		for i := range rounds {
			id := "op-" + strconv.Itoa(i%(n-1))
			if _, err := j.FindOperation(id); err != nil {
				t.Fatal(err)
			}
		}
		avg := time.Since(start) / rounds
		t.Logf("n=%d: средний поиск по ID %v", n, avg)
	}
}

// TestConcurrentReads — одновременные чтения журнала (Q4-D01): блокировка
// одна на все операции; пропускной способностью и задержкой не страдать.
func TestConcurrentReads(t *testing.T) {
	if testing.Short() {
		t.Skip("измерение конкурентных чтений")
	}
	j := rawJournal(t, 5000)
	var wg sync.WaitGroup
	start := time.Now()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 20 {
				if _, err := j.FindOperation("op-" + strconv.Itoa(i)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	t.Logf("4 горутины × 20 чтений журнала на 5000 записей: %v", time.Since(start))
}

// TestStartupTime — время запуска с журналом заданного объёма
// (NewServer не читает журнал целиком; чтение — ленивое).
func TestStartupTime(t *testing.T) {
	if testing.Short() {
		t.Skip("измерение времени запуска")
	}
	start := time.Now()
	j := rawJournal(t, 10000)
	// Имитация запуска: чтение журнала при восстановлении операций.
	if _, err := j.FindOperation("op-9999"); err != nil {
		t.Fatal(err)
	}
	t.Logf("запуск с журналом на 10000 записей (создание + один поиск): %v", time.Since(start))
}
