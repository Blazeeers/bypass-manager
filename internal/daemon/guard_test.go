package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"testing"
	"time"
)

const guardID = "1234567890abcdef1234567890abcdef"

type testGuard struct {
	freshFakeExecutor
	scope      string
	armed      int
	disconnect bool
}

func (g *testGuard) GuardEnabled() bool { return true }
func (g *testGuard) GuardCall(q guardipc.Request) (guardipc.Report, error) {
	if q.Action == "arm" {
		g.armed++
	}
	if g.disconnect {
		return guardipc.Report{}, guardipc.ErrUnavailable
	}
	r := guardipc.Report{Scope: g.scope, Instance: guardID, State: "unarmed", CanArm: true, Measured: time.Now().UnixMilli()}
	if g.armed > 0 {
		r.State = "armed"
		r.CanArm = false
		r.Handle = 1
	}
	return r, nil
}

// TestGuardIndependentOfExecutor — M11: щит работает через отдельный порт,
// не завися от исполнителя сеанса и запуска TUN. Адаптер щита задан отдельно;
// исполнителя сеанса нет.
func TestGuardIndependentOfExecutor(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &testGuard{}
	s.SetGuardAdapter(g) // отдельный порт щита; SetSessionExecutor не вызывается
	if s.currentExecutor() != nil {
		t.Fatal("исполнитель сеанса не должен быть задан")
	}
	p := map[string]any{"operation_id": "guard-only", "instance_id": guardID}
	result, e := s.dispatch("guard.arm", p)
	if e != nil || result["state"] != "armed" || g.armed != 1 {
		t.Fatal(result, e, g.armed)
	}
}

// TestGuardUnavailableExplicit — щит без адаптера: явный FEATURE_UNAVAILABLE,
// тихого возврата к режиму только TUN нет.
func TestGuardUnavailableExplicit(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Ни адаптера щита, ни исполнителя — щит недоступен.
	if _, e := s.dispatch("guard.arm", map[string]any{
		"operation_id": "no-guard", "instance_id": guardID,
	}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Fatalf("ожидался FEATURE_UNAVAILABLE: %v", e)
	}
}

func TestGuardActivation(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &testGuard{}
	s.SetSessionExecutor(g)
	p := map[string]any{"operation_id": "once", "instance_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if _, e := s.dispatch("guard.arm", p); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatal(e)
	}
	p["instance_id"] = guardID
	for range 2 {
		result, e := s.dispatch("guard.arm", p)
		if e != nil || result["state"] != "armed" || g.armed != 1 {
			t.Fatal(result, e, g.armed)
		}
	}
	p["operation_id"] = "different"
	if _, e := s.dispatch("guard.arm", p); e == nil || e.Kind != protocol.KindPermissionDenied {
		t.Fatal(e)
	}
	g.disconnect = true
	if h := s.guardHealth(); h["state"] != "unknown" || h["traffic"] != nil {
		t.Fatal(h)
	}
}
func TestGuardIntervals(t *testing.T) {
	var s series
	r := guardipc.Report{State: "armed", Instance: guardID, Handle: 2}
	for i := 0; i <= 70; i++ {
		r.Measured = int64(i) * 1000
		r.Counters = &guardipc.Reading{Index: 4, RX: uint64(i) * 3}
		h := s.record(r)
		if h["stats_available"] != true {
			t.Fatal(h)
		}
	}
	if len(s.points) != 60 || s.points[0]["rx_bytes"] != uint64(3) || s.points[0]["tx_bytes"] != uint64(0) {
		t.Fatal(s.points)
	}
	r.Counters = &guardipc.Reading{Index: 4, RX: 1}
	r.Measured += 1000
	s.record(r)
	if len(s.points) != 0 {
		t.Fatal("counter reset not handled")
	}
	r.Measured += 1000
	s.record(r)
	r.Measured += 1000
	r.Handle++
	s.record(r)
	if len(s.points) != 0 {
		t.Fatal("mixed guard generations")
	}
}

func TestGuardNamespaceRequiresExplicitConsent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &testGuard{scope: "namespace"}
	s.SetSessionExecutor(g)
	p := map[string]any{"operation_id": "strict", "instance_id": guardID}
	for _, scope := range []string{"", "ipv4-host"} {
		if scope != "" {
			p["scope"] = scope
		}
		if _, e := s.dispatch("guard.arm", p); e == nil || e.Kind != protocol.KindPermissionDenied || g.armed != 0 {
			t.Fatal(scope, e)
		}
	}
	p["scope"] = "namespace"
	result, e := s.dispatch("guard.arm", p)
	if e != nil || result["scope"] != "namespace" || g.armed != 1 {
		t.Fatal(result, e)
	}
}
