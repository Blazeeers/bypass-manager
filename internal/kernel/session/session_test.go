package session

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestAllowedTable — таблица переходов: разрешённые и запрещённые пары.
func TestAllowedTable(t *testing.T) {
	allowed := [][2]string{
		{Stopped, Starting}, {Starting, Running}, {Starting, Degraded}, {Starting, Stopping},
		{Running, Starting}, {Running, Stopping}, {Running, Degraded}, {Running, Stopped},
		{Degraded, Starting}, {Degraded, Stopping}, {Degraded, Stopped},
		{Stopping, Stopped}, {Stopping, Degraded}, {Stopping, Recovery},
		{Starting, Recovery}, {Recovery, Starting}, {Recovery, Stopping}, {Recovery, Stopped},
	}
	for _, p := range allowed {
		if !Allowed(p[0], p[1]) {
			t.Errorf("%s -> %s: переход запрещён, но должен быть разрешён", p[0], p[1])
		}
	}
	denied := [][2]string{
		{Stopped, Running}, {Stopped, Stopped}, {Stopped, Degraded},
		{Running, Running}, {Stopped, Recovery}, {Degraded, Running},
		{Starting, Stopped}, {Recovery, Running}, {Recovery, Degraded},
	}
	for _, p := range denied {
		if Allowed(p[0], p[1]) {
			t.Errorf("%s -> %s: переход разрешён, но должен быть запрещён", p[0], p[1])
		}
	}
}

// TestNormalizeState — пустое состояние равно stopped; неизвестное — degraded.
func TestNormalizeState(t *testing.T) {
	cases := map[string]string{
		"":         Stopped,
		Stopped:    Stopped,
		Starting:   Starting,
		Running:    Running,
		Stopping:   Stopping,
		Degraded:   Degraded,
		Recovery:   Recovery,
		"мусор":    Degraded,
		"running ": Degraded,
		"STARTING": Degraded,
	}
	for in, want := range cases {
		if got := NormalizeState(in); got != want {
			t.Errorf("NormalizeState(%q) = %q, хотим %q", in, got, want)
		}
	}
}

// TestDecideStopBranches — ветки connection.stop (M02): stopping → unknown
// (OUTCOME_UNKNOWN, status=stopping); stopped → already; прочие состояния →
// proceed. Негативный контроль: пустое состояние — stopped (already),
// неизвестное — degraded (proceed).
func TestDecideStopBranches(t *testing.T) {
	cases := []struct {
		state  string
		branch string
	}{
		{Stopping, StopUnknown},
		{Stopped, StopAlready},
		{"", StopAlready}, // пустое = stopped
		{Running, StopProceed},
		{Degraded, StopProceed},
		{Starting, StopProceed},
		{Recovery, StopProceed},
		{"мусор", StopProceed}, // неизвестное = degraded
	}
	for _, c := range cases {
		d := DecideStop(c.state)
		if d.Branch != c.branch {
			t.Errorf("DecideStop(%q).Branch = %q, хотим %q", c.state, d.Branch, c.branch)
		}
	}
	unk := DecideStop(Stopping)
	if unk.Response != protocol.KindOutcomeUnknown || unk.Status != Stopping {
		t.Errorf("unknown-ветка: Response=%q Status=%q, хотим OUTCOME_UNKNOWN/stopping", unk.Response, unk.Status)
	}
	// Негативный контроль: proceed-ветка не несёт кода ответа.
	if d := DecideStop(Running); d.Response != "" || d.Status != "" {
		t.Errorf("proceed-ветка: Response=%q Status=%q, хотим пустые", d.Response, d.Status)
	}
}

// TestDecidePanic — panic доступен из любого состояния: цель stopped,
// наблюдение panic (прямой Save обходит таблицу переходов).
func TestDecidePanic(t *testing.T) {
	for _, state := range []string{Stopped, Starting, Running, Stopping, Degraded, Recovery, "", "мусор"} {
		target, obs := DecidePanic(state)
		if target != Stopped || obs != ObsPanic {
			t.Errorf("DecidePanic(%q) = (%q, %q), хотим (%q, %q)", state, target, obs, Stopped, ObsPanic)
		}
	}
}

