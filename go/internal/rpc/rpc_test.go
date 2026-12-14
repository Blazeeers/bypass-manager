package rpc

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

func newTestRegistry() *Registry {
	r := NewRegistry(2)
	r.Register("core", "core.echo", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	}, nil)
	r.Register("core", "core.fail", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		return nil, errors.New("внутренний сбой")
	}, nil)
	r.Register("core", "core.denied", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		return nil, protocol.NewError(protocol.KindPermissionDenied, "нет прав")
	}, nil)
	r.Register("core", "core.validated", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		return map[string]any{}, nil
	}, func(params map[string]any) *protocol.Error {
		if params["required"] == nil {
			return protocol.InvalidRequest("нет обязательного параметра")
		}
		return nil
	})
	return r
}

func TestDispatch_UnknownMethod(t *testing.T) {
	r := newTestRegistry()
	_, perr := r.Dispatch(context.Background(), "core.nope", nil)
	if perr == nil || perr.Kind != protocol.KindMethodNotFound {
		t.Errorf("неизвестный метод = %v, хотим METHOD_NOT_FOUND", perr)
	}
}

func TestDispatch_InvalidParams(t *testing.T) {
	r := newTestRegistry()
	_, perr := r.Dispatch(context.Background(), "core.validated", map[string]any{})
	if perr == nil || perr.Kind != protocol.KindInvalidRequest {
		t.Errorf("валидация = %v, хотим INVALID_REQUEST", perr)
	}
	// Валидные параметры — успех.
	if _, perr := r.Dispatch(context.Background(), "core.validated", map[string]any{"required": 1}); perr != nil {
		t.Errorf("валидные параметры: %v", perr)
	}
}

// Ошибка обработчика → INTERNAL_ERROR (код, без стек-трейса в сообщении).
func TestDispatch_HandlerError(t *testing.T) {
	r := newTestRegistry()
	_, perr := r.Dispatch(context.Background(), "core.fail", nil)
	if perr == nil || perr.Kind != protocol.KindInternalError {
		t.Fatalf("ошибка обработчика = %v, хотим INTERNAL_ERROR", perr)
	}
	if strings.Contains(perr.Message, "goroutine") || strings.Contains(perr.Message, ".go:") {
		t.Errorf("сообщение содержит стек-трейс: %s", perr.Message)
	}
}

// Отказ по правам отличим от внутренней ошибки (типизированная ошибка проходит).
func TestDispatch_PermissionDeniedDistinct(t *testing.T) {
	r := newTestRegistry()
	_, perr := r.Dispatch(context.Background(), "core.denied", nil)
	if perr == nil || perr.Kind != protocol.KindPermissionDenied {
		t.Errorf("отказ = %v, хотим PERMISSION_DENIED (отличим от internal)", perr)
	}
}

// Отмена ctx прерывает работу (обработчик не выполняется / видит отмену).
func TestDispatch_Cancellation(t *testing.T) {
	r := NewRegistry(2)
	ran := false
	r.Register("core", "slow", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		ran = true
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, perr := r.Dispatch(ctx, "core.slow", nil)
	if perr == nil {
		t.Fatal("ожидалась ошибка отмены")
	}
	if ran {
		t.Error("обработчик выполнился при отменённом ctx")
	}
}

// Бюджет незавершённых запросов → BUSY.
func TestDispatch_Budget(t *testing.T) {
	r := NewRegistry(1)
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	r.Register("core", "core.block", func(ctx context.Context, params map[string]any) (map[string]any, error) {
		once.Do(func() { close(started) })
		<-release
		return nil, nil
	}, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Dispatch(context.Background(), "core.block", nil)
	}()
	<-started // обработчик запущен, бюджет занят
	_, perr := r.Dispatch(context.Background(), "core.block", nil)
	if perr == nil || perr.Kind != protocol.KindBusy {
		t.Errorf("переполнение бюджета = %v, хотим BUSY", perr)
	}
	close(release)
	<-done
}

func TestFamilies(t *testing.T) {
	r := newTestRegistry()
	fams := r.Families()
	if len(fams["core"]) != 4 {
		t.Errorf("семейство core = %v, хотим 4 метода", fams["core"])
	}
}
