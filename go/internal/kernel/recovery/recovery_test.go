package recovery

import (
	"reflect"
	"testing"
)

// Приёмка D08: прерванное обновление НЕ считается успешным коммитом.
func TestRecovery_InterruptedUpdateNotCommit(t *testing.T) {
	for _, phase := range []UpdatePhase{PhaseChecked, PhaseStaged, PhaseVerified, PhaseRollback} {
		p := Reconstruct(nil, nil, 0, phase)
		if !p.UpdateInterrupted {
			t.Errorf("фаза %s: ожидалось прерывание", phase)
		}
		if p.UpdateCommitted {
			t.Errorf("фаза %s: прерванное обновление помечено коммитом", phase)
		}
	}
}

func TestRecovery_CommittedUpdate(t *testing.T) {
	p := Reconstruct(nil, nil, 0, PhaseCommitted)
	if !p.UpdateCommitted || p.UpdateInterrupted {
		t.Errorf("committed: committed=%v interrupted=%v", p.UpdateCommitted, p.UpdateInterrupted)
	}
}

func TestRecovery_AbortedUpdate(t *testing.T) {
	// Aborted — терминальная фаза отката: не прерывание (сверка не нужна), не коммит.
	p := Reconstruct(nil, nil, 0, PhaseAborted)
	if p.UpdateInterrupted || p.UpdateCommitted {
		t.Errorf("aborted: interrupted=%v committed=%v", p.UpdateInterrupted, p.UpdateCommitted)
	}
}

// Незавершённые операции — на сверку; применённые не повторяются вслепую.
func TestRecovery_PendingOperations(t *testing.T) {
	ops := []OpRecord{
		{Key: "op-applied", Status: "applied"},
		{Key: "op-pending", Status: "pending"},
		{Key: "op-reconciling", Status: "reconciling"},
		{Key: "op-conflict", Status: "conflict"},
	}
	p := Reconstruct(nil, ops, 0, PhaseNone)
	want := []string{"op-conflict", "op-pending", "op-reconciling"}
	if !reflect.DeepEqual(p.Reconcile, want) {
		t.Errorf("Reconcile = %v, хотим %v (applied исключён)", p.Reconcile, want)
	}
}

// Намерение: up → Start, down → Stop (перезапуск worker'ов по намерению).
func TestRecovery_DesiredState(t *testing.T) {
	desired := DesiredState{"vpn": "up", "zapret": "down", "updater": "up"}
	p := Reconstruct(desired, nil, 3, PhaseNone)
	if !reflect.DeepEqual(p.Start, []string{"updater", "vpn"}) {
		t.Errorf("Start = %v", p.Start)
	}
	if !reflect.DeepEqual(p.Stop, []string{"zapret"}) {
		t.Errorf("Stop = %v", p.Stop)
	}
	if p.UndeliveredEvents != 3 {
		t.Errorf("UndeliveredEvents = %d", p.UndeliveredEvents)
	}
}

// План конечен и детерминирован (вечных задач нет): повторный вызов идентичен.
func TestRecovery_FiniteDeterministic(t *testing.T) {
	desired := DesiredState{"b": "up", "a": "up", "c": "down"}
	ops := []OpRecord{{Key: "k2", Status: "pending"}, {Key: "k1", Status: "reconciling"}}
	p1 := Reconstruct(desired, ops, 1, PhaseStaged)
	p2 := Reconstruct(desired, ops, 1, PhaseStaged)
	if !reflect.DeepEqual(p1, p2) {
		t.Errorf("план недетерминирован:\n%+v\n%+v", p1, p2)
	}
	// Сортировка стабильна (порядок входа не влияет на порядок плана).
	if !reflect.DeepEqual(p1.Start, []string{"a", "b"}) {
		t.Errorf("Start не отсортирован: %v", p1.Start)
	}
	if !reflect.DeepEqual(p1.Reconcile, []string{"k1", "k2"}) {
		t.Errorf("Reconcile не отсортирован: %v", p1.Reconcile)
	}
}
