package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// fakeNetDetector — фейковый детектор сети: текущая сеть инъектируема.
type fakeNetDetector struct {
	ssid, gateway, mac string
}

func (f *fakeNetDetector) Current(ctx context.Context) (string, string, string) {
	return f.ssid, f.gateway, f.mac
}

// TestNetworksList — networks.list: текущий ключ и выученные решения.
func TestNetworksList(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetNetworkDetector(&fakeNetDetector{ssid: "wifi", gateway: "192.168.1.1", mac: "aa:bb:cc:dd:ee:ff"})
	s.routingTick()
	out, e := s.dispatch("networks.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	current, _ := out["current"].(string)
	if current != routing.NetworkKey("wifi", "192.168.1.1", "aa:bb:cc:dd:ee:ff") {
		t.Errorf("current = %q", current)
	}
	s.rememberNetwork(current, routing.Remembered{Strategy: "bat1", Server: "n1", AtMS: 1})
	out, _ = s.dispatch("networks.list", map[string]any{})
	networks, _ := out["networks"].(map[string]any)
	if len(networks) != 1 {
		t.Errorf("networks = %v", networks)
	}
}

// TestNetworkChangeResetsEscalation — смена сети: PrevNetworkKey — старый
// ключ, эскалация и гистерезис сброшены, событие networks.changed.
func TestNetworkChangeResetsEscalation(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	detector := &fakeNetDetector{ssid: "home", gateway: "10.0.0.1"}
	s.SetNetworkDetector(detector)
	sub, e := s.bus.Subscribe(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	s.routingTick() // ключ сети A зафиксирован
	b := s.loadPlanBudget()
	b.EscalationAttempts = 3
	b.EscalationFailed = []string{"x"}
	b.MismatchSinceMS = 12345
	s.savePlanBudget(b)
	keyA := s.currentNetworkKey()
	if keyA == "" {
		t.Fatal("ключ сети A не зафиксирован")
	}
	detector.ssid = "work"
	detector.gateway = "10.1.0.1"
	s.routingTick()
	b = s.loadPlanBudget()
	if b.PrevNetworkKey != keyA {
		t.Errorf("PrevNetworkKey = %q, хотим %q", b.PrevNetworkKey, keyA)
	}
	// Гистерезис сброшен; планировщик мог начать отсчёт заново
	// (расхождение решение не меняет) — проверяем, что старое значение ушло.
	if b.EscalationAttempts != 0 || len(b.EscalationFailed) != 0 || b.MismatchSinceMS == 12345 {
		t.Errorf("сброс не выполнен: %+v", b)
	}
	var changed bool
	deadline := time.Now().Add(time.Second)
	for !changed && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if ev.Type == "networks.changed" {
				changed = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !changed {
		t.Error("networks.changed не опубликовано")
	}
	// Повторный такт без смены сети — без событий/сброса.
	s.routingTick()
	if s.currentNetworkKey() == keyA {
		t.Error("ключ не изменился после смены сети")
	}
}
