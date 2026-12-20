// SDK-адаптер публичного интерфейса клиента (карточка G03): выбор транспорта,
// переподключение и backpressure — задача адаптера; публичный интерфейс
// отделён от реализации демона.
//
// Повтор — только для идемпотентных (read-only) методов и с ключом операции;
// мутации не повторяются вслепую (ключ операции предотвращает дублирование).
// Отмена и deadline не оставляют висящих запросов.
package client

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// idempotentMethods — read-only методы (повтор безопасен).
var idempotentMethods = map[string]bool{
	"core.hello": true, "core.health": true, "state.get": true,
	"connection.nodes": true, "profiles.list": true, "settings.get": true,
	"jobs.list": true, "operations.get": true,
	"modules.list": true, "modules.get": true, "modules.plan": true,
	"modules.runtime.status": true, "modules.profiles.list": true,
	"modules.profiles.validate": true, "modules.settings.get": true,
	// credentials.get — read без журнала/кеша; повтор при обрыве
	// повторяет запрос, чувствительный ответ не кешуется.
	"modules.credentials.get": true,
}

// SDK — публичный интерфейс клиента: переподключение и повтор идемпотентных
// методов. Выбор транспорта (endpoint.json) — в Dial.
type SDK struct {
	dataDir string
	client  atomic.Pointer[Client]
	gate    chan struct{}

	// retryAttempts/retryBackoff — политика повтора для идемпотентных методов.
	retryAttempts int
	retryBackoff  time.Duration
}

// NewSDK создаёт адаптер для каталога данных профиля.
func NewSDK(dataDir string) *SDK {
	return &SDK{gate: make(chan struct{}, 1), dataDir: dataDir, retryAttempts: 3, retryBackoff: 50 * time.Millisecond}
}

// Call выполняет метод: для идемпотентных — повтор с переподключением при
// обрыве соединения; для мутаций — без слепого повтора (ошибка возвращается
// вызывающему; ключ операции на стороне демона предотвращает дублирование).
func (s *SDK) Call(ctx context.Context, method string, params map[string]any) (map[string]any, *protocol.Error) {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return nil, protocol.NewError(protocol.KindInternalError, ctx.Err().Error())
	}
	var lastErr *protocol.Error
	for attempt := 0; attempt < s.retryAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, protocol.NewError(protocol.KindInternalError, err.Error())
		}
		c := s.client.Load()
		fresh := c == nil
		if fresh {
			var err error
			c, err = dialContext(ctx, s.dataDir)
			if err != nil {
				lastErr = protocol.NewError(protocol.KindInternalError, "соединение: "+err.Error())
				if !idempotentMethods[method] {
					return nil, lastErr
				}
				if attempt+1 < s.retryAttempts {
					s.sleep(ctx)
				}
				continue
			}
			s.client.Store(c)
		}
		stop := context.AfterFunc(ctx, func() { c.Close() })
		var result map[string]any
		var perr *protocol.Error
		if fresh && method != "core.hello" {
			_, perr = c.Hello("bypass-sdk", "1", protocol.ChannelCommands, c.Token(s.dataDir))
		}
		if perr == nil {
			result, perr = c.Call(method, params)
		}
		if !stop() || ctx.Err() != nil {
			s.Close()
			return nil, protocol.NewError(protocol.KindInternalError, "отменено")
		}
		if perr == nil {
			return result, nil
		}
		lastErr = perr
		s.Close()
		if !idempotentMethods[method] || !isTransportError(perr) {
			return nil, perr
		}
		if attempt+1 < s.retryAttempts {
			s.sleep(ctx)
		}
	}
	return nil, lastErr
}

// isTransportError — транспортная ошибка (обрыв соединения), при которой
// повтор идемпотентного метода уместен.
func isTransportError(perr *protocol.Error) bool {
	if perr == nil {
		return false
	}
	// Обрыв соединения — InternalError с текстом об соединении; отказ
	// демона (BUSY, конфликт, права) — не транспортная ошибка.
	switch perr.Kind {
	case protocol.KindBusy, protocol.KindStaleRevision, protocol.KindPermissionDenied,
		protocol.KindOperationConflict, protocol.KindAPIIncompatible:
		return false
	}
	return perr.Kind == protocol.KindInternalError
}

func (s *SDK) sleep(ctx context.Context) {
	t := time.NewTimer(s.retryBackoff)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// Close закрывает соединение адаптера.
func (s *SDK) Close() error {
	if c := s.client.Swap(nil); c != nil {
		return c.Close()
	}
	return nil
}

// ErrCancelled — отмена не оставляет висящих запросов (Call уважает ctx).
var ErrCancelled = errors.New("client: отменено")
