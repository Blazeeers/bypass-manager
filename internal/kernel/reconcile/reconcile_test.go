package reconcile

import "testing"

func TestDecideMatrix(t *testing.T) {
	cases := []struct {
		desired  Desired
		observed Observed
		action   string
		conflict bool
	}{
		{DesiredUp, ObservedStopped, ActionStart, false},
		{DesiredUp, ObservedReady, ActionNone, false},
		{DesiredUp, ObservedFailed, ActionRestart, false},
		{DesiredUp, ObservedStarting, ActionWait, false},
		{DesiredUp, ObservedUnknown, ActionWait, false}, // Unknown ≠ stopped
		{DesiredDown, ObservedStopped, ActionNone, false},
		{DesiredDown, ObservedReady, ActionStop, false},
		{DesiredDown, ObservedStopping, ActionWait, false},
		{DesiredDown, ObservedUnknown, ActionWait, false},
		{DesiredUnknown, ObservedReady, ActionNone, false},
		{DesiredUp, ObservedForeign, ActionConflict, true},
		{DesiredDown, ObservedForeign, ActionConflict, true},
	}
	for _, c := range cases {
		got := Decide(c.desired, c.observed)
		if got.Action != c.action || got.Conflict != c.conflict {
			t.Errorf("Decide(%s, %s) = %s/%v, хотим %s/%v (%s)",
				c.desired, c.observed, got.Action, got.Conflict, c.action, c.conflict, got.Reason)
		}
	}
}

func TestUnknownNotStopped(t *testing.T) {
	// Unknown не приравнивается к stopped: при намерении up — wait, не start.
	d := Decide(DesiredUp, ObservedUnknown)
	if d.Action != ActionWait {
		t.Errorf("Unknown при up: %s, хотим wait", d.Action)
	}
}

func TestExternalChangeConflict(t *testing.T) {
	r := NewReconciler()
	r.SetDesired("proxy", DesiredUp)
	// Собственное наблюдение: stopped → start.
	d, conflict := r.Observe("proxy", ObservedStopped)
	if d.Action != ActionStart || conflict {
		t.Errorf("первое наблюдение: %s/%v", d.Action, conflict)
	}
	// Внешнее изменение (stopped → ready без команды): конфликт, не перезапись.
	d, conflict = r.Observe("proxy", ObservedReady)
	if !conflict || d.Action != ActionConflict {
		t.Errorf("внешнее изменение: %s/%v", d.Action, conflict)
	}
	if !r.Conflict("proxy") {
		t.Error("конфликт не зафиксирован")
	}
	// Восстановление при конфликте — безопасная инструкция, без перезаписи.
	d, _ = r.Recover("proxy")
	if d.Action != ActionConflict {
		t.Errorf("Recover при конфликте: %s", d.Action)
	}
	// Последующие наблюдения конфликт не снимают автоматически.
	r.Observe("proxy", ObservedStopped)
	if !r.Conflict("proxy") {
		t.Error("конфликт снят без подтверждения — не должно быть")
	}
}

func TestRecoverWithoutConflict(t *testing.T) {
	r := NewReconciler()
	r.SetDesired("tun", DesiredUp)
	r.Observe("tun", ObservedStopped)
	d, conflict := r.Recover("tun")
	if conflict || d.Action != ActionStart {
		t.Errorf("Recover без конфликта: %s/%v", d.Action, conflict)
	}
	// Неизвестный ресурс — none, без конфликта.
	d, conflict = r.Recover("нет-такого")
	if d.Action != ActionNone || conflict {
		t.Errorf("неизвестный ресурс: %s/%v", d.Action, conflict)
	}
}
