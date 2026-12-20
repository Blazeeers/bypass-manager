package failover

import "testing"

func obs(now int64) Observation {
	return Observation{
		NowMS: now, Fresh: true, NetworkOK: true, Degraded: true,
		GuardOK: true, EngineOK: map[string]bool{"n1": true, "n2": true, "n3": true},
		Allowed: []string{"n1", "n2", "n3"}, Current: "n1",
	}
}

// TestDecideSingleFailureNotAction — единичный отказ не переключает:
// нужно ConfirmFailures последовательных подтверждённых отказов.
func TestDecideSingleFailureNotAction(t *testing.T) {
	p := DefaultPolicy()
	b := ObserveFailure(Budget{})
	b.Failures = 1
	d := Decide(p, obs(1000), b)
	if d.State != StateConfirming || d.Action != "" {
		t.Errorf("единичный отказ = %+v, хотим confirming без действия", d)
	}
	b.Failures = p.ConfirmFailures
	d = Decide(p, obs(1000), b)
	if d.Action != "reconnect_current" {
		t.Errorf("после порога = %+v, хотим reconnect_current", d)
	}
}

// TestDecideStaleDataNotFailure — устаревшие данные не отказ: ожидание свежих.
func TestDecideStaleDataNotFailure(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.Fresh = false
	o.Degraded = true
	d := Decide(p, o, Budget{Failures: p.ConfirmFailures})
	if d.State != StateWaiting || d.Reason != "stale_data" {
		t.Errorf("устаревшие данные = %+v, хотим waiting/stale_data", d)
	}
}

// TestDecideManualPinStops — ручное закрепление отключает автоматику.
func TestDecideManualPinStops(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.Pinned = "n2"
	d := Decide(p, o, Budget{Failures: p.ConfirmFailures})
	if d.Action != "stop" || d.Node != "n2" || d.Reason != "manual_pin" {
		t.Errorf("закрепление = %+v, хотим stop/n2/manual_pin", d)
	}
}

// TestDecideGuardUnavailable — защита недоступна: переключение небезопасно.
func TestDecideGuardUnavailable(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.GuardOK = false
	d := Decide(p, o, Budget{Failures: p.ConfirmFailures})
	if d.State != StateWaiting || d.Reason != "guard_unavailable" {
		t.Errorf("щит недоступен = %+v, хотим waiting/guard_unavailable", d)
	}
}

// TestDecideBudgetExhausted — исчерпание бюджета: явная остановка (не тихий сброс).
func TestDecideBudgetExhausted(t *testing.T) {
	p := DefaultPolicy()
	d := Decide(p, obs(1000), Budget{Exhausted: true, Failures: p.ConfirmFailures})
	if d.State != StateExhausted || d.Action != "stop" || d.Reason != "budget_exhausted" {
		t.Errorf("исчерпание = %+v, хотим exhausted/stop", d)
	}
	// Альтернативы исчерпаны в окне.
	b := Budget{Failures: p.ConfirmFailures, CurrentTried: p.CurrentAttempts, Alternatives: p.MaxAlternatives}
	d = Decide(p, obs(1000), b)
	if d.State != StateExhausted {
		t.Errorf("альтернативы исчерпаны = %+v, хотим exhausted", d)
	}
}

// TestDecideNoEligibleNode — нет допустимого узла: остановка с причиной,
// политика не ослабляется (прямого соединения нет).
func TestDecideNoEligibleNode(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.Allowed = []string{"n1"} // только текущий
	o.Current = "n1"
	b := Budget{Failures: p.ConfirmFailures, CurrentTried: p.CurrentAttempts}
	d := Decide(p, o, b)
	if d.State != StateExhausted || d.Reason != "no_eligible_node" {
		t.Errorf("нет узла = %+v, хотим exhausted/no_eligible_node", d)
	}
}

