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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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

// JobObserver — уведомление об изменении состояния задания (ID, класс,
// состояние). Вызывается вне блокировок очереди.
type JobObserver func(id, class string, st State)

// JobProgress — уведомление о прогрессе задания (ID, выполнено, всего).
type JobProgress func(id string, done, total int)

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
	progress     JobProgress // отчёт о прогрессе (устанавливается при Submit)
}

// ReportProgress — отчёт о прогрессе (наблюдатель, если установлен).
func (j *Job) ReportProgress(done, total int) {
	if j.progress != nil {
		j.progress(j.ID, done, total)
	}
}

// BeginCommit атомарно решает гонку с Queue.Cancel. Контекст включает срок задания.
func (j *Job) BeginCommit(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ctx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	j.irreversible = true
	return nil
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
	// slots — семафор параллелизма (0 — без ограничения);
	// maxHistory — предел хранимой терминальной истории (0 — без очистки).
	slots      chan struct{}
	maxHistory int
	observer   JobObserver
	progressFn JobProgress
	idPrefix   string
}

// SetObserver устанавливает наблюдатель состояний (до Submit).
func (q *Queue) SetObserver(fn JobObserver) {
	q.mu.Lock()
	q.observer = fn
	q.mu.Unlock()
}

// SetProgress устанавливает наблюдатель прогресса: применяется к заданием
// очереди и к новым заданиям.
func (q *Queue) SetProgress(fn JobProgress) {
	q.mu.Lock()
	q.progressFn = fn
	for _, j := range q.jobs {
		j.mu.Lock()
		j.progress = fn
		j.mu.Unlock()
	}
	q.mu.Unlock()
}

// New создаёт очередь: контекст службы (родительский для заданий), лимит
// очереди и лимиты по классам. Параллелизм и история — без ограничений.
func New(serviceCtx context.Context, maxQueued int, classLimit map[string]int) *Queue {
	return NewLimited(serviceCtx, maxQueued, classLimit, 0, 0, "")
}

// NewLimited создаёт очередь с пределом параллелизма (maxParallel одновременных
// заданий; 0 — без ограничения) и хранимой терминальной истории (maxHistory
// последних терминальных заданий; 0 — без очистки). Активные задания и
// намерения отмены очистке не подлежат. idPrefix — префикс job_id:
// идентификаторы разных экземпляров службы не совпадают даже после
// перезапуска (нумерация начинается заново).
func NewLimited(serviceCtx context.Context, maxQueued int, classLimit map[string]int, maxParallel, maxHistory int, idPrefix string) *Queue {
	if serviceCtx == nil {
		serviceCtx = context.Background()
	}
	q := &Queue{
		jobs: map[string]*Job{}, serviceCtx: serviceCtx,
		maxQueued: maxQueued, byClass: map[string]int{}, classLimit: classLimit,
		maxHistory: maxHistory, idPrefix: idPrefix,
	}
	if maxParallel > 0 {
		q.slots = make(chan struct{}, maxParallel)
	}
	return q
}

// jobID — идентификатор задания с префиксом экземпляра.
func (q *Queue) jobID(n int) string {
	if q.idPrefix != "" {
		return q.idPrefix + "-job-" + strconv.Itoa(n)
	}
	return "job-" + strconv.Itoa(n)
}

// Submit принимает длительную работу: устойчивый ID, собственный контекст от
// службы. Переполнение (очередь или класс) — ErrBusy (без неограниченной
// очереди ожидающих).
func (q *Queue) Submit(class string, work func(ctx context.Context, j *Job) error) (string, error) {
	return q.SubmitPrepared(class, nil, work)
}

