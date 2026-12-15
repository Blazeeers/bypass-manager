package daemon

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// TestDaemonNoGoroutineLeak — после Start/Stop горутины демона завершаются
// (Q4-T02: горутины и дескрипторы; допуск — фоновые goroutines тестового
// рантайма).
func TestDaemonNoGoroutineLeak(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	before := runtime.NumGoroutine()
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	// Немного работы: снимок и список заданий.
	if _, e := s.dispatch("state.get", nil); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("jobs.list", nil); e != nil {
		t.Fatal(e)
	}
	s.Stop()
	// Горутины затухают: accept, надзор, spawn, Wait.
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+5 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Errorf("горутин до Start=%d после Stop=%d (допуск +5)", before, after)
	}
}

// BenchmarkDispatchLatency — задержка диспетчеризации (Q4-T03): снимок
// состояния и список заданий.
func BenchmarkDispatchLatency(b *testing.B) {
	s, err := NewServer(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Run("state.get", func(b *testing.B) {
		for b.Loop() {
			if _, e := s.dispatch("state.get", nil); e != nil {
				b.Fatal(e)
			}
		}
	})
	b.Run("jobs.list", func(b *testing.B) {
		for b.Loop() {
			if _, e := s.dispatch("jobs.list", nil); e != nil {
				b.Fatal(e)
			}
		}
	})
	b.Run("settings.get", func(b *testing.B) {
		for b.Loop() {
			if _, e := s.dispatch("settings.get", nil); e != nil {
				b.Fatal(e)
			}
		}
	})
}
