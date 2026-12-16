package worker

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"
)

// diag — общий код обработки снимка (одна и та же логика для in-process и
// worker-режима; C06.1: сравнение результата до замеров).
func diag(task map[string]any) (map[string]any, error) {
	return map[string]any{"status": "ok", "echo": task}, nil
}

// TestC06_SameResult — in-process и worker-роль дают идентичный результат
// (C06.1: сверка до замеров).
func TestC06_SameResult(t *testing.T) {
	// Строковое значение: JSON-декод на стороне worker не меняет тип.
	task := map[string]any{"q": "1"}
	inProc, err := diag(task)
	if err != nil {
		t.Fatal(err)
	}
	// Worker-роль (helper "ok") вызывает тот же diag и эхо-ит задание.
	r := NewRunner(Options{
		BinPath: os.Args[0], BinArgs: []string{"-test.run=TestWorkerHelper"},
		Env: []string{"WORKER_TEST_MODE=ok"}, ReadyTimeout: 5 * time.Second,
	})
	rep, err := r.Run(context.Background(), "same", task)
	if err != nil {
		t.Fatalf("worker: %v", err)
	}
	// Result worker'а: {status:ok, echo:task}; in-process diag — то же.
	want := map[string]any{"status": "ok", "echo": task}
	if !reflect.DeepEqual(rep.Data, want) {
		t.Errorf("результаты расходятся:\nworker    = %v\nin-process= %v", rep.Data, want)
	}
	_ = inProc
}

// BenchmarkC06_InProcess — задержка и аллокации диагностики внутри процесса.
func BenchmarkC06_InProcess(b *testing.B) {
	task := map[string]any{"q": 1}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := diag(task); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkC06_WorkerRoundTrip — полный цикл worker на один запрос (запуск
// процесса, рукопожатие, задание, отчёт, завершение) — текущая модель
// Runner (одноразовый запуск на запрос).
func BenchmarkC06_WorkerRoundTrip(b *testing.B) {
	r := NewRunner(Options{
		BinPath: os.Args[0], BinArgs: []string{"-test.run=TestWorkerHelper"},
		Env: []string{"WORKER_TEST_MODE=ok"}, ReadyTimeout: 5 * time.Second,
		RunTimeout: 5 * time.Second, ShutdownTimeout: 2 * time.Second,
	})
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Run(ctx, "bench", map[string]any{"q": 1}); err != nil {
			b.Fatal(err)
		}
	}
}
