package integration

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/domain/state"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/recovery"
	"github.com/Blazeeers/bypass-manager/go/internal/storage"
)

// TestOperationsRecoveryComposition — композиция операции+восстановление:
// сбой эффекта → Reconciling; после перезапуска план ставит операцию на
// сверку (без повторного эффекта вслепую) и поднимает/останавливает модули
// по намерению.
func TestOperationsRecoveryComposition(t *testing.T) {
	j := operations.NewJournal()
	key := operations.Key{OwnerScope: "tray", CommandType: "connection.start", TargetGeneration: 1}
	rec, err := j.Apply(key, operations.Fingerprint(map[string]any{"node": "n1"}), 0,
		func() (map[string]any, error) { return nil, errors.New("сбой эффекта") })
	if err == nil || rec.Status != operations.StatusReconciling {
		t.Fatalf("статус = %v (err=%v), хотим Reconciling", rec.Status, err)
	}
	// Перезапуск: журнал переживает процесс (здесь — те же записи).
	ops := []recovery.OpRecord{{Key: key.String(), Status: rec.Status.String()}}
	plan := recovery.Reconstruct(
		recovery.DesiredState{"connection": "up", "zapret": "down"},
		ops, 2, recovery.PhaseNone)
	if len(plan.Reconcile) != 1 || plan.Reconcile[0] != key.String() {
		t.Errorf("Reconcile = %v, хотим [%s]", plan.Reconcile, key.String())
	}
	if len(plan.Start) != 1 || plan.Start[0] != "connection" {
		t.Errorf("Start = %v", plan.Start)
	}
	if len(plan.Stop) != 1 || plan.Stop[0] != "zapret" {
		t.Errorf("Stop = %v", plan.Stop)
	}
	if plan.UndeliveredEvents != 2 {
		t.Errorf("UndeliveredEvents = %d", plan.UndeliveredEvents)
	}
	if plan.UpdateInterrupted || plan.UpdateCommitted {
		t.Errorf("обновление не при чём: %+v", plan)
	}
}

// TestStateStorageComposition — композиция состояние+хранилище: снимок
// переживает JSON round-trip, Reduce после перезапуска даёт те же эффекты.
func TestStateStorageComposition(t *testing.T) {
	dir := t.TempDir()
	store := storage.NewStore(dir)
	snap := state.Snapshot{
		Generation: 1,
		Modules: map[state.ModuleId]state.ModuleState{
			"connection": {Desired: state.DesiredUp, Observed: state.ObservedUnloaded, Generation: 1},
		},
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(func(st *storage.State) { st.Data = data }); err != nil {
		t.Fatal(err)
	}
	// Перезапуск: чтение из хранилища.
	st2, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := json.Marshal(st2.Data)
	if err != nil {
		t.Fatal(err)
	}
	var snap2 state.Snapshot
	if err := json.Unmarshal(raw2, &snap2); err != nil {
		t.Fatal(err)
	}
	// Наблюдение пришло: Ready. Эффектов нет (намерение уже выполнено).
	snap3, effects := state.Reduce(snap2, state.Event{
		Type: state.EventObservedChanged, Generation: 1, Module: "connection",
		Observed: state.ObservedReady, Version: 2,
	})
	if len(effects) != 1 || effects[0] != state.EffectNone {
		t.Errorf("эффекты = %v, хотим [none]", effects)
	}
	if snap3.Modules["connection"].Observed != state.ObservedReady {
		t.Errorf("observed = %v", snap3.Modules["connection"].Observed)
	}
	// Намерение down → эффект stop.
	_, effects = state.Reduce(snap3, state.Event{
		Type: state.EventDesiredChanged, Generation: 1, Module: "connection",
		Desired: state.DesiredDown, Version: 3,
	})
	if len(effects) != 1 || effects[0] != state.EffectStop {
		t.Errorf("эффекты = %v, хотим [stop]", effects)
	}
}