// TestDecideRecover — startup-сверка (M02): running устарел → stopped;
// незавершённый переход → recovery; прочие состояния без изменений.
// Негативный контроль: stopped/degraded/recovery не меняются.
func TestDecideRecover(t *testing.T) {
	cases := map[string]string{
		Running:  Stopped,
		Starting: Recovery,
		Stopping: Recovery,
		Stopped:  "",
		Degraded: "",
		Recovery: "",
		"":       "", // пустое = stopped
		"мусор":  "", // неизвестное = degraded
	}
	for in, want := range cases {
		if got := DecideRecover(in); got != want {
			t.Errorf("DecideRecover(%q) = %q, хотим %q", in, got, want)
		}
	}
}

// TestDecideResume — автоматическое возобновление после обновления (D07/M02):
// допустимо только для stopped после startup-сверки; panic и ручной Stop
// приоритетны; recovery/degraded требуют явного действия; живой сеанс не
// возобновляется. Негативный контроль всех состояний.
func TestDecideResume(t *testing.T) {
	cases := []struct {
		state         string
		observation   string
		panicDisabled bool
		wantAllow     bool
		wantReason    string
	}{
		{Stopped, ObsStartupReconcile, false, true, ""},
		{Stopped, ObsClientStop, false, false, ReasonResumeManualStop},
		{Stopped, ObsPanic, false, false, ReasonResumeManualStop},
		{Stopped, ObsStateOnly, false, false, ReasonResumeManualStop},
		{Stopped, ObsStartupReconcile, true, false, ReasonPanicDisabled},
		{Running, ObsSupervisorWorker, false, false, ReasonResumeSessionAlive},
		{Starting, ObsPending, false, false, ReasonResumeSessionAlive},
		{Stopping, ObsClientStop, false, false, ReasonResumeSessionAlive},
		{Recovery, ObsStartupReconcile, false, false, ReasonResumeManualActionRequired},
		{Degraded, ObsWorkerUnavailable, false, false, ReasonResumeManualActionRequired},
		{"", ObsStartupReconcile, false, true, ""},                                     // пустое = stopped
		{"мусор", ObsStartupReconcile, false, false, ReasonResumeManualActionRequired}, // неизвестное = degraded
	}
	for _, c := range cases {
		got := DecideResume(c.state, c.observation, c.panicDisabled)
		if got.Allow != c.wantAllow || got.Reason != c.wantReason {
			t.Errorf("DecideResume(%q, %q, %v) = %+v, хотим allow=%v reason=%q",
				c.state, c.observation, c.panicDisabled, got, c.wantAllow, c.wantReason)
		}
	}
}

// TestStartOutcomes — чистые исходы Start (PR 07): потерянный ответ фиксируется
// только журналом (pending, состояние без изменения); отказ до эффекта —
// причиной отказа (failed, degraded, BUSY).
func TestStartOutcomes(t *testing.T) {
	lost := StartLostResponse()
	if lost.Journal != "pending" {
		t.Errorf("потерянный ответ: Journal = %q, хотим pending", lost.Journal)
	}
	if lost.State != "" {
		t.Errorf("потерянный ответ: State = %q, хотим пустое (состояние не меняется)", lost.State)
	}
	if lost.Response != protocol.KindOutcomeUnknown {
		t.Errorf("потерянный ответ: Response = %q, хотим OUTCOME_UNKNOWN", lost.Response)
	}
	pre := StartPreEffect("WORKER_START_CANCELLED")
	if pre.Journal != "failed" {
		t.Errorf("отказ до эффекта: Journal = %q, хотим failed", pre.Journal)
	}
	if pre.State != Degraded {
		t.Errorf("отказ до эффекта: State = %q, хотим degraded", pre.State)
	}
	if pre.Reason != "WORKER_START_CANCELLED" {
		t.Errorf("отказ до эффекта: Reason = %q", pre.Reason)
	}
	if pre.Response != protocol.KindBusy {
		t.Errorf("отказ до эффекта: Response = %q, хотим BUSY", pre.Response)
	}
}
