package daemon

import (
	"errors"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestSystemElevatedTrigger — триггер elevated-операции (W2): делегирование
// фиксированной операции через DI-исполнитель (cmd). Без исполнителя
// (платформа не поддерживает) — FEATURE_UNAVAILABLE; отказ исполнителя
// (UAC/права/бэкенд) — PERMISSION_DENIED без ложного успеха; произвольная
// операция и отсутствие обязательного поля отклоняются валидацией контракта.
func TestSystemElevatedTrigger(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Без исполнителя — FEATURE_UNAVAILABLE (platform-dependent).
	if _, e := s.dispatch("system.elevated", map[string]any{"operation": "tun_create", "name": "bypass-tun0"}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Errorf("без исполнителя — FEATURE_UNAVAILABLE, получено %v", e)
	}
	// С исполнителем — делегирование: operation/name доходят до исполнителя.
	var gotOp, gotName string
	s.SetElevatedOpExecutor(func(operation, name string) error {
		gotOp, gotName = operation, name
		return nil
	})
	out, e := s.dispatch("system.elevated", map[string]any{"operation": "service_start", "name": "bypass-manager"})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != true || gotOp != "service_start" || gotName != "bypass-manager" {
		t.Errorf("делегирование не сработало: out=%v op=%q name=%q", out, gotOp, gotName)
	}
	// Отказ исполнителя (UAC/права) — PERMISSION_DENIED, без ложного успеха.
	s.SetElevatedOpExecutor(func(operation, name string) error { return errors.New("UAC отказ") })
	if _, e := s.dispatch("system.elevated", map[string]any{"operation": "tun_create", "name": "bypass-tun0"}); e == nil || e.Kind != protocol.KindPermissionDenied {
		t.Errorf("отказ исполнителя — PERMISSION_DENIED, получено %v", e)
	}
	// Неизвестная операция — отклоняется валидацией контракта (enum).
	if _, e := s.dispatch("system.elevated", map[string]any{"operation": "rm-rf", "name": "x"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("неизвестная операция — INVALID_PARAMS, получено %v", e)
	}
	// Нет обязательного поля name — INVALID_PARAMS.
	if _, e := s.dispatch("system.elevated", map[string]any{"operation": "tun_create"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("без name — INVALID_PARAMS, получено %v", e)
	}
}
