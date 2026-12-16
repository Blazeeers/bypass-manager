// Package leases — владение ресурсами: lease-токены, зависимости, idle-таймер
// и управляемая остановка (карточка D04, GO-PLAN §3.1).
//
// Один владелец изменений на ресурс; конкурентный старт объединяется; lease
// выдаётся с идентификатором владельца и поколением. Повторное освобождение
// безопасно. Устаревший таймер или сообщение прошлого поколения ничего не
// останавливает.
package leases

import (
	"fmt"
	"sync"
	"time"
)

type (
	// OwnerID — идентификатор владельца lease (клиент/сеанс).
	OwnerID string
	// Generation — поколение ресурса (инкремент при аварийной остановке).
	Generation int64
	// ModuleID — идентификатор модуля.
	ModuleID string
)

// Clock — управляемые часы (тесты: монотонное время, детерминизм).
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// realClock — часы реального времени.
type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// refKey — ключ счёта ссылок: модуль + поколение.
type refKey struct {
	module ModuleID
	gen    Generation
}

// token — выданный lease-токен (модуль + поколение + уникальный id).
type token struct {
	module ModuleID
	gen    Generation
	id     string
}

// Lease — выданный токен владения: модуль и его зависимости. Release
// идемпотентен (повтор безопасен).
type Lease struct {
	tokens     []token
	owner      OwnerID
	generation Generation
	reg        *Registry

	mu       sync.Mutex
	released bool
}

// Generation — поколение lease.
func (l *Lease) Generation() Generation { return l.generation }

// Owner — владелец lease.
func (l *Lease) Owner() OwnerID { return l.owner }

// Release освобождает все токены lease; повтор безопасен (без двойного
// уменьшения счётчика).
func (l *Lease) Release() {
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return
	}
	l.released = true
	tokens := l.tokens
	l.mu.Unlock()
	l.reg.release(tokens)
}

// Registry — реестр владения: счётчик ссылок на модуль+поколение, токены,
// граф зависимостей, idle-таймеры.
type Registry struct {
	mu          sync.Mutex
	refs        map[refKey]int
	tokenActive map[string]bool
	nextID      int
	deps        map[ModuleID][]ModuleID
	known       map[ModuleID]bool
	available   map[ModuleID]bool
	idleTimeout time.Duration
	clock       Clock
	timers      map[refKey]*idleTimer
}

// idleTimer — idle-таймер: канал срабатывания + канал отмены (новое
// обращение снимает таймер через done).
type idleTimer struct {
	ch   <-chan time.Time
	done chan struct{}
}

// NewRegistry создаёт реестр с idle-таймером и часами.
func NewRegistry(idleTimeout time.Duration, clock Clock) *Registry {
	if clock == nil {
		clock = realClock{}
	}
	return &Registry{
		refs: map[refKey]int{}, tokenActive: map[string]bool{},
		deps: map[ModuleID][]ModuleID{}, known: map[ModuleID]bool{},
		available:   map[ModuleID]bool{},
		idleTimeout: idleTimeout, clock: clock, timers: map[refKey]*idleTimer{},
	}
}

// SetAvailable задаёт доступность модуля (по умолчанию — доступен).
// Недоступный модуль при Acquire даёт ошибку с откатом захваченного в этой
// попытке (частичный старт не течёт).
func (r *Registry) SetAvailable(module ModuleID, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.available[module] = ok
}

func (r *Registry) isAvailable(module ModuleID) bool {
	ok, present := r.available[module]
	return !present || ok
}

// Register объявляет модуль и его зависимости (deps — список модулей).
func (r *Registry) Register(module ModuleID, deps []ModuleID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known[module] = true
	r.deps[module] = append([]ModuleID(nil), deps...)
	for _, d := range deps {
		r.known[d] = true // зависимости должны быть известны
	}
}

// ErrCycle — цикл зависимостей (с указанием цепочки).
type ErrCycle struct{ Chain []ModuleID }

func (e *ErrCycle) Error() string {
	return fmt.Sprintf("цикл зависимостей: %v", e.Chain)
}

// ErrUnknown — неизвестный модуль.
type ErrUnknown struct{ Module ModuleID }

func (e *ErrUnknown) Error() string {
	return fmt.Sprintf("неизвестный модуль: %s", e.Module)
}

// ErrUnavailable — модуль недоступен (частичный старт с откатом).
type ErrUnavailable struct{ Module ModuleID }

func (e *ErrUnavailable) Error() string {
	return fmt.Sprintf("модуль недоступен: %s", e.Module)
}