// TestDecideTieBreak — равные кандидаты: детерминированный выбор минимального ID.
func TestDecideTieBreak(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.Allowed = []string{"n3", "n1", "n2"}
	o.Current = "n0" // текущий не из списка
	b := Budget{Failures: p.ConfirmFailures, CurrentTried: p.CurrentAttempts}
	d := Decide(p, o, b)
	if d.Action != "check_ready" || d.Node != "n1" {
		t.Errorf("равные кандидаты = %+v, хотим check_ready/n1", d)
	}
}

// TestDecideEngineIncompatible — узел несовместим с движком: не выбирается.
func TestDecideEngineIncompatible(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	o.EngineOK = map[string]bool{"n1": true, "n2": false, "n3": true}
	o.Current = "n0"
	b := Budget{Failures: p.ConfirmFailures, CurrentTried: p.CurrentAttempts}
	d := Decide(p, o, b)
	if d.Node != "n1" {
		t.Errorf("несовместимый узел = %+v, хотим n1 (n2 исключён)", d)
	}
}

// TestDecidePause — пауза между действиями не выдержана: ожидание.
// Кулдаун обнулён, чтобы проверить именно паузу (P1.3).
func TestDecidePause(t *testing.T) {
	p := DefaultPolicy()
	p.CooldownMS = 0
	o := obs(1000)
	b := Budget{Failures: p.ConfirmFailures, LastActionMS: 990} // пауза 30с не выдержана
	d := Decide(p, o, b)
	if d.State != StateWaiting || d.Reason != "pause" {
		t.Errorf("пауза = %+v, хотим waiting/pause", d)
	}
	// Пауза выдержана — действие разрешено.
	o.NowMS = 990 + p.PauseMS
	d = Decide(p, o, b)
	if d.Action != "reconnect_current" {
		t.Errorf("пауза выдержана = %+v, хотим reconnect_current", d)
	}
}

// TestDecideCooldown — кулдаун автосмены (P1.3): после переключения
// на альтернативу следующая автосмена молчит CooldownMS; переподключение
// текущего узла кулдауном не блокируется.
func TestDecideCooldown(t *testing.T) {
	p := DefaultPolicy()
	o := obs(1000)
	// Попытка текущего узла исчерпана: до автосмены выбор разрешён.
	b := Budget{Failures: p.ConfirmFailures, CurrentTried: p.CurrentAttempts}
	if d := Decide(p, o, b); d.Action != "check_ready" {
		t.Errorf("до автосмены = %+v, хотим check_ready", d)
	}
	// Автосмена была секунду назад: кулдаун не истёк — ожидание.
	b.LastSwitchMS = 999
	if d := Decide(p, o, b); d.State != StateWaiting || d.Reason != "cooldown" {
		t.Errorf("кулдаун = %+v, хотим waiting/cooldown", d)
	}
	// Кулдаун истёк — автосмена снова разрешена.
	o.NowMS = 999 + p.CooldownMS
	if d := Decide(p, o, b); d.Action != "check_ready" {
		t.Errorf("после кулдауна = %+v, хотим check_ready", d)
	}
	// Переподключение текущего узла кулдауном не блокируется.
	b.CurrentTried = 0
	b.LastSwitchMS = 999
	o.NowMS = 1000
	if d := Decide(p, o, b); d.Action != "reconnect_current" {
		t.Errorf("реконнект при кулдауне = %+v, хотим reconnect_current", d)
	}
}

// TestApplyBudgetNotReset — бюджет не обнуляется простым рестартом:
// окно и счётчики наследуются, исчерпание — явное.
func TestApplyBudgetNotReset(t *testing.T) {
	p := DefaultPolicy()
	b := Budget{WindowStartMS: 100, Alternatives: 1, CurrentTried: 1}
	b = Apply(p, obs(2000), b, "check_ready")
	if b.Alternatives != 2 {
		t.Errorf("альтернативы = %d, хотим 2", b.Alternatives)
	}
	if !b.Exhausted {
		t.Error("исчерпание альтернатив должно быть явным")
	}
	if b.LastActionMS != 2000 {
		t.Errorf("время действия = %d", b.LastActionMS)
	}
}
