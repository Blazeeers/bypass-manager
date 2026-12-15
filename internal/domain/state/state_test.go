package state

import "testing"

func TestReduce_TableTransitions(t *testing.T) {
	cases := []struct {
		name     string
		desired  DesiredState
		observed ObservedState
		want     Effect
	}{
		{"up+unloaded -> start", DesiredUp, ObservedUnloaded, EffectStart},
		{"up+ready -> none", DesiredUp, ObservedReady, EffectNone},
		{"down+ready -> stop", DesiredDown, ObservedReady, EffectStop},
		{"down+starting -> stop", DesiredDown, ObservedStarting, EffectStop},
		{"down+unloaded -> none", DesiredDown, ObservedUnloaded, EffectNone},
		{"degraded -> restart", DesiredDegraded, ObservedReady, EffectRestart},
		{"unknown+unloaded -> none", DesiredUnknown, ObservedUnloaded, EffectNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Snapshot{Generation: 1, Modules: map[ModuleId]ModuleState{
				"m1": {Desired: DesiredUnknown, Observed: ObservedUnknown, Generation: 1},
			}}
			s, eff := Reduce(s, Event{Type: EventDesiredChanged, Generation: 1, Module: "m1", Desired: c.desired, Version: 2})
			s, eff = Reduce(s, Event{Type: EventObservedChanged, Generation: 1, Module: "m1", Observed: c.observed, Version: 3})
			if len(eff) != 1 || eff[0] != c.want {
				t.Errorf("эффект = %v, хотим %s", eff, c.want)
			}
			ms := s.Modules["m1"]
			if ms.Desired != c.desired || ms.Observed != c.observed {
				t.Errorf("состояние = %+v", ms)
			}
		})
	}
}

func TestReduce_IdempotentRepeat(t *testing.T) {
	s := Snapshot{Generation: 1}
	e := Event{Type: EventDesiredChanged, Generation: 1, Module: "m1", Desired: DesiredUp, Version: 1}
	s1, _ := Reduce(s, e)
	s2, _ := Reduce(s1, e) // повтор того же события
	if s1.Modules["m1"] != s2.Modules["m1"] {
		t.Errorf("повтор события изменил состояние: %+v vs %+v", s1.Modules["m1"], s2.Modules["m1"])
	}
}

func TestReduce_StaleGenerationIgnored(t *testing.T) {
	s := Snapshot{Generation: 5, Modules: map[ModuleId]ModuleState{
		"m1": {Desired: DesiredUp, Observed: ObservedReady, Generation: 5, Version: 3},
	}}
	// Событие прошлого поколения — игнор, состояние и поколение не откатить.
	stale := Event{Type: EventDesiredChanged, Generation: 2, Module: "m1", Desired: DesiredDown, Version: 9}
	got, eff := Reduce(s, stale)
	if got.Generation != 5 {
		t.Errorf("поколение откатилось: %d", got.Generation)
	}
	if got.Modules["m1"].Desired != DesiredUp {
		t.Errorf("устаревшее событие изменило намерение: %+v", got.Modules["m1"])
	}
	if len(eff) != 1 || eff[0] != EffectNone {
		t.Errorf("эффекты устаревшего события = %v", eff)
	}
}

func TestReduce_GenerationBumped(t *testing.T) {
	s := Snapshot{Generation: 1, Modules: map[ModuleId]ModuleState{
		"m1": {Desired: DesiredUp, Observed: ObservedReady, Generation: 1},
	}}
	// Аварийная остановка: инкремент поколения + смена намерения и наблюдения.
	s, _ = Reduce(s, Event{Type: EventGenerationBumped, Generation: 2, Module: "m1"})
	s, _ = Reduce(s, Event{Type: EventDesiredChanged, Generation: 2, Module: "m1", Desired: DesiredDown})
	s, eff := Reduce(s, Event{Type: EventObservedChanged, Generation: 2, Module: "m1", Observed: ObservedUnloaded})
	if s.Generation != 2 {
		t.Errorf("поколение = %d, хотим 2", s.Generation)
	}
	if s.Modules["m1"].Generation != 2 {
		t.Errorf("поколение модуля = %d", s.Modules["m1"].Generation)
	}
	if len(eff) != 1 || eff[0] != EffectNone {
		t.Errorf("down+unloaded = %v, хотим none", eff)
	}
}

func TestReduce_Purity(t *testing.T) {
	orig := Snapshot{Generation: 1, Modules: map[ModuleId]ModuleState{
		"m1": {Desired: DesiredUnknown, Observed: ObservedUnknown, Generation: 1, Version: 0},
	}}
	origCopy := orig.clone()
	_, _ = Reduce(orig, Event{Type: EventDesiredChanged, Generation: 1, Module: "m1", Desired: DesiredUp, Version: 5})
	// Вход не должен измениться (никаких общих ссылок).
	if orig.Generation != origCopy.Generation {
		t.Error("входной снимок изменён (Generation)")
	}
	if orig.Modules["m1"] != origCopy.Modules["m1"] {
		t.Errorf("входное состояние модуля изменено: %+v vs %+v", orig.Modules["m1"], origCopy.Modules["m1"])
	}
	if len(orig.Modules) != len(origCopy.Modules) {
		t.Error("входная карта изменена")
	}
}

func TestAllowed_Transitions(t *testing.T) {
	// Разрешённые (§3.1).
	allowed := []struct{ from, to ObservedState }{
		{ObservedUnknown, ObservedUnloaded},
		{ObservedUnloaded, ObservedStarting},
		{ObservedStarting, ObservedReady},
		{ObservedStarting, ObservedFailed},
		{ObservedReady, ObservedStopping},
		{ObservedReady, ObservedFailed},
		{ObservedStopping, ObservedUnloaded},
		{ObservedFailed, ObservedStarting},
		{ObservedFailed, ObservedDegraded},
	}
	for _, a := range allowed {
		if !Allowed(a.from, a.to) {
			t.Errorf("переход %v->%v должен быть разрешён", a.from, a.to)
		}
	}
	// Неверные переходы.
	denied := []struct{ from, to ObservedState }{
		{ObservedUnloaded, ObservedReady},  // пропуск Starting
		{ObservedReady, ObservedStarting},  // откат без Stopping
		{ObservedStopping, ObservedReady},  // откат
		{ObservedUnloaded, ObservedFailed}, // не из чего падать
	}
	for _, d := range denied {
		if Allowed(d.from, d.to) {
			t.Errorf("переход %v->%v должен быть запрещён", d.from, d.to)
		}
	}
}

func TestReduce_UnknownEnum(t *testing.T) {
	// Неизвестное значение enum — состояние не ломается, эффект none.
	s := Snapshot{Generation: 1}
	s, eff := Reduce(s, Event{Type: EventObservedChanged, Generation: 1, Module: "m1", Observed: ObservedState(99)})
	if len(eff) != 1 || eff[0] != EffectNone {
		t.Errorf("неизвестный enum = %v, хотим none", eff)
	}
	if s.Modules["m1"].Observed != ObservedState(99) {
		t.Errorf("неизвестный enum не сохранён: %+v", s.Modules["m1"])
	}
}
