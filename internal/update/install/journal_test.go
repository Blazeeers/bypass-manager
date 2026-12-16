package install

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPhaseTable(t *testing.T) {
	// Линейный порядок и предшественники.
	phases := SortedPhases()
	if len(phases) != 7 {
		t.Fatalf("фаз = %d, хотим 7", len(phases))
	}
	for i, p := range phases {
		preds := Predecessors(p)
		if i == 0 {
			if len(preds) != 1 || preds[0] != PhaseNone {
				t.Errorf("%s: предшественники %v", p, preds)
			}
			continue
		}
		if len(preds) != 1 || preds[0] != phases[i-1] {
			t.Errorf("%s: предшественники %v, хотим %s", p, preds, phases[i-1])
		}
	}
	if p, ok := PhaseFromString("backed_up"); !ok || p != PhaseBackedUp {
		t.Errorf("PhaseFromString: %v %v", p, ok)
	}
	if _, ok := PhaseFromString("мусор"); ok {
		t.Error("неизвестная фаза")
	}
}

func TestTransactionHappyPath(t *testing.T) {
	dir := t.TempDir()
	j, err := NewJournal(filepath.Join(dir, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	tx := NewTransaction("install-1", "2.0.0", dir, j)
	actions := map[Phase]bool{}
	for _, p := range SortedPhases() {
		tx.SetAction(p, func() error { actions[p] = true; return nil })
	}
	clock := int64(1000)
	tx.SetClock(func() int64 { return clock })
	for _, p := range SortedPhases() {
		if err := tx.Advance(p); err != nil {
			t.Fatalf("фаза %s: %v", p, err)
		}
		if !actions[p] {
			t.Errorf("фаза %s: действие не выполнено", p)
		}
		// Файл-подтверждение на месте.
		if _, err := os.Stat(ConfirmPath(dir, "install-1", p)); err != nil {
			t.Errorf("подтверждение %s: %v", p, err)
		}
	}
	if !tx.Committed() {
		t.Error("установка не завершена")
	}
	// Журнал переживает «процесс»: перечитываем.
	j2, _ := NewJournal(filepath.Join(dir, "updates"))
	records, err := j2.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 7 {
		t.Fatalf("записей = %d, хотим 7", len(records))
	}
	for i, rec := range records {
		if rec.Phase != SortedPhases()[i] {
			t.Errorf("запись %d: фаза %s", i, rec.Phase)
		}
		if rec.Version != "2.0.0" || rec.At != 1000 {
			t.Errorf("запись %d: %+v", i, rec)
		}
	}
	last, ok := j2.Last()
	if !ok || last.Phase != PhaseCommitted {
		t.Errorf("Last = %+v", last)
	}
}

func TestTransactionBadTransition(t *testing.T) {
	dir := t.TempDir()
	j, _ := NewJournal(filepath.Join(dir, "updates"))
	tx := NewTransaction("install-1", "2.0.0", dir, j)
	// Прыжок через фазу — ошибка.
	if err := tx.Advance(PhaseStaged); err == nil {
		t.Error("прыжок checked→staged из none должен отвергаться")
	}
	if err := tx.Advance(PhaseChecked); err != nil {
		t.Fatal(err)
	}
	if err := tx.Advance(PhaseVerified); err == nil {
		t.Error("прыжок через фазы должен отвергаться")
	}
	// Действие упало — фаза не достигнута, журнал не пишется.
	tx.SetAction(PhaseStaged, func() error { return errors.New("сбой распаковки") })
	if err := tx.Advance(PhaseStaged); err == nil {
		t.Error("сбой действия должен отвергаться")
	}
	if tx.Current() != PhaseChecked {
		t.Errorf("текущая фаза = %s, хотим checked", tx.Current())
	}
	records, _ := j.Read()
	if len(records) != 1 {
		t.Errorf("записей = %d, хотим 1 (только checked)", len(records))
	}
}

func TestTransactionCompensation(t *testing.T) {
	dir := t.TempDir()
	j, _ := NewJournal(filepath.Join(dir, "updates"))
	tx := NewTransaction("install-1", "2.0.0", dir, j)
	rolledBack := false
	tx.SetAction(PhaseSwitched, func() error { return nil })
	tx.SetCompensation(PhaseSwitched, func() error { rolledBack = true; return nil })
	if err := tx.Advance(PhaseChecked); err != nil {
		t.Fatal(err)
	}
	if err := tx.Advance(PhaseStaged); err != nil {
		t.Fatal(err)
	}
	if err := tx.Advance(PhaseQuiesced); err != nil {
		t.Fatal(err)
	}
	if err := tx.Advance(PhaseBackedUp); err != nil {
		t.Fatal(err)
	}
	if err := tx.Advance(PhaseSwitched); err != nil {
		t.Fatal(err)
	}
	if err := tx.Compensate(); err != nil {
		t.Fatal(err)
	}
	if !rolledBack {
		t.Error("компенсация switched не выполнена")
	}
	// Без компенсации фаза — no-op.
	tx2 := NewTransaction("install-2", "2.0.0", dir, j)
	if err := tx2.Compensate(); err != nil {
		t.Errorf("no-op компенсация: %v", err)
	}
}
