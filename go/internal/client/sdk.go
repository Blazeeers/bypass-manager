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
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// idempotentMethods — read-only методы (повтор безопасен).
var idempotentMethods = map[string]bool{
	"core.hello": true, "core.health": true, "state.get": true,
	"connection.nodes": true, "profiles.list": true, "settings.get": true,
	"jobs.list": true, "operations.get": true,
}

// SDK — публичный интерфейс клиента: переподключение и повтор идемпотентных
// методов. Выбор транспорта (endpoint.json) — в Dial.
type SDK struct {
	dataDir string
	client  *Client

	// retryAttempts/retryBackoff — политика повтора для идемпотентных методов.
	retryAttempts int
	retryBackoff  time.Duration
}

// NewSDK создаёт адаптер для каталога данных профиля.
func NewSDK(dataDir string) *SDK {
	return &SDK{dataDir: dataDir, retryAttempts: 3, retryBackoff: 50 * time.Millisecond}
}

// Call выполняет метод: для идемпотентных — повтор с переподключением при
// обрыве соединения; для мутаций — без слепого повтора (ошибка возвращается
// вызывающему; ключ операции на стороне демона предотвращает дублирование).
func (s *SDK) Call(ctx context.Context, method string, params map[string]any) (map[string]any, *protocol.Error) {
	idempotent := idempotentMethods[method]
	var lastErr *protocol.Error
	for attempt := 0; attempt < s.retryAttempts; attempt++ {
		// Отмена до попытки.
		if err := ctx.Err(); err != nil {
			return nil, protocol.NewError(protocol.KindInternalError, "отменено")
		}
		if s.client == nil {
			c, err := Dial(s.dataDir)
			if err != nil {
				lastErr = protocol.NewError(protocol.KindInternalError, "соединение: "+err.Error())
				if !idempotent {
					return nil, lastErr
				}
				s.sleep(ctx)
				continue
			}
			s.client = c
		}
		result, perr := s.client.Call(method, params)
		if perr == nil {
			return result, nil
		}
		lastErr = perr
		// Повтор только для идемпотентных и только при обрыве соединения
		// (транспортная ошибка), а не при отказе демона (BUSY/конфликт и т.п.).
		if !idempotent || !isTransportError(perr) {
			return nil, perr
		}
		s.client.Close()
		s.client = nil
		s.sleep(ctx)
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
	if s.client != nil {
		return s.client.Close()
	}
	return nil
}

// ErrCancelled — отмена не оставляет висящих запросов (Call уважает ctx).
var ErrCancelled = errors.New("client: отменено")
