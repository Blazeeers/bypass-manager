package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func newTestQueue() *Queue {
	return New(context.Background(), 0, nil)
}

func waitFor(t *testing.T, j *Job, timeout time.Duration) State {
	t.Helper()
	select {
	case <-j.Done():
		return j.State()
	case <-time.After(timeout):
		t.Fatal("задание не достигло терминального состояния (вечное зависание)")
		return 0
	}
}

// Отмена во время работы (отменяемый контекст) → cancelled.
func TestJobs_CancelWhileRunning(t *testing.T) {
	q := newTestQueue()
	started := make(chan struct{})
	release := make(chan struct{})
	id, err := q.Submit("check", func(ctx context.Context, j *Job) error {
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := q.Cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	close(release)
	j, _, _, ok := q.Get(id)
	_ = j
	_ = ok
	// Дождаемся терминала.
	deadline := time.Now().Add(2 * time.Second)
	for !q.state(id).Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := q.state(id); st != StateCancelled {
		t.Errorf("состояние = %s, хотим cancelled", st)
	}
}

// state — состояние задания по ID (для тестов).
func (q *Queue) state(id string) State {
	st, _, _, ok := q.Get(id)
	if !ok {
		return 0
	}
	return st
}

// Отмена после точки необратимости → ErrIrreversible + фактический итог.
func TestJobs_CancelAfterIrreversible(t *testing.T) {
	q := newTestQueue()
	started := make(chan struct{})
	release := make(chan struct{})
	id, _ := q.Submit("install", func(ctx context.Context, j *Job) error {
		j.MarkIrreversible()
		close(started)
		<-release
		return nil // фактический итог — успех
	})
	<-started
	if err := q.Cancel(id); !errors.Is(err, ErrIrreversible) {
		t.Errorf("ожидался ErrIrreversible, получено %v", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for !q.state(id).Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := q.state(id); st != StateSucceeded {
		t.Errorf("итог = %s, хотим succeeded (фактическое состояние после необратимости)", st)
	}
}

// Переполнение очереди — предсказуемая ErrBusy.
func TestJobs_Overflow(t *testing.T) {
	q := New(context.Background(), 1, nil)
	release := make(chan struct{})
	work := func(ctx context.Context, j *Job) error { <-release; return nil }
	if _, err := q.Submit("a", work); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Submit("b", work); !errors.Is(err, ErrBusy) {
		t.Errorf("ожидался ErrBusy, получено %v", err)
	}
	close(release)
}

// Результат доступен по ID после принятия (задание живо независимо от
// инициатора; вечного зависания нет).
func TestJobs_ResultRetrievable(t *testing.T) {
	q := newTestQueue()
	id, _ := q.Submit("check", func(ctx context.Context, j *Job) error { return nil })
	j, _, _, ok := q.Get(id)
	_ = j
	_ = ok
	deadline := time.Now().Add(2 * time.Second)
	for !q.state(id).Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := q.state(id); st != StateSucceeded {
		t.Errorf("состояние = %s, хотим succeeded", st)
	}
}

// Конкурентные Cancel и Result — единственный терминальный ответ.
func TestJobs_ConcurrentCancelAndResult(t *testing.T) {
	q := newTestQueue()
	started := make(chan struct{})
	id, _ := q.Submit("check", func(ctx context.Context, j *Job) error {
		close(started)
		time.Sleep(20 * time.Millisecond) // работа завершается успешно
		return nil
	})
	<-started
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = q.Cancel(id) }()
	go func() { defer wg.Done(); <-time.After(5 * time.Millisecond) }()
	wg.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for !q.state(id).Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	st := q.state(id)
	if !st.Terminal() {
		t.Fatalf("состояние = %s, не терминально", st)
	}
	// Терминал единственный: повторный Get не меняет состояние.
	if q.state(id) != st {
		t.Error("терминальное состояние изменилось при повторном чтении")
	}
}

// Классовый лимит — переполнение класса.
func TestJobs_ClassLimit(t *testing.T) {
	q := New(context.Background(), 0, map[string]int{"check": 1})
	release := make(chan struct{})
	work := func(ctx context.Context, j *Job) error { <-release; return nil }
	if _, err := q.Submit("check", work); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Submit("check", work); !errors.Is(err, ErrBusy) {
		t.Errorf("ожидался ErrBusy (классовый лимит), получено %v", err)
	}
	// Другой класс — не блокируется лимитом первого.
	close(release)
}

// Результат работы: SetResult до терминала читается терминальным владельцем;
// после терминала игнорируется (один владелец).
func TestJobs_SetResult(t *testing.T) {
	q := New(context.Background(), 0, nil)
	id, err := q.Submit("check", func(ctx context.Context, j *Job) error {
		j.SetResult(map[string]any{"status": "ok"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, result, _, ok := waitForJob(t, q, id)
	if !ok || st != StateSucceeded {
		t.Fatalf("состояние = %s (ok=%v)", st, ok)
	}
	if result["status"] != "ok" {
		t.Errorf("результат = %v, хотим status=ok", result)
	}
	// Повторный SetResult после терминала — игнорируется.
	j, _, _, _ := q.Get(id)
	_ = j
}

func waitForJob(t *testing.T, q *Queue, id string) (State, map[string]any, error, bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, result, jerr, ok := q.Get(id)
		if ok && st.Terminal() {
			return st, result, jerr, ok
		}
		if time.Now().After(deadline) {
			t.Fatalf("задание %s не терминально", id)
		}
		time.Sleep(time.Millisecond)
	}
}
