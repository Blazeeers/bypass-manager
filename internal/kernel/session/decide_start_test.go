package session

// Модельные решения чистого перехода Start (S02–S08): демон и модель
// используют одну функцию DecideStart.

import (
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

var decideNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// TestDecideStartConfigRejected — S02: неполная конфигурация отклоняется до
// запуска: без состояний и намерений эффектов, ответ BUSY.
func TestDecideStartConfigRejected(t *testing.T) {
	snap := Snapshot{State: Stopped, ConfigMissing: []string{"mode", "catalog"}}
	d := DecideStart(snap, StartCommand{Kind: CmdStart}, decideNow)
	if d.State != "" || len(d.Intents) != 0 {
		t.Errorf("отклонено до запуска: state=%q intents=%v", d.State, d.Intents)
	}
	if d.Response != protocol.KindBusy {
		t.Errorf("response = %q, хотим BUSY", d.Response)
	}
}

// TestDecideStartAccepted — команда при полной конфигурации: starting,
// упорядоченные намерения, журнал pending.
func TestDecideStartAccepted(t *testing.T) {
	d := DecideStart(Snapshot{State: Stopped}, StartCommand{Kind: CmdStart}, decideNow)
	if d.State != Starting {
		t.Errorf("state = %q, хотим starting", d.State)
	}
	want := []string{IntentSaveIntent, IntentSpawnWorker, IntentConfirmReady, IntentSaveRunning, IntentJournalDone}
	if len(d.Intents) != len(want) {
		t.Fatalf("intents = %v, хотим %v", d.Intents, want)
	}
	for i := range want {
		if d.Intents[i] != want[i] {
			t.Errorf("intents[%d] = %q, хотим %q", i, d.Intents[i], want[i])
		}
	}
	if d.Journal != "pending" {
		t.Errorf("journal = %q, хотим pending", d.Journal)
	}
}

// TestDecideStartFailureReasons — S03/S04/S05: ошибка spawn отличается от
// тайм-аута Ready; выход до Ready имеет отдельную причину; отмена — отдельно.
func TestDecideStartFailureReasons(t *testing.T) {
	cases := map[string]string{
		ObsSpawnFailed:   ReasonWorkerRestartFailed,
		ObsReadyTimeout:  ReasonWorkerReadyTimeout,
		ObsWorkerExit:    ReasonWorkerExitBeforeReady,
		ObsStopOldFailed: ReasonExecutorStopFailed,
		ObsCancelled:     ReasonWorkerStartCancelled,
	}
	for kind, wantReason := range cases {
		d := DecideStart(Snapshot{State: Starting, Generation: 1}, StartCommand{Kind: kind}, decideNow)
		if d.Reason != wantReason {
			t.Errorf("%s: reason = %q, хотим %q", kind, d.Reason, wantReason)
		}
		if d.State != Degraded || d.Journal != "failed" || d.Response != protocol.KindBusy {
			t.Errorf("%s: state=%q journal=%q response=%q", kind, d.State, d.Journal, d.Response)
		}
	}
	// Ошибка spawn отличается от тайм-аута (S03).
	spawnD := DecideStart(Snapshot{}, StartCommand{Kind: ObsSpawnFailed}, decideNow)
	timeoutD := DecideStart(Snapshot{}, StartCommand{Kind: ObsReadyTimeout}, decideNow)
	if spawnD.Reason == timeoutD.Reason {
		t.Errorf("spawn и тайм-аут неразличимы: %q", spawnD.Reason)
	}
}

// TestDecideStartLateReadyIgnored — S06: позднее Ready старого поколения
// игнорируется: без перехода и эффектов.
func TestDecideStartLateReadyIgnored(t *testing.T) {
	snap := Snapshot{State: Starting, Generation: 2}
	d := DecideStart(snap, StartCommand{Kind: ObsWorkerReady, ObsGen: 1}, decideNow)
	if d.State != "" || len(d.Intents) != 0 {
		t.Errorf("поздний Ready не проигнорирован: state=%q intents=%v", d.State, d.Intents)
	}
	// Ready текущего поколения подтверждает.
	d2 := DecideStart(snap, StartCommand{Kind: ObsWorkerReady, ObsGen: 2}, decideNow)
	if d2.State != Running || d2.Journal != "completed" {
		t.Errorf("Ready текущего поколения: state=%q journal=%q", d2.State, d2.Journal)
	}
}

// TestDecideStartIntentFailed — S07: ошибка записи намерения исключает
// запуск: без состояний и эффектов, INTERNAL_ERROR.
func TestDecideStartIntentFailed(t *testing.T) {
	d := DecideStart(Snapshot{State: Stopped}, StartCommand{Kind: ObsIntentFailed}, decideNow)
	if d.State != "" || len(d.Intents) != 0 {
		t.Errorf("запуск не исключён: state=%q intents=%v", d.State, d.Intents)
	}
	if d.Response != protocol.KindInternalError {
		t.Errorf("response = %q, хотим INTERNAL_ERROR", d.Response)
	}
}

// TestDecideStartOutcomeLost — S08: потеря итоговой записи после эффекта:
// итог не подтверждён (OUTCOME_UNKNOWN, журнал pending, состояние без изменения).
func TestDecideStartOutcomeLost(t *testing.T) {
	d := DecideStart(Snapshot{State: Starting, Generation: 1}, StartCommand{Kind: ObsOutcomeLost}, decideNow)
	if d.State != "" {
		t.Errorf("state = %q, хотим пустое (состояние не меняется)", d.State)
	}
	if d.Journal != "pending" {
		t.Errorf("journal = %q, хотим pending", d.Journal)
	}
	if d.Response != protocol.KindOutcomeUnknown {
		t.Errorf("response = %q, хотим OUTCOME_UNKNOWN", d.Response)
	}
}

// TestDecideStartPure — функция чистая: два вызова с одинаковыми входами
// дают равные решения; вход не мутируется.
func TestDecideStartPure(t *testing.T) {
	snap := Snapshot{State: Starting, Generation: 1, ConfigMissing: nil}
	cmd := StartCommand{Kind: CmdRestart}
	a := DecideStart(snap, cmd, decideNow)
	b := DecideStart(snap, cmd, decideNow)
	if a.State != b.State || a.Journal != b.Journal || a.Response != b.Response || a.Reason != b.Reason {
		t.Errorf("решения расходятся: %+v != %+v", a, b)
	}
	if len(a.Intents) != len(b.Intents) {
		t.Errorf("намерения расходятся: %v != %v", a.Intents, b.Intents)
	}
	if snap.State != Starting || snap.Generation != 1 || len(cmd.Kind) == 0 {
		t.Errorf("вход мутирован: %+v", snap)
	}
}

func TestRestartOrdersStopBeforeSpawn(t *testing.T) {
	got := DecideStart(Snapshot{State: Running}, StartCommand{Kind: CmdRestart}, decideNow)
	want := []string{IntentSaveIntent, IntentStopExecutor, IntentSpawnWorker, IntentConfirmReady, IntentSaveRunning, IntentJournalDone}
	if len(got.Intents) != len(want) {
		t.Fatal(got.Intents)
	}
	for i, v := range want {
		if got.Intents[i] != v {
			t.Fatal(got.Intents)
		}
	}
}
