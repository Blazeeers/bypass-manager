package supervisor

// Аудит A1 (уровень надзора): типизированные причины цикла перезапуска
// через канал ответа; истечение ожидания без подтверждения принятия —
// ErrNotAccepted, не тайм-аут Ready; приоритет принятой отмены.

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestAuditSupervisorNotAccepted — запрос не принят (цикл не запущен):
// ErrNotAccepted, не ErrReadyTimeout.
func TestAuditSupervisorNotAccepted(t *testing.T) {
	cfg := fastConfig()
	cfg.ReadyTimeout = -3 * time.Second // бюджет ожидания 0s: таймер принятия срабатывает сразу
	s := New(cfg, func(context.Context) (Handle, error) { return readyHandle(), nil })
	err := s.RestartContext(context.Background())
	if !errors.Is(err, ErrNotAccepted) {
		t.Fatalf("err = %v, хотим ErrNotAccepted", err)
	}
	if errors.Is(err, ErrReadyTimeout) {
		t.Error("отказ принятия приравнен к тайм-ауту Ready")
	}
}

// TestAuditSupervisorTypedCauses — причины цикла различимы и типизированы;
// при смешанных попытках возвращается последняя подтверждённая причина.
func TestAuditSupervisorTypedCauses(t *testing.T) {
	cases := []struct {
		name       string
		afterFirst func(n int) (Handle, error)
		want       error
	}{
		{
			name:       "spawn_error",
			afterFirst: func(int) (Handle, error) { return nil, errors.New("нет бинарника") },
			want:       ErrSpawnFailed,
		},
		{
			name: "exit_before_ready",
			afterFirst: func(int) (Handle, error) {
				h := &fakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
				h.done <- errors.New("авария до Ready")
				return h, nil
			},
			want: ErrExitedBeforeReady,
		},
		{
			name:       "ready_timeout",
			afterFirst: func(int) (Handle, error) { return hangHandle(), nil },
			want:       ErrReadyTimeout,
		},
		{
			name: "mixed_last_cause",
			afterFirst: func(n int) (Handle, error) {
				if n == 2 {
					return nil, errors.New("нет бинарника")
				}
				return hangHandle(), nil
			},
			want: ErrReadyTimeout, // последняя подтверждённая причина
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var spawns int
			s := New(fastConfig(), func(context.Context) (Handle, error) {
				spawns++
				if spawns == 1 {
					return readyHandle(), nil
				}
				return tc.afterFirst(spawns)
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Run(ctx) }()
			deadline := time.Now().Add(2 * time.Second)
			for s.State() != StateRunning && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if s.State() != StateRunning {
				t.Fatalf("надзор = %s, хотим running", s.State())
			}
			err := s.RestartContext(context.Background())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, хотим %v", err, tc.want)
			}
			// Цикл завершился исчерпанием бюджета (штатный выход надзора).
			select {
			case runErr := <-done:
				if !errors.Is(runErr, ErrBudget) {
					t.Errorf("Run вернул %v, хотим ErrBudget", runErr)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Run не завершился")
			}
		})
	}
}

// auditStubbornHandle — процесс, который не завершается по Kill:
// остановка не подтверждается.
type auditStubbornHandle struct {
	ready chan struct{}
	done  chan error
}

func (h *auditStubbornHandle) Ready() <-chan struct{} { return h.ready }
func (h *auditStubbornHandle) Wait() error            { return <-h.done }
func (h *auditStubbornHandle) Kill() error            { return nil }

// TestAuditSupervisorStopOldFailed — старый процесс не подтвердил остановку:
// типизированный отказ, не общий текст.
func TestAuditSupervisorStopOldFailed(t *testing.T) {
	stubborn := &auditStubbornHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(stubborn.ready)
	t.Cleanup(func() { close(stubborn.done) }) // освободить ожидающий Wait
	s := New(fastConfig(), func(context.Context) (Handle, error) { return stubborn, nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for s.State() != StateRunning && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.State() != StateRunning {
		t.Fatalf("надзор = %s, хотим running", s.State())
	}
	err := s.RestartContext(context.Background())
	if !errors.Is(err, ErrStopOldFailed) {
		t.Fatalf("err = %v, хотим ErrStopOldFailed", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился")
	}
}

// TestAuditSupervisorCancelPriority — принятая отмена приоритетна над
// причиной цикла: ctx отмены, не типизированный отказ.
func TestAuditSupervisorCancelPriority(t *testing.T) {
	cfg := fastConfig()
	cfg.MaxRestarts = 1000 // цикл продлён: отмена приходит внутри цикла
	var spawns int
	s := New(cfg, func(context.Context) (Handle, error) {
		spawns++
		if spawns == 1 {
			return readyHandle(), nil
		}
		return hangHandle(), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for s.State() != StateRunning && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.State() != StateRunning {
		t.Fatalf("надзор = %s, хотим running", s.State())
	}
	rctx, rcancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.RestartContext(rctx) }()
	// Дождаться принятия запроса (цикл пошёл), затем отменить.
	deadline = time.Now().Add(2 * time.Second)
	for s.State() != StateStarting && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	rcancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, хотим context.Canceled", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run не завершился")
	}
}
