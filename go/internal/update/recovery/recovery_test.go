package recovery

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/update/install"
)

func journalUpTo(phase install.Phase) []install.Record {
	var records []install.Record
	for _, p := range install.SortedPhases() {
		records = append(records, install.Record{Phase: p, InstallID: "i-1", Version: "2.0.0"})
		if p == phase {
			break
		}
	}
	return records
}

func TestDecideMatrix(t *testing.T) {
	cases := []struct {
		name  string
		state State
		want  string
	}{
		{"пустой журнал + сборка", State{ActiveBuild: "1.9.0", Schema: 2, SchemaSupported: 2}, ActionContinue},
		{"пустой журнал + нет сборки", State{Schema: 2, SchemaSupported: 2}, ActionFresh},
		{"пустой журнал + схема новее", State{ActiveBuild: "1.9.0", Schema: 3, SchemaSupported: 2}, ActionReadonly},
		{"коммит + схема ок", State{Journal: journalUpTo(install.PhaseCommitted), ActiveBuild: "2.0.0", Schema: 2, SchemaSupported: 2}, ActionContinue},
		{"коммит + схема несовместима + резерв", State{Journal: journalUpTo(install.PhaseCommitted), ActiveBuild: "2.0.0", Backup: "1.9.0", Schema: 3, SchemaSupported: 2}, ActionRollback},
		{"коммит + схема несовместима + нет резерва", State{Journal: journalUpTo(install.PhaseCommitted), ActiveBuild: "2.0.0", Schema: 3, SchemaSupported: 2}, ActionReadonly},
		{"прервано на switched + резерв", State{Journal: journalUpTo(install.PhaseSwitched), ActiveBuild: "", Backup: "1.9.0", Schema: 2, SchemaSupported: 2}, ActionRollback},
		{"прервано на staged + нет резерва", State{Journal: journalUpTo(install.PhaseStaged), ActiveBuild: "1.9.0", Schema: 2, SchemaSupported: 2}, ActionReadonly},
		{"прервано на checked + резерв", State{Journal: journalUpTo(install.PhaseChecked), ActiveBuild: "1.9.0", Backup: "1.9.0", Schema: 2, SchemaSupported: 2}, ActionRollback},
	}
	for _, c := range cases {
		got := Decide(c.state)
		if got.Action != c.want {
			t.Errorf("%s: %s, хотим %s (%s)", c.name, got.Action, c.want, got.Reason)
		}
		if got.Reason == "" {
			t.Errorf("%s: пустая причина", c.name)
		}
	}
}

// TestDecideDeterministic — повторное восстановление из той же точки даёт
// тот же итог (детерминизм и конечность).
func TestDecideDeterministic(t *testing.T) {
	state := State{Journal: journalUpTo(install.PhaseVerified), ActiveBuild: "2.0.0", Backup: "1.9.0", Schema: 2, SchemaSupported: 2}
	first := Decide(state)
	for i := 0; i < 10; i++ {
		if got := Decide(state); got != first {
			t.Fatalf("повтор #%d: %+v != %+v", i, got, first)
		}
	}
}

// TestDecideCommittedNotInterrupted — прерванное обновление ≠ коммит:
// только committed считается коммитом.
func TestDecideCommittedNotInterrupted(t *testing.T) {
	for _, p := range install.SortedPhases() {
		if p == install.PhaseCommitted {
			continue
		}
		state := State{Journal: journalUpTo(p), ActiveBuild: "1.9.0", Schema: 2, SchemaSupported: 2}
		if got := Decide(state); got.Action == ActionContinue && got.Reason != "" {
			// continue допустим только если нет прерывания... прерывание есть:
			t.Errorf("фаза %s: прерванная установка получила continue", p)
		}
	}
}
