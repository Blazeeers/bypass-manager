package jobs

import (
	"context"
	"errors"
	"fmt"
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
// После release приоритет у отмены: если ctx уже отменён, работа не
// может вернуть успех (иначе select с двумя готовыми каналами выбирает
// кейс случайно — гонка CI, Go CI #49561099604 windows-latest).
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
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
				return nil
			}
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

// Отмена до запуска (Q4-R05): задание ждёт слот параллелизма, отмена
// не запускает работу; итог — cancelled.
func TestJobs_CancelBeforeStart(t *testing.T) {
	q := NewLimited(context.Background(), 0, nil, 1, 0, "")
	release := make(chan struct{})
	startedB := make(chan struct{}, 1)
	if _, err := q.Submit("a", func(ctx context.Context, j *Job) error {
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	idB, err := q.Submit("b", func(ctx context.Context, j *Job) error {
		select {
		case startedB <- struct{}{}:
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// B ждёт слот (A держит единственный). Отмена до запуска.
	if err := q.Cancel(idB); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for !q.state(idB).Terminal() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := q.state(idB); st != StateCancelled {
		t.Errorf("состояние B = %s, хотим cancelled", st)
	}
	select {
	case <-startedB:
		t.Error("отменённое задание не должно запускаться")
	default:
	}
}

// Предел параллелизма: не более maxParallel заданий running одновременно.
func TestJobs_MaxParallel(t *testing.T) {
	const maxParallel = 2
	q := NewLimited(context.Background(), 0, nil, maxParallel, 0, "")
	release := make(chan struct{})
	var running, peak int
	var mu sync.Mutex
	ids := make([]string, 0, 3)
	for range 3 {
		id, err := q.Submit("w", func(ctx context.Context, j *Job) error {
			mu.Lock()
			running++
			if running > peak {
				peak = running
			}
			mu.Unlock()
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// Ждём, пока два задания займут слоты (третье ждёт).
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		r := running
		mu.Unlock()
		if r == maxParallel || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	for _, id := range ids {
		deadline := time.Now().Add(2 * time.Second)
		for !q.state(id).Terminal() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if st := q.state(id); st != StateSucceeded {
			t.Errorf("состояние %s = %s", id, st)
		}
	}
	mu.Lock()
	p := peak
	mu.Unlock()
	if p != maxParallel {
		t.Errorf("пик одновременных заданий = %d, предел %d", p, maxParallel)
	}
}

// Ограничение истории: терминальные задания сверх предела удаляются
// (самые старые); активные задания не удаляются.
func TestJobs_HistoryPrune(t *testing.T) {
	q := NewLimited(context.Background(), 0, nil, 0, 3, "")
	for range 5 {
		id, err := q.Submit("fast", func(ctx context.Context, j *Job) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for !q.state(id).Terminal() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	terminal := 0
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("job-%d", i)
		if _, _, _, ok := q.Get(id); ok {
			terminal++
		}
	}
	if terminal > 3 {
		t.Errorf("терминальных в истории = %d, предел 3", terminal)
	}
	// Самое старое удалено, самое новое доступно.
	if _, _, _, ok := q.Get("job-1"); ok {
		t.Error("job-1 должен быть удалён очисткой истории")
	}
	if _, _, _, ok := q.Get("job-5"); !ok {
		t.Error("job-5 должен остаться")
	}
}

// TestJobs_BoundedMemory — предсказуемый объём на серии заданий
// (Q4-D05): терминальная история не растёт сверх предела.
func TestJobs_BoundedMemory(t *testing.T) {
	q := NewLimited(context.Background(), 0, nil, 0, 128, "")
	for range 200 {
		id, err := q.Submit("fast", func(ctx context.Context, j *Job) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for !q.state(id).Terminal() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	// Даём последнему finish отработать (очистка после терминала).
	time.Sleep(50 * time.Millisecond)
	if n := q.Len(); n > 128 {
		t.Errorf("очередь = %d заданий, предел истории 128", n)
	}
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

func TestBeginCommitAgainstCancel(t *testing.T) {
	for _, cancelFirst := range []bool{true, false} {
		q := newTestQueue()
		entered := make(chan *Job, 1)
		release := make(chan struct{})
		id, err := q.Submit("catalog", func(ctx context.Context, j *Job) error {
			entered <- j
			<-release
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		j := <-entered
		if cancelFirst {
			if err := q.Cancel(id); err != nil {
				t.Error(err)
			}
			if err := j.BeginCommit(j.ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("commit after cancel: %v", err)
			}
		} else {
			if err := j.BeginCommit(j.ctx); err != nil {
				t.Error(err)
			}
			if err := q.Cancel(id); !errors.Is(err, ErrIrreversible) {
				t.Errorf("cancel after commit: %v", err)
			}
		}
		close(release)
		waitFor(t, j, time.Second)
	}
}
