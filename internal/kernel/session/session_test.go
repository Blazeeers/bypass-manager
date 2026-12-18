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
