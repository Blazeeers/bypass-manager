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
	// Службы вне белого списка продукта и чужое имя TUN отклоняются до
	// исполнителя (зеркально helper.validateRequest).
	calls := 0
	s.SetElevatedOpExecutor(func(operation, name string) error {
		calls++
		return nil
	})
	for _, tc := range []struct {
		operation, name string
	}{
		{"service_start", "mpssvc"},
		{"service_stop", "Dnscache"},
		{"service_start", "svc"},
		{"service_start", "bypass-manager-extra"},
		{"tun_create", "Ethernet"},
		{"tun_remove", "Tailscale Tunnel"},
	} {
		_, e := s.dispatch("system.elevated", map[string]any{"operation": tc.operation, "name": tc.name})
		if e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s %q: ожидался INVALID_PARAMS, получено %v", tc.operation, tc.name, e)
		}
	}
	if calls != 0 {
		t.Errorf("elevated executor вызван для отклонённых запросов: %d", calls)
	}
	if out, e := s.dispatch("system.elevated", map[string]any{"operation": "service_stop", "name": "bypass-manager"}); e != nil || out["ok"] != true || calls != 1 {
		t.Errorf("разрешённая служба продукта: out=%v err=%v calls=%d", out, e, calls)
	}
}