// topoOrder — порядок acquisitions (зависимости раньше) с детекцией цикла.
func (r *Registry) topoOrder(module ModuleID) ([]ModuleID, error) {
	const (
		white = 0 // не посещён
		gray  = 1 // в стеке
		black = 2 // завершён
	)
	state := map[ModuleID]int{}
	var order []ModuleID
	var visit func(m ModuleID, chain []ModuleID) error
	visit = func(m ModuleID, chain []ModuleID) error {
		if !r.known[m] {
			return &ErrUnknown{Module: m}
		}
		switch state[m] {
		case gray:
			return &ErrCycle{Chain: append(append([]ModuleID(nil), chain...), m)}
		case black:
			return nil
		}
		state[m] = gray
		chain = append(chain, m)
		for _, d := range r.deps[m] {
			if err := visit(d, chain); err != nil {
				return err
			}
		}
		state[m] = black
		order = append(order, m)
		return nil
	}
	if err := visit(module, nil); err != nil {
		return nil, err
	}
	return order, nil
}

// Acquire выдаёт lease для модуля (и его зависимостей в топологическом
// порядке). При ошибке (цикл/неизвестный модуль) ранее захваченные в этой
// попытке ссылки освобождаются (частичный старт не течёт).
func (r *Registry) Acquire(module ModuleID, gen Generation, owner OwnerID) (*Lease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	order, err := r.topoOrder(module)
	if err != nil {
		return nil, err
	}
	var tokens []token
	rollback := func() {
		for _, t := range tokens {
			r.refs[refKey{t.module, t.gen}]--
			if r.refs[refKey{t.module, t.gen}] <= 0 {
				delete(r.refs, refKey{t.module, t.gen})
			}
			delete(r.tokenActive, t.id)
		}
	}
	for _, m := range order {
		if !r.isAvailable(m) {
			rollback() // частичный старт: освободить захваченное в этой попытке
			return nil, &ErrUnavailable{Module: m}
		}
		k := refKey{m, gen}
		r.refs[k]++
		r.nextToken() // инкремент id
		id := fmt.Sprintf("%s-%d", m, r.nextID)
		r.tokenActive[id] = true
		tokens = append(tokens, token{module: m, gen: gen, id: id})
	}
	// Новое обращение снимает idle-таймер модуля (запрос во время Stopping
	// дожидается следующего запуска — таймер отменён, ресурс активен).
	r.cancelTimer(refKey{module, gen})
	return &Lease{tokens: tokens, owner: owner, generation: gen, reg: r}, nil
}

func (r *Registry) nextToken() { r.nextID++ }

// release освобждает токены lease (вызывается из Lease.Release).
func (r *Registry) release(tokens []token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	byModule := map[refKey][]token{}
	for _, t := range tokens {
		if !r.tokenActive[t.id] {
			continue // уже освобождён (повтор) — без двойного уменьшения
		}
		r.tokenActive[t.id] = false
		k := refKey{t.module, t.gen}
		r.refs[k]--
		if r.refs[k] <= 0 {
			delete(r.refs, k)
			byModule[k] = nil
		}
	}
	// Обнуление ссылок — таймер с поколением; перед остановкой повторная
	// сверка отсутствия ссылок (в колбэке).
	for k := range byModule {
		r.scheduleIdle(k)
	}
}

func (r *Registry) scheduleIdle(k refKey) {
	if r.idleTimeout <= 0 {
		return
	}
	if _, exists := r.timers[k]; exists {
		return
	}
	it := &idleTimer{ch: r.clock.After(r.idleTimeout), done: make(chan struct{})}
	r.timers[k] = it
	go func() {
		select {
		case <-it.ch:
			r.mu.Lock()
			// Удаляем, только если это всё ещё наш таймер (не отменён).
			if cur, ok := r.timers[k]; ok && cur == it {
				delete(r.timers, k)
			}
			// Повторная сверка перед остановкой: если появились ссылки
			// (новое обращение) — не останавливаем.
			_, hasRefs := r.refs[k]
			r.mu.Unlock()
			if hasRefs {
				return // ресурс активен
			}
			// Ссылок нет — ресурс простаивает. Уведомление оркестратору
			// (событие/колбэк остановки) — в полной реализации.
		case <-it.done:
			// Отменено новым обращением — таймер не срабатывает.
		}
	}()
}

func (r *Registry) cancelTimer(k refKey) {
	if it, ok := r.timers[k]; ok {
		close(it.done)
		delete(r.timers, k)
	}
}

// Refs — текущий счётчик ссылок (для тестов и сверки баланса по графу).
func (r *Registry) Refs(module ModuleID, gen Generation) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refs[refKey{module, gen}]
}

// IdlePending — есть ли idle-таймер для ключа (для тестов).
func (r *Registry) IdlePending(module ModuleID, gen Generation) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.timers[refKey{module, gen}]
	return ok
}
