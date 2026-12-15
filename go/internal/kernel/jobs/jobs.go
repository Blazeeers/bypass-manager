// Package jobs — очередь длительных заданий и отмена (карточка D06).
//
// Состояния: queued, running, cancelling, cancelled, succeeded, failed,
// needs_reconciliation. Лимиты на профиль и класс операции; переполнение —
// предсказуемая ошибка. Принятая работа получает собственный контекст от
// службы и устойчивый ID. Терминальный результат пишет один владелец.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// State — состояние задания.
type State int

const (
	StateQueued State = iota
	StateRunning
	StateCancelling
	StateCancelled
	StateSucceeded
	StateFailed
	StateNeedsReconciliation
)

func (s State) String() string {
	switch s {
	case StateQueued:
		return "queued"
	case StateRunning:
		return "running"
	case StateCancelling:
		return "cancelling"
	case StateCancelled:
		return "cancelled"
	case StateSucceeded:
		return "succeeded"
	case StateFailed:
		return "failed"
	case StateNeedsReconciliation:
		return "needs_reconciliation"
	}
	return "unknown"
}

// Terminal — является ли состояние терминальным (итог сохранён).
func (s State) Terminal() bool {
	switch s {
	case StateCancelled, StateSucceeded, StateFailed, StateNeedsReconciliation:
		return true
	}
	return false
}

// ErrBusy — переполнение очереди (предсказуемая ошибка, не неограниченная).
var ErrBusy = errors.New("jobs: очередь переполнена")

// ErrIrreversible — отмена после точки необратимости: показывается фактическое
// состояние, задание не отменяется.
var ErrIrreversible = errors.New("jobs: точка необратимости пройдена")

// ErrNotFound — задание не найдено.
var ErrNotFound = errors.New("jobs: задание не найдено")

// Job — задание очереди.
type Job struct {
	ID    string
	Class string

	mu           sync.Mutex
	state        State
	result       map[string]any
	err          error
	irreversible bool
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{} // закрывается при терминальном состоянии
	terminalSet  bool
}

// MarkIrreversible помечает: точка необратимости пройдена (отмена невозможна,
// показывается фактический итог).
func (j *Job) MarkIrreversible() {
	j.mu.Lock()
	j.irreversible = true
	j.mu.Unlock()
}

// SetResult — результат работы (например, отчёт worker'а); читается
// терминальным владельцем при завершении. После терминального состояния
// игнорируется: терминальный результат пишет один владелец.
func (j *Job) SetResult(result map[string]any) {
	j.mu.Lock()
	if !j.terminalSet {
		j.result = result
	}
	j.mu.Unlock()
}

// State — текущее состояние.
func (j *Job) State() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state
}

// Done — канал терминального состояния (закрывается один раз).
func (j *Job) Done() <-chan struct{} { return j.done }

// setTerminal — единственный владелец терминального состояния (один раз).
func (j *Job) setTerminal(st State, result map[string]any, err error) {
	j.mu.Lock()
	if j.terminalSet {
		j.mu.Unlock()
		return // терминальный результат пишет один владелец
	}
	j.terminalSet = true
	j.state = st
	j.result = result
	j.err = err
	close(j.done)
	j.mu.Unlock()
}

// Queue — очередь заданий с лимитами и устойчивыми ID.
type Queue struct {
	mu         sync.Mutex
	jobs       map[string]*Job
	serviceCtx context.Context
	maxQueued  int
	byClass    map[string]int
	classLimit map[string]int
	nextID     int
}

// New создаёт очередь: контекст службы (родительский для заданий), лимит
// очереди и лимиты по классам.
func New(serviceCtx context.Context, maxQueued int, classLimit map[string]int) *Queue {
	if serviceCtx == nil {
		serviceCtx = context.Background()
	}
	return &Queue{
		jobs: map[string]*Job{}, serviceCtx: serviceCtx,
		maxQueued: maxQueued, byClass: map[string]int{}, classLimit: classLimit,
	}
}

// Submit принимает длительную работу: устойчивый ID, собственный контекст от
// службы. Переполнение (очередь или класс) — ErrBusy (без неограниченной
// очереди ожидающих).
func (q *Queue) Submit(class string, work func(ctx context.Context, j *Job) error) (string, error) {
	q.mu.Lock()
	queued := 0
	for _, j := range q.jobs {
		if !j.State().Terminal() {
			queued++
		}
	}
	if q.maxQueued > 0 && queued >= q.maxQueued {
		q.mu.Unlock()
		return "", ErrBusy
	}
	if lim, ok := q.classLimit[class]; ok && q.byClass[class] >= lim {
		q.mu.Unlock()
		return "", ErrBusy
	}
	q.nextID++
	id := fmt.Sprintf("job-%d", q.nextID)
	ctx, cancel := context.WithCancel(q.serviceCtx)
	j := &Job{ID: id, Class: class, state: StateQueued, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	q.jobs[id] = j
	q.byClass[class]++
	q.mu.Unlock()

	go func() {
		j.mu.Lock()
		if ctx.Err() != nil {
			j.mu.Unlock()
			j.setTerminal(StateCancelled, nil, ctx.Err())
			q.mu.Lock()
			q.byClass[class]--
			q.mu.Unlock()
			return
		}
		j.state = StateRunning
		j.mu.Unlock()
		defer cancel()
		err := work(ctx, j)
		// Терминальный результат — один владелец (горутина работы); результат
		// работы забирается здесь (SetResult до терминального состояния).
		j.mu.Lock()
		result := j.result
		j.mu.Unlock()
		switch {
		case err == nil:
			j.setTerminal(StateSucceeded, result, nil)
		case errors.Is(err, context.Canceled) && !j.isIrreversible():
			j.setTerminal(StateCancelled, result, err)
		case j.isIrreversible():
			// После точки необратимости — фактический итог (нужна сверка при
			// неопределённости).
			if err != nil {
				j.setTerminal(StateNeedsReconciliation, result, err)
			} else {
				j.setTerminal(StateSucceeded, result, nil)
			}
		default:
			j.setTerminal(StateFailed, result, err)
		}
		q.mu.Lock()
		q.byClass[class]--
		q.mu.Unlock()
	}()
	return id, nil
}

func (j *Job) isIrreversible() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.irreversible
}

// Cancel сохраняет намерение до отправки Cancel: queued → cancelled сразу;
// running (не необратимое) → cancelling + отмена контекста; после точки
// необратимости → ErrIrreversible (фактическое состояние).
func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	j, ok := q.jobs[id]
	q.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state.Terminal() {
		return nil
	}
	if j.irreversible {
		return ErrIrreversible
	}
	if j.state == StateRunning {
		j.state = StateCancelling
	}
	j.cancel()
	return nil
}

// Get — состояние и итог задания по ID (результат доступен после обрыва
// канала инициатора: задание живо в очереди).
func (q *Queue) Get(id string) (State, map[string]any, error, bool) {
	q.mu.Lock()
	j, ok := q.jobs[id]
	q.mu.Unlock()
	if !ok {
		return 0, nil, nil, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state, j.result, j.err, true
}

// Len — число заданий в очереди (для тестов).
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

// List возвращает снимки от новых задач к старым, без данных результата.
func (q *Queue) List(state string, limit int64) []any {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []any{}
	for n := q.nextID; n > 0; n-- {
		id := fmt.Sprintf("job-%d", n)
		if q.jobs[id] == nil {
			continue
		}
		st := q.jobs[id].State().String()
		if state != "" && state != st {
			continue
		}
		out = append(out, map[string]any{"job_id": id, "state": st})
		if int64(len(out)) == limit {
			break
		}
	}
	return out
}
