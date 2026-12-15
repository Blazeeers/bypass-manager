package client

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

func TestIsTransportError(t *testing.T) {
	cases := []struct {
		kind protocol.ErrorKind
		want bool
	}{
		{protocol.KindInternalError, true}, // обрыв соединения
		{protocol.KindBusy, false},         // отказ демона — не транспорт
		{protocol.KindStaleRevision, false},
		{protocol.KindPermissionDenied, false},
		{protocol.KindOperationConflict, false},
		{protocol.KindAPIIncompatible, false},
	}
	for _, c := range cases {
		if got := isTransportError(&protocol.Error{Kind: c.kind}); got != c.want {
			t.Errorf("isTransportError(%s) = %v, хотим %v", c.kind, got, c.want)
		}
	}
}

// Демон не запущен: идемпотентный метод — ошибка после повторов; мутация —
// ошибка сразу (без слепого повтора).
func TestSDK_DaemonDown(t *testing.T) {
	dir := t.TempDir() // нет endpoint.json → демон не запущен
	s := NewSDK(dir)
	s.retryBackoff = time.Millisecond
	ctx := context.Background()

	// Идемпотентный: ошибка (после попыток), не паника.
	if _, perr := s.Call(ctx, "state.get", nil); perr == nil {
		t.Error("ожидалась ошибка при недоступном демоне")
	}
	// Мутация: ошибка сразу.
	if _, perr := s.Call(ctx, "connection.start", nil); perr == nil {
		t.Error("ожидалась ошибка мутации при недоступном демоне")
	}
	s.Close()
}

// Отмена не оставляет висящих запросов: ctx уже отменён → ошибка отмены.
func TestSDK_Cancellation(t *testing.T) {
	s := NewSDK(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, perr := s.Call(ctx, "state.get", nil)
	if perr == nil {
		t.Fatal("ожидалась ошибка отмены")
	}
	s.Close()
}

// Мутация не повторяется вслепую: при ошибке демона возвращается сразу.
func TestSDK_MutationNoBlindRetry(t *testing.T) {
	s := NewSDK(t.TempDir())
	s.retryAttempts = 5
	s.retryBackoff = time.Millisecond
	start := time.Now()
	_, _ = s.Call(context.Background(), "connection.start", nil)
	elapsed := time.Since(start)
	// Без повторов: быстро (не 5×backoff).
	if elapsed > 100*time.Millisecond {
		t.Errorf("мутация повторялась вслепую (%s)", elapsed)
	}
	s.Close()
}

func TestSDKCancelBlockedRead(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s := NewSDK(t.TempDir())
	s.client.Store(&Client{conn: a, reader: protocol.NewMessageReader()})
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *protocol.Error, 1)
	go func() { _, err := s.Call(ctx, "state.get", nil); done <- err }()
	b.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := b.Read(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("missing cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("read still blocked")
	}
}
