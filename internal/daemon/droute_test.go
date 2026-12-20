package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeDRoute — DRouteController с учётом вызовов (P1.5.2).
type fakeDRoute struct {
	mu           sync.Mutex
	observed     string
	installs     int
	uninstallals int
}

func (f *fakeDRoute) Status(ctx context.Context) DRouteState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return DRouteState{Observed: f.observed}
}
func (f *fakeDRoute) Install(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installs++
	return nil
}
func (f *fakeDRoute) Uninstall(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uninstallals++
	return nil
}

// TestDRouteInstallUninstall — droute.install/uninstall вызывают адаптер
// и пишут журнал (mutate, идемпотентность по operation_id).
func TestDRouteInstallUninstall(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDRoute{observed: "running"}
	s.SetDRouteController(f)
	if out, e := s.dispatch("droute.install", map[string]any{"operation_id": "op-dr-in"}); e != nil || out["applied"] != true {
		t.Fatalf("install = %v %v", out, e)
	}
	if out, e := s.dispatch("droute.uninstall", map[string]any{"operation_id": "op-dr-out"}); e != nil || out["applied"] != true {
		t.Fatalf("uninstall = %v %v", out, e)
	}
	f.mu.Lock()
	installs, uninstalls := f.installs, f.uninstallals
	f.mu.Unlock()
	if installs != 1 || uninstalls != 1 {
		t.Errorf("install=%d uninstall=%d, хотим 1/1", installs, uninstalls)
	}
	// Повтор install с тем же operation_id — переиспользование результата.
	if _, e := s.dispatch("droute.install", map[string]any{"operation_id": "op-dr-in"}); e != nil {
		t.Fatal(e)
	}
	f.mu.Lock()
	installs = f.installs
	f.mu.Unlock()
	if installs != 1 {
		t.Errorf("install после повтор = %d, хотим 1 (идемпотентность)", installs)
	}
}

// TestDRouteNoAdapter — адаптер не подключён → FEATURE_UNAVAILABLE.
func TestDRouteNoAdapter(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"droute.install", "droute.uninstall"} {
		if _, e := s.dispatch(method, map[string]any{"operation_id": "op-dr-no"}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
			t.Errorf("%s: %v, хотим FEATURE_UNAVAILABLE", method, e)
		}
	}
}

// TestRoutingStateDRouteDesired — droute_enabled → services.droute.desired
// on; по умолчанию off.
func TestRoutingStateDRouteDesired(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetDRouteController(&fakeDRoute{observed: "running"})
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-dr-mode",
		"patch":               map[string]any{"droute_enabled": true},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	services, _ := out["services"].(map[string]any)
	dr, _ := services["droute"].(map[string]any)
	if dr["desired"] != "on" {
		t.Errorf("services.droute.desired = %v, хотим on", dr["desired"])
	}
	if dr["observed"] != "running" {
		t.Errorf("services.droute.observed = %v, хотим running", dr["observed"])
	}
}
