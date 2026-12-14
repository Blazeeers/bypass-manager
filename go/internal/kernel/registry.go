// Package kernel — ядро Go-реализации: реестр модулей с ленивой
// инициализацией и шина событий (ARCHITECTURE.md §6).
package kernel

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Module — функциональный модуль ядра.
type Module interface {
	// Name — уникальное имя модуля.
	Name() string
	// Capabilities — возможности, которые модуль объявляет в core.hello.
	Capabilities() []string
	// Init ленивая инициализация модуля (первое обращение).
	Init(ctx context.Context) error
}

// State — состояние модуля в реестре (ARCHITECTURE.md §3.3).
type State int

// Состояния модуля.
const (
	StateRegistered State = iota
	StateInitializing
	StateReady
	StateFailed
)

// String — имя состояния для логов/тестов.
func (s State) String() string {
	switch s {
	case StateRegistered:
		return "registered"
	case StateInitializing:
		return "initializing"
	case StateReady:
		return "ready"
	case StateFailed:
		return "failed"
	}
	return "unknown"
}

type entry struct {
	mod     Module
	mu      sync.Mutex
	state   State
	initErr error
}

// Registry — реестр модулей: регистрация при старте, инициализация при
// первом обращении (ленивая загрузка, ADR-006).
type Registry struct {
	mu      sync.Mutex
	entries map[string]*entry
}

// NewRegistry создаёт пустой реестр.
func NewRegistry() *Registry {
	return &Registry{entries: map[string]*entry{}}
}

// Register регистрирует модуль; дубликат имени — ошибка.
func (r *Registry) Register(mod Module) error {
	if mod.Name() == "" {
		return fmt.Errorf("имя модуля не может быть пустым")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[mod.Name()]; exists {
		return fmt.Errorf("модуль %q уже зарегистрирован", mod.Name())
	}
	r.entries[mod.Name()] = &entry{mod: mod, state: StateRegistered}
	return nil
}

// Get возвращает модуль, инициализируя его при первом обращении.
// Ошибка инициализации сохраняется: повторное обращение повторяет Init
// (политика retry — как в диаграмме жизненного цикла модуля).
func (r *Registry) Get(name string) (Module, error) {
	r.mu.Lock()
	e, ok := r.entries[name]
	r.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("модуль не зарегистрирован: %s", name)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	// Init выполняется под e.mu, поэтому параллельные обращения
	// сериализованы: состояние Initializing под блокировкой не наблюдается.
	if e.state == StateReady {
		return e.mod, nil
	}
	e.state = StateInitializing
	if err := e.mod.Init(context.Background()); err != nil {
		e.state = StateFailed
		e.initErr = err
		return nil, err
	}
	e.state = StateReady
	e.initErr = nil
	return e.mod, nil
}

// State возвращает состояние модуля; неизвестный модуль — ошибка.
func (r *Registry) State(name string) (State, error) {
	r.mu.Lock()
	e, ok := r.entries[name]
	r.mu.Unlock()
	if !ok {
		return StateRegistered, fmt.Errorf("модуль не зарегистрирован: %s", name)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state, nil
}

// Names — имена зарегистрированных модулей (отсортированно).
func (r *Registry) Names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.entries))
	for name := range r.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Capabilities — возможности всех зарегистрированных модулей
// (отсортированно, без дубликатов) для объявления в core.hello.
func (r *Registry) Capabilities() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var caps []string
	for _, e := range r.entries {
		for _, cap := range e.mod.Capabilities() {
			if !seen[cap] {
				seen[cap] = true
				caps = append(caps, cap)
			}
		}
	}
	sort.Strings(caps)
	return caps
}

// CapabilityIndex — неизменяемый снимок индекса capability → имя модуля
// (карточка C04.1). При совпадении возможностей выигрывает модуль с меньшим
// именем (детерминизм). Индекс строится по требованию, регистрация и
// Capabilities его не создают и не инициализируют модули.
func (r *Registry) CapabilityIndex() map[string]string {
	r.mu.Lock()
	names := make([]string, 0, len(r.entries))
	for name := range r.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]*entry, 0, len(names))
	for _, name := range names {
		entries = append(entries, r.entries[name])
	}
	r.mu.Unlock()

	idx := map[string]string{}
	for _, e := range entries {
		for _, cap := range e.mod.Capabilities() {
			if _, exists := idx[cap]; !exists {
				idx[cap] = e.mod.Name()
			}
		}
	}
	return idx
}
