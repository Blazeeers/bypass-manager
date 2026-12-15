package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestWorkerHelper — точка входа помощника (re-exec тестового бинарника).
// Режим задаётся переменной среды WORKER_TEST_MODE; вне маркера тест
// пропускается.
func TestWorkerHelper(t *testing.T) {
	mode := os.Getenv("WORKER_TEST_MODE")
	if mode == "" {
		t.Skip("не помощник worker")
	}
	runWorkerHelper(mode)
}

func runWorkerHelper(mode string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 4096), 1024*1024)
	send := func(m map[string]any) {
		b, _ := json.Marshal(m)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	readRun := func() map[string]any {
		var m map[string]any
		if in.Scan() {
			_ = json.Unmarshal(in.Bytes(), &m)
		}
		return m
	}
	// os.Exit в конце каждого режима: фреймворк тестов не должен писать
	// «PASS» в stdout — это канал протокола worker'а.
	switch mode {
	case "ok":
		send(map[string]any{"type": TypeReady, "v": ProtocolVersion})
		m := readRun()
		// Эхо задания — тот же результат, что in-process diag (C06.1).
		send(map[string]any{"type": TypeResult, "launch_id": m["launch_id"],
			"report": map[string]any{"status": "ok", "echo": m["task"]}})
		for in.Scan() {
		} // ждём закрытия stdin (shutdown)
		os.Exit(0)
	case "no-ready":
		for in.Scan() {
		} // ничего не шлём — рукопожатие не наступает
		os.Exit(0)
	case "bad-frame":
		_, _ = os.Stdout.Write([]byte("{not json\n"))
		for in.Scan() {
		}
		os.Exit(0)
	case "extra-result":
		send(map[string]any{"type": TypeReady, "v": ProtocolVersion})
		m := readRun()
		send(map[string]any{"type": TypeResult, "launch_id": m["launch_id"],
			"report": map[string]any{"n": 1}})
		send(map[string]any{"type": TypeResult, "launch_id": m["launch_id"],
			"report": map[string]any{"n": 2}})
		for in.Scan() {
		}
		os.Exit(0)
	case "hang":
		send(map[string]any{"type": TypeReady, "v": ProtocolVersion})
		_ = readRun()
		// Висим навсегда — Runner обязан убить по пределу. НЕ select{}:
		// select{} во всех гортинах сна ловится deadlock-детектором
		// рантайма (exit 2), и помощник умирал бы сам, не дождавшись
		// предела; таймер держит рантайм бодрствующим.
		time.Sleep(100 * 365 * 24 * time.Hour)
	case "crash":
		send(map[string]any{"type": TypeReady, "v": ProtocolVersion})
		_ = readRun()
		os.Exit(1) // авария после рукопожатия
	}
}

func helperRunner(mode string, runTimeout time.Duration) *Runner {
	return NewRunner(Options{
		BinPath: os.Args[0],
		// -test.run: помощник выполняет только TestWorkerHelper (иначе
		// фреймворк прогнал бы весь набор и испортил stdout протокола).
		BinArgs:      []string{"-test.run=TestWorkerHelper"},
		Env:          []string{"WORKER_TEST_MODE=" + mode},
		ReadyTimeout: time.Second,
		RunTimeout:   runTimeout,
		// Зависший помощник не завершается сам: shutdown убивает его по
		// пределу; короткий предел, чтобы Run вернулся быстро.
		ShutdownTimeout: 500 * time.Millisecond,
		StderrLimit:     4096,
		Generation:      7,
	})
}

func TestWorker_OK(t *testing.T) {
	r := helperRunner("ok", 2*time.Second)
	rep, err := r.Run(context.Background(), "launch-1", map[string]any{"q": 1})
	if err != nil {
		t.Fatalf("ok-режим: %v", err)
	}
	if rep.LaunchID != "launch-1" {
		t.Errorf("launch_id = %s", rep.LaunchID)
	}
	if rep.Data["status"] != "ok" {
		t.Errorf("report = %v", rep.Data)
	}
}

func TestWorker_NoReady(t *testing.T) {
	r := helperRunner("no-ready", time.Second)
	if _, err := r.Run(context.Background(), "l", nil); err == nil {
		t.Fatal("ожидалась ошибка рукопожатия")
	}
}

func TestWorker_BadFrame(t *testing.T) {
	r := helperRunner("bad-frame", time.Second)
	if _, err := r.Run(context.Background(), "l", nil); err == nil {
		t.Fatal("ожидалась ошибка на битом кадре")
	}
}

func TestWorker_ExtraResult(t *testing.T) {
	// Лишний Result: принимается первый, Runner не зависает и не падает.
	r := helperRunner("extra-result", 2*time.Second)
	rep, err := r.Run(context.Background(), "l", nil)
	if err != nil {
		t.Fatalf("extra-result: %v", err)
	}
	if rep.Data["n"] != float64(1) {
		t.Errorf("ожидался первый Result (n=1), получен %v", rep.Data)
	}
}

func TestWorker_Hang(t *testing.T) {
	// Зависание после Ready: Runner обязан завершиться по пределу задания.
	r := helperRunner("hang", 500*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		_, err := r.Run(context.Background(), "l", nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("ожидалась ошибка предела задания")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Runner не завершился на зависшем worker (утечка процесса)")
	}
}

func TestWorker_Crash(t *testing.T) {
	// Авария worker'а: ошибка, без паники; Runner чистит процесс.
	r := helperRunner("crash", 2*time.Second)
	if _, err := r.Run(context.Background(), "l", nil); err == nil {
		t.Fatal("ожидалась ошибка аварии worker'а")
	}
}

func TestWorker_CtxCancel(t *testing.T) {
	// Отмена контекста во время задания — мягкая остановка с ошибкой.
	r := helperRunner("hang", 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	if _, err := r.Run(ctx, "l", nil); err == nil {
		t.Fatal("ожидалась ошибка отмены")
	}
}

func TestWorker_ReusableAfterFailure(t *testing.T) {
	// После аварии Runner пригоден к повторному использованию (нет утечки).
	r := helperRunner("crash", 2*time.Second)
	if _, err := r.Run(context.Background(), "l1", nil); err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if _, err := r.Run(context.Background(), "l2", nil); err == nil {
		t.Fatal("ожидалась ошибка и повторно")
	}
}