// SubmitPrepared runs prepare only after checking capacity and before exposing
// the job. prepare must not call back into the queue.
func (q *Queue) SubmitPrepared(class string, prepare func() error, work func(context.Context, *Job) error) (string, error) {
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
	if prepare != nil {
		if err := prepare(); err != nil {
			q.mu.Unlock()
			return "", err
		}
	}
	q.nextID++
	id := q.jobID(q.nextID)
	ctx, cancel := context.WithCancel(q.serviceCtx)
	j := &Job{ID: id, Class: class, state: StateQueued, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), progress: q.progressFn}
	q.jobs[id] = j
	q.byClass[class]++
	q.pruneLocked()
	q.mu.Unlock()

	go func() {
		j.mu.Lock()
		if ctx.Err() != nil {
			j.mu.Unlock()
			j.setTerminal(StateCancelled, nil, ctx.Err())
			q.notifyObserver(j, StateCancelled)
			q.finish(class)
			return
		}
		j.mu.Unlock()
		// Слот параллелизма: отмена до запуска возможна и в ожидании слота.
		if q.slots != nil {
			select {
			case q.slots <- struct{}{}:
				defer func() { <-q.slots }()
			case <-ctx.Done():
				j.setTerminal(StateCancelled, nil, ctx.Err())
				q.notifyObserver(j, StateCancelled)
				q.finish(class)
				return
			}
		}
		j.mu.Lock()
		j.state = StateRunning
		j.mu.Unlock()
		q.notifyObserver(j, StateRunning)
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
			q.notifyObserver(j, StateSucceeded)
		case errors.Is(err, context.Canceled) && !j.isIrreversible():
			j.setTerminal(StateCancelled, result, err)
			q.notifyObserver(j, StateCancelled)
		case j.isIrreversible():
			// После точки необратимости — фактический итог (нужна сверка при
			// неопределённости).
			if err != nil {
				j.setTerminal(StateNeedsReconciliation, result, err)
				q.notifyObserver(j, StateNeedsReconciliation)
			} else {
				j.setTerminal(StateSucceeded, result, nil)
				q.notifyObserver(j, StateSucceeded)
			}
		default:
			j.setTerminal(StateFailed, result, err)
			q.notifyObserver(j, StateFailed)
		}
		q.finish(class)
	}()
	return id, nil
}

// notifyObserver вызывает наблюдатель состояний вне блокировок очереди.
func (q *Queue) notifyObserver(j *Job, st State) {
	q.mu.Lock()
	fn := q.observer
	q.mu.Unlock()
	if fn != nil {
		fn(j.ID, j.Class, st)
	}
}

// finish уменьшает счётчик класса и чистит историю (под q.mu).
func (q *Queue) finish(class string) {
	q.mu.Lock()
	q.byClass[class]--
	q.pruneLocked()
	q.mu.Unlock()
}

func (j *Job) isIrreversible() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.irreversible
}

// pruneLocked ограничивает хранимую терминальную историю: удаляются самые
// старые терминальные задания сверх maxHistory. Активные задания и намерения
// отмены не удаляются. Вызывается под q.mu.
func (q *Queue) pruneLocked() {
	if q.maxHistory <= 0 {
		return
	}
	var terminal []int
	for id := range q.jobs {
		j := q.jobs[id]
		j.mu.Lock()
		isTerm := j.state.Terminal()
		j.mu.Unlock()
		if isTerm {
			terminal = append(terminal, idNum(id))
		}
	}
	if len(terminal) <= q.maxHistory {
		return
	}
	sort.Ints(terminal)
	for _, n := range terminal[:len(terminal)-q.maxHistory] {
		delete(q.jobs, q.jobID(n))
	}
}

// idNum — номер задания из ID "<prefix->job-N" или "job-N" (число после
// последнего "-job-" либо префикса "job-"; цифры префикса не участвуют).
func idNum(id string) int {
	rest := ""
	if i := strings.LastIndex(id, "-job-"); i >= 0 {
		rest = id[i+len("-job-"):]
	} else if strings.HasPrefix(id, "job-") {
		rest = id[len("job-"):]
	} else {
		return 0
	}
	n := 0
	for _, r := range rest {
		if r < '0' || r > '9' {
			continue
		}
		n = n*10 + int(r-'0')
	}
	return n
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
		id := q.jobID(n)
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
