package daemon

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// P1.3: интеграционный фейковый набор — эскалация, тумблер off→on,
// самолечение zapret, плановый аудит. Образец — routing_planner_test.go.

func patchSetting(t *testing.T, s *Server, opID string, patch map[string]any) {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        opID,
		"patch":               patch,
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	}); e != nil {
		t.Fatal(e)
	}
}

func seedHealth(t *testing.T, s *Server, now time.Time, items ...map[string]any) {
	t.Helper()
	report := map[string]any{
		"at_ms":          now.UnixMilli(),
		"fresh_until_ms": now.Add(time.Hour).UnixMilli(),
		"items":          items,
	}
	raw, _ := json.Marshal(report)
	if _, e := s.healthStore().Save(func(st *storage.State) { st.Data["report"] = string(raw) }); e != nil {
		t.Fatal(e)
	}
}

// TestPlannerEscalation — VPN-путь bad (сессия не работает) + сломанный
// youtube: оверрайд escalation, попытка учтена, reconfigure выполнен.
func TestPlannerEscalation(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	ex, ok := s.currentExecutor().(*fakeExecutor)
	if !ok {
		t.Fatal("исполнитель не fakeExecutor")
	}
	ex.mu.Lock()
	ex.status = ExecutorStatus{Running: false} // VPN down
	ex.mu.Unlock()
	now := time.Now()
	seedHealth(t, s, now, map[string]any{"id": "youtube", "path": "direct", "state": "bad", "at_ms": now.UnixMilli()})
	plannerNow(s, now)
	s.routingTick()
	layers := s.loadLayers()
	if len(layers.Escalation) == 0 {
		t.Fatal("оверрайд escalation не применён")
	}
	b := s.loadPlanBudget()
	if b.EscalationAttempts != 1 {
		t.Errorf("attempts = %d, хотим 1", b.EscalationAttempts)
	}
	if b.LastEscalationAtMS != now.UnixMilli() {
		t.Errorf("LastEscalationAtMS = %d, хотим %d", b.LastEscalationAtMS, now.UnixMilli())
	}
	if *restarts != 1 {
		t.Errorf("reconfigure = %d, хотим 1", *restarts)
	}
}

// TestPlannerEscalationRemovedOnNetworkChange — смена сети снимает
// эскалацию: слой пуст, попытки сброшены.
func TestPlannerEscalationRemovedOnNetworkChange(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	detector := &fakeNetDetector{ssid: "home", gateway: "10.0.0.1"}
	s.SetNetworkDetector(detector)
	now := time.Now()
	plannerNow(s, now)
	s.routingTick() // ключ сети A зафиксирован
	s.saveLayers(routing.Layers{Escalation: []routing.Override{
		{Domain: "youtube.com", Path: routing.PathProxy, Source: routing.SourceEscalation, AtMS: now.UnixMilli()},
	}})
	b := s.loadPlanBudget()
	b.EscalationAttempts = 1
	b.LastEscalationAtMS = now.UnixMilli()
	s.savePlanBudget(b)
	detector.ssid = "work"
	detector.gateway = "10.1.0.1"
	plannerNow(s, now.Add(time.Second))
	s.routingTick()
	if len(s.loadLayers().Escalation) != 0 {
		t.Fatal("эскалация не снята при смене сети")
	}
	b = s.loadPlanBudget()
	if b.EscalationAttempts != 0 {
		t.Errorf("attempts = %d, хотим 0", b.EscalationAttempts)
	}
}

// TestPlannerZapretToggleOffOn — off: Stop; on: оверрайд zapret_off
// снят и служба поднята (не работает).
func TestPlannerZapretToggleOffOn(t *testing.T) {
	s, _, _ := plannerServer(t)
	dpi := &fakeDPI{observed: "running"}
	s.SetDPIController(dpi)
	plannerNow(s, time.Now())
	patchSetting(t, s, "op-p13-off", map[string]any{"zapret_user_off": true})
	s.routingTick()
	if dpi.stopCount() != 1 {
		t.Errorf("Stop = %d, хотим 1", dpi.stopCount())
	}
	now := time.Now()
	s.saveLayers(routing.Layers{ZapretOff: []routing.Override{
		{Domain: "youtube.com", Path: routing.PathProxy, Source: routing.SourceZapretOff, AtMS: now.UnixMilli()},
	}})
	dpi.mu.Lock()
	dpi.observed = "stopped"
	dpi.mu.Unlock()
	patchSetting(t, s, "op-p13-on", map[string]any{"zapret_user_off": false})
	plannerNow(s, now.Add(time.Second))
	s.routingTick()
	if len(s.loadLayers().ZapretOff) != 0 {
		t.Fatal("оверрайд zapret_off не снят")
	}
	if dpi.startCount() < 1 {
		t.Errorf("Start = %d, хотим >= 1", dpi.startCount())
	}
}

// TestPlannerHealZapretStart — zapret упал при desired on: автоподъём
// (кулдаун записан в бюджет).
func TestPlannerHealZapretStart(t *testing.T) {
	s, _, _ := plannerServer(t)
	dpi := &fakeDPI{observed: "stopped"}
	s.SetDPIController(dpi)
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	if dpi.startCount() != 1 {
		t.Errorf("Start = %d, хотим 1 (heal)", dpi.startCount())
	}
	b := s.loadPlanBudget()
	if b.LastZapretHealMS != now.UnixMilli() {
		t.Errorf("LastZapretHealMS = %d, хотим %d", b.LastZapretHealMS, now.UnixMilli())
	}
}

// TestPlannerScheduledAudit — метка аудита старше периода: плановый
// аудит запущен (проба доменов выполнена).
func TestPlannerScheduledAudit(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	prober := &fakeDomainProber{direct: map[string]bool{}, proxy: map[string]bool{}}
	s.SetDomainProber(prober)
	now := time.Now()
	_, _ = s.routingStore().Save(func(st *storage.State) {
		st.Data["last_audit_ms"] = strconv.FormatInt(now.Add(-2*time.Hour).UnixMilli(), 10)
	})
	plannerNow(s, now)
	s.routingTick()
	waitFor(t, func() bool {
		s.healthMu.Lock()
		defer s.healthMu.Unlock()
		return !s.auditPending && prober.count() > 0
	})
}
