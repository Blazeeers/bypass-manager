package platform

import (
	"testing"
	"time"
)

// TestF07_ProcessStopDecision — F07: чужой процесс не останавливается;
// неопределённость (неизвестное время создания, переиспользованный PID)
// видна оператору; остановка разрешена только при совпадении владельца
// и времени создания (Q4-H01).
func TestF07_ProcessStopDecision(t *testing.T) {
	created := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	want := ProcessRef{PID: 4242, CreatedAt: created, OwnerTag: "bypass-core"}

	// Тот же процесс: владелец и время создания совпадают.
	if got := DecideProcessStop(want, ProcessRef{PID: 4242, CreatedAt: created, OwnerTag: "bypass-core"}); got != StopAllowed {
		t.Errorf("свой процесс: %v, хотим StopAllowed", got)
	}
	// Чужой процесс: иной владелец — не останавливаем.
	if got := DecideProcessStop(want, ProcessRef{PID: 4242, CreatedAt: created, OwnerTag: "other-app"}); got != StopForeign {
		t.Errorf("чужой процесс: %v, хотим StopForeign", got)
	}
	// PID переиспользован: тот же владелец, иное время создания.
	if got := DecideProcessStop(want, ProcessRef{PID: 4242, CreatedAt: created.Add(time.Hour), OwnerTag: "bypass-core"}); got != StopUncertain {
		t.Errorf("переиспользованный PID: %v, хотим StopUncertain", got)
	}
	// Время создания неизвестно (у ожидаемого или фактического) — неопределённость.
	if got := DecideProcessStop(ProcessRef{PID: 4242, OwnerTag: "bypass-core"}, ProcessRef{PID: 4242, CreatedAt: created, OwnerTag: "bypass-core"}); got != StopUncertain {
		t.Errorf("неизвестное время создания: %v, хотим StopUncertain", got)
	}
	if got := DecideProcessStop(want, ProcessRef{PID: 4242, OwnerTag: "bypass-core"}); got != StopUncertain {
		t.Errorf("неизвестное время создания (факт): %v, хотим StopUncertain", got)
	}
	// Метка владельца неизвестна — неопределённость, не вслепую.
	if got := DecideProcessStop(want, ProcessRef{PID: 4242, CreatedAt: created}); got != StopUncertain {
		t.Errorf("владелец неизвестен: %v, хотим StopUncertain", got)
	}
}
