package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeTgwsRec — TgwsController с учётом вызовов (P1.5.1).
type fakeTgwsRec struct {
	mu       sync.Mutex
	observed string
	restarts int
}

func (f *fakeTgwsRec) Status(ctx context.Context) TgwsState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return TgwsState{Observed: f.observed}
}
func (f *fakeTgwsRec) Start(ctx context.Context) error { return nil }
func (f *fakeTgwsRec) Stop(ctx context.Context) error  { return nil }
func (f *fakeTgwsRec) Restart(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	return nil
}

// TestTgwsRestart — tgws.restart вызывает Restart адаптера и пишет журнал
// с operation_id (mutate, идемпотентность по operation_id).
func TestTgwsRestart(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeTgwsRec{observed: "running"}
	s.SetTgwsController(f)
	out, e := s.dispatch("tgws.restart", map[string]any{"operation_id": "op-tgws-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["restarted"] != true {
		t.Errorf("restarted = %v, хотим true", out["restarted"])
	}
	f.mu.Lock()
	restarts := f.restarts
	f.mu.Unlock()
	if restarts != 1 {
		t.Errorf("Restart = %d, хотим 1", restarts)
	}
	// Повтор с тем же operation_id — переиспользование результата (журнал).
	if _, e := s.dispatch("tgws.restart", map[string]any{"operation_id": "op-tgws-1"}); e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	restarts = f.restarts
	f.mu.Unlock()
	if restarts != 1 {
		t.Errorf("Restart после повтор = %d, хотим 1 (идемпотентность)", restarts)
	}
}

// TestTgwsRestartMissingOpID — без operation_id InvalidParams.
func TestTgwsRestartMissingOpID(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetTgwsController(&fakeTgwsRec{observed: "running"})
	if _, e := s.dispatch("tgws.restart", map[string]any{}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("%v, хотим InvalidParams", e)
	}
}

// TestTgwsNoAdapter — адаптер не подключён → FEATURE_UNAVAILABLE.
func TestTgwsNoAdapter(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("tgws.restart", map[string]any{"operation_id": "op-tgws-no"}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Errorf("%v, хотим FEATURE_UNAVAILABLE", e)
	}
}

// TestRoutingStateTgwsDesired — telegram_mode=tgws → services.tgws.desired
// on; tgws_manual_off → off.
func TestRoutingStateTgwsDesired(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetTgwsController(&fakeTgwsRec{observed: "running"})
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-tgws-mode",
		"patch":               map[string]any{"telegram_mode": "tgws"},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	services, _ := out["services"].(map[string]any)
	tgws, _ := services["tgws"].(map[string]any)
	if tgws["desired"] != "on" {
		t.Errorf("services.tgws.desired = %v, хотим on", tgws["desired"])
	}
	if tgws["observed"] != "running" {
		t.Errorf("services.tgws.observed = %v, хотим running", tgws["observed"])
	}
	// Ручной выключ → desired off.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-tgws-off",
		"patch":               map[string]any{"tgws_manual_off": true},
		"expected_config_rev": json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e = s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	services, _ = out["services"].(map[string]any)
	tgws, _ = services["tgws"].(map[string]any)
	if tgws["desired"] != "off" {
		t.Errorf("services.tgws.desired = %v, хотим off (manual_off)", tgws["desired"])
	}
}
