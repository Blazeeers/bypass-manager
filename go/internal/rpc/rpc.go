// Package rpc — диспетчер публичного API: семейства методов, регистрация,
// валидация параметров и маппинг ошибок (карточка G01).
//
// Разделение: транспорт (internal/transport) → декодирование (internal/
// protocol) → диспетчер (этот пакет) → бизнес-обработчики → формирование
// ответа. Внутренние ошибки переводятся в код без стек-трейса; отказ по
// правам/конфликту отличим от транспортного сбоя.
package rpc

import (
	"context"
	"errors"
	"sync"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// Handler — бизнес-обработчик метода: параметры → результат или ошибка.
// Отмена ctx — обязанность обработчика для долгой работы.
type Handler func(ctx context.Context, params map[string]any) (map[string]any, error)

// Validator — валидация параметров метода; nil-валидатор — параметры не
// проверяются дополнительно.
type Validator func(params map[string]any) *protocol.Error

// entry — зарегистрированный метод.
type entry struct {
	handler  Handler
	validate Validator
	family   string
}

// Registry — реестр методов с бюджетом запросов.
type Registry struct {
	mu         sync.Mutex
	methods    map[string]*entry
	families   map[string][]string
	maxPending int
	pending    int
}

// NewRegistry создаёт реестр с бюджетом незавершённых запросов на соединение.
func NewRegistry(maxPending int) *Registry {
	if maxPending <= 0 {
		maxPending = protocol.MaxPendingRequests
	}
	return &Registry{
		methods: map[string]*entry{}, families: map[string][]string{},
		maxPending: maxPending,
	}
}

// Register регистрирует метод семейства (family — для отчёта/возможностей).
func (r *Registry) Register(family, name string, h Handler, validate Validator) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.methods[name] = &entry{handler: h, validate: validate, family: family}
	r.families[family] = append(r.families[family], name)
}

// Families — семейства и их методы (для core.hello capabilities).
func (r *Registry) Families() map[string][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string][]string, len(r.families))
	for f, ms := range r.families {
		out[f] = append([]string(nil), ms...)
	}
	return out
}

// ErrBudget — бюджет незавершённых запросов исчерпан (BUSY).
var ErrBudget = errors.New("rpc: бюджет запросов исчерпан")

// Dispatch выполняет метод: неизвестный метод → MethodNotFound; валидация →
// InvalidParams; бюджет → Busy; ошибка обработчика → InternalError (код без
// стек-трейса); отмена ctx → прерывает работу.
func (r *Registry) Dispatch(ctx context.Context, name string, params map[string]any) (map[string]any, *protocol.Error) {
	r.mu.Lock()
	e, ok := r.methods[name]
	r.mu.Unlock()
	if !ok {
		return nil, protocol.MethodNotFound(name)
	}
	if e.validate != nil {
		if perr := e.validate(params); perr != nil {
			return nil, perr
		}
	}
	// Бюджет незавершённых запросов.
	r.mu.Lock()
	if r.pending >= r.maxPending {
		r.mu.Unlock()
		return nil, protocol.NewError(protocol.KindBusy, "бюджет запросов исчерпан")
	}
	r.pending++
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.pending--
		r.mu.Unlock()
	}()

	// Отмена до выполнения.
	if err := ctx.Err(); err != nil {
		return nil, protocol.NewError(protocol.KindInternalError, "отменено")
	}
	result, err := e.handler(ctx, params)
	if err != nil {
		// Внутренняя ошибка → код без стек-трейса; отмена/права/конфликт —
		// типизированные ошибки обработчика маппятся ниже.
		var perr *protocol.Error
		if errors.As(err, &perr) {
			return nil, perr
		}
		return nil, protocol.InternalError(err.Error())
	}
	if result == nil {
		result = map[string]any{}
	}
	return result, nil
}
