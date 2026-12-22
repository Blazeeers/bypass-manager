package daemon

import (
	"testing"
	"time"
)

// P1.4.3: политика TUN и совместимость с zapret/системным прокси.

// TestTunObservedProxyOff — TUN наблюдён (исполнитель TUN=true): системный
// прокси не включается, routing.state.tun.observed=="on".
func TestTunObservedProxyOff(t *testing.T) {
	s, ex, sp := routingTestServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	ex.mu.Lock()
	ex.status.TUN = true
	ex.mu.Unlock()
	patchSetting(t, s, "op-tun-obs", map[string]any{"tun_enabled": true})
	plannerNow(s, time.Now())
	s.routingTick()
	applies, _ := sp.counts()
	if applies != 0 {
		t.Errorf("Apply = %d при TUN, хотим 0", applies)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	tun, _ := out["tun"].(map[string]any)
	if tun["observed"] != "on" || tun["desired"] != true {
		t.Errorf("tun = %v, хотим desired=true observed=on", tun)
	}
}

// TestTunEnabledReconfigure — tun_enabled=true при TUN off: план даёт
// ActTunStart → reconfigure (исполнитель перезапустится с FullTunnel).
func TestTunEnabledReconfigure(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	patchSetting(t, s, "op-tun-on", map[string]any{"tun_enabled": true})
	plannerNow(s, time.Now())
	s.routingTick()
	if *restarts != 1 {
		t.Errorf("reconfigure = %d, хотим 1 (ActTunStart)", *restarts)
	}
}

// TestTunDisabledRestore — прокси включён (TUN off); включение TUN
// снимает системный прокси (Restore).
func TestTunDisabledRestore(t *testing.T) {
	s, ex, sp := routingTestServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	plannerNow(s, time.Now())
	s.routingTick() // прокси включён (TUN off)
	applies, _ := sp.counts()
	if applies != 1 {
		t.Fatalf("Apply = %d, хотим 1", applies)
	}
	ex.mu.Lock()
	ex.status.TUN = true
	ex.mu.Unlock()
	patchSetting(t, s, "op-tun-on2", map[string]any{"tun_enabled": true})
	plannerNow(s, time.Now().Add(time.Second))
	s.routingTick()
	_, restores := sp.counts()
	if restores != 1 {
		t.Errorf("Restore = %d, хотим 1 (TUN снимает прокси)", restores)
	}
}

func TestPlannerDoesNotRecreateDeadTunnel(t *testing.T) {
	s, _, calls := plannerServer(t)
	patchSetting(t, s, "dead-tunnel", map[string]any{"capture_mode": "tun_split"})
	ex := s.currentExecutor().(*fakeExecutor)
	ex.mu.Lock()
	ex.status = ExecutorStatus{Engine: "xray", Path: "unavailable"}
	ex.mu.Unlock()
	s.routingTick()
	if *calls != 0 {
		t.Fatal("routing planner restarted a failed executor")
	}
}
