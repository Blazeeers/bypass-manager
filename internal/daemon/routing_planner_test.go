package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// plannerServer — сервер для тестов планировщика: сеанс running+verified,
// фейковый порт системного прокси и шов reconfigure (счётчик вызовов).
func plannerServer(t *testing.T) (*Server, *fakeSysProxy, *int) {
	t.Helper()
	s, ex, sp := routingTestServer(t)
	restarts := 0
	s.routingRestartFn = func(map[string]any) (map[string]any, *protocol.Error) {
		restarts++
		return map[string]any{"ok": true}, nil
	}
	_ = ex
	return s, sp, &restarts
}

func plannerNow(s *Server, now time.Time) {
	s.nowFunc = func() time.Time { return now }
}

// TestPlannerAllGood — всё ок (zapret работает): reconfigure не вызывается,
// группы — zapret.
func TestPlannerAllGood(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	plannerNow(s, time.Now())
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("reconfigure = %d, хотим 0", *restarts)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	groups, _ := out["groups"].(map[string]any)
	if groups["youtube"] != "zapret" || groups["discord"] != "zapret" {
		t.Errorf("groups = %v, хотим zapret/zapret", groups)
	}
}

// TestPlannerZapretOffGrace — zapret off + fallback: первый тик только
// фиксирует расхождение; через 45 с — ровно один reconfigure; группы и
// автоматика видны; automation.action опубликовано.
func TestPlannerZapretOffGrace(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	sub, e := s.bus.Subscribe(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	plannerNow(s, now)
	s.routingTick() // расхождение зафиксировано
	if *restarts != 0 {
		t.Fatalf("reconfigure до гистерезиса = %d, хотим 0", *restarts)
	}
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1", *restarts)
	}
	out, _ := s.dispatch("routing.state", map[string]any{})
	groups, _ := out["groups"].(map[string]any)
	if groups["youtube"] != "vpn" || groups["discord"] != "vpn" {
		t.Errorf("groups = %v, хотим vpn/vpn", groups)
	}
	automation, _ := out["automation"].(map[string]any)
	if automation["last_action"] != "reconfigure_xray" || automation["state"] != "active" {
		t.Errorf("automation = %v", automation)
	}
	var actionEvent bool
	deadline := time.Now().Add(time.Second)
	for !actionEvent && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if ev.Type == "automation.action" {
				actionEvent = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !actionEvent {
		t.Error("automation.action не опубликовано")
	}
}

// TestPlannerNoRepeatWithinBackoff — повторный тик в течение 30 с после
// reconfigure: без нового reconfigure.
func TestPlannerNoRepeatWithinBackoff(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1", *restarts)
	}
	plannerNow(s, now.Add(55*time.Second)) // +10 с после первого reconfigure
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure в пределах паузы = %d, хотим 1", *restarts)
	}
}

// TestPlannerRestartFailed — ошибка reconfigure: причина restart_failed,
// следующий attempt не раньше next_allowed; после — повтор с новым
// отсчётом гистерезиса.
func TestPlannerRestartFailed(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	attempts := 0
	s.routingRestartFn = func(map[string]any) (map[string]any, *protocol.Error) {
		attempts++
		return nil, protocol.InternalError("тестовый отказ")
	}
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick() // attempt 1 — отказ
	if attempts != 1 {
		t.Fatalf("attempts = %d, хотим 1", attempts)
	}
	out, _ := s.dispatch("routing.state", map[string]any{})
	automation, _ := out["automation"].(map[string]any)
	if automation["last_reason"] != "restart_failed" {
		t.Errorf("last_reason = %v, хотим restart_failed", automation["last_reason"])
	}
	plannerNow(s, now.Add(55*time.Second)) // в пределах паузы (T+30 с)
	s.routingTick()
	if attempts != 1 {
		t.Fatalf("attempts в пределах паузы = %d, хотим 1", attempts)
	}
	// Отказ на T+45 сбросил отсчёт: новый grace — от T+55 (тик 3),
	// переход на T+100; пауза (T+75) уже прошла.
	plannerNow(s, now.Add(100*time.Second))
	s.routingTick()
	if attempts != 2 {
		t.Fatalf("attempts после паузы = %d, хотим 2", attempts)
	}
}

// TestPlannerPanicDisabled — panic_disabled: reconfigure не вызывается,
// системный прокси снят (безопасное состояние).
func TestPlannerPanicDisabled(t *testing.T) {
	s, sp, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	plannerNow(s, time.Now())
	s.routingTick() // включение прокси
	if _, e := s.store.Save(func(st *storage.State) { st.Data["panic_disabled"] = true }); e != nil {
		t.Fatal(e)
	}
	s.routingTick()
	if *restarts != 0 {
		t.Errorf("reconfigure при panic_disabled = %d, хотим 0", *restarts)
	}
	_, restores := sp.counts()
	if restores != 1 {
		t.Errorf("Restore = %d при panic_disabled, хотим 1", restores)
	}
}

// TestPlannerUserIntentImmediate — youtube_via_vpn=true: reconfigure
// сразу (без гистерезиса), причина user.
func TestPlannerUserIntentImmediate(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	plannerNow(s, time.Now())
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-planner-user-1",
		"patch":               map[string]any{"youtube_via_vpn": true},
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	}); e != nil {
		t.Fatal(e)
	}
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1 (сразу)", *restarts)
	}
	out, _ := s.dispatch("routing.state", map[string]any{})
	groups, _ := out["groups"].(map[string]any)
	if groups["youtube"] != "vpn" {
		t.Errorf("groups.youtube = %v, хотим vpn", groups["youtube"])
	}
}

// TestPlannerEvidenceBad — свежий bad youtube (путь direct) при
// работающем zapret: переход через гистерезис, причина evidence_bad.
func TestPlannerEvidenceBad(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	report := map[string]any{
		"at_ms":          now.UnixMilli(),
		"fresh_until_ms": now.Add(time.Hour).UnixMilli(),
		"items": []map[string]any{
			{"id": "youtube", "path": "direct", "state": "bad", "at_ms": now.UnixMilli()},
		},
	}
	raw, _ := json.Marshal(report)
	if _, e := s.healthStore().Save(func(st *storage.State) { st.Data["report"] = string(raw) }); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now)
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("reconfigure до гистерезиса = %d, хотим 0", *restarts)
	}
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1", *restarts)
	}
	out, _ := s.dispatch("routing.state", map[string]any{})
	groups, _ := out["groups"].(map[string]any)
	if groups["youtube"] != "vpn" {
		t.Errorf("groups.youtube = %v, хотим vpn", groups["youtube"])
	}
}

// TestPlannerZapretUserOff — тумблер (P1.2.1): zapret_user_off=true при
// работающем zapret → ActServiceStop (Stop вызван), desired=off в
// routing.state, событие automation.action.
func TestPlannerZapretUserOff(t *testing.T) {
	s, _, restarts := plannerServer(t)
	dpi := &fakeDPI{observed: "running"}
	s.SetDPIController(dpi)
	sub, e := s.bus.Subscribe(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	plannerNow(s, time.Now())
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-planner-zapret-off",
		"patch":               map[string]any{"zapret_user_off": true},
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	}); e != nil {
		t.Fatal(e)
	}
	s.routingTick()
	if dpi.stopCount() != 1 {
		t.Errorf("Stop = %d, хотим 1", dpi.stopCount())
	}
	if *restarts != 0 {
		t.Errorf("reconfigure = %d, хотим 0 (первый тик — отсчёт гистерезиса)", *restarts)
	}
	out, _ := s.dispatch("routing.state", map[string]any{})
	services, _ := out["services"].(map[string]any)
	zapret, _ := services["zapret"].(map[string]any)
	if zapret["desired"] != "off" {
		t.Errorf("zapret.desired = %v, хотим off", zapret["desired"])
	}
	var stopEvent bool
	deadline := time.Now().Add(time.Second)
	for !stopEvent && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if ev.Type == "automation.action" {
				if data, _ := ev.Data.(map[string]any); data != nil && data["action"] == "service_stop" && data["ok"] == true {
					stopEvent = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !stopEvent {
		t.Error("automation.action service_stop ok=true не опубликовано")
	}
}

// TestPlannerBudgetPersisted — бюджеты в routing-хранилище: применённые
// флаги и время изменения после reconfigure.
func TestPlannerBudgetPersisted(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick()
	b := s.loadPlanBudget()
	if !b.LastYouTubeVPN || !b.LastDiscordVPN {
		t.Errorf("бюджет: %+v, хотим применённые vpn-флаги", b)
	}
	if b.LastChangeMS != now.Add(45*time.Second).UnixMilli() {
		t.Errorf("LastChangeMS = %d, хотим %d", b.LastChangeMS, now.Add(45*time.Second).UnixMilli())
	}
	if b.NextAllowedMS != now.Add(45*time.Second).UnixMilli()+routingRestartBackoffMS {
		t.Errorf("NextAllowedMS = %d", b.NextAllowedMS)
	}
}

func TestPlannerProxyTracksConfirmedRoute(t *testing.T) {
	s, sp, n := plannerServer(t)
	sp.state.Bypass = "intranet.example"
	dpi := &fakeDPI{observed: "stopped"}
	s.SetDPIController(dpi)
	now := time.Now()
	tick := func(sec int) string {
		plannerNow(s, now.Add(time.Duration(sec)*time.Second))
		s.routingTick()
		obs, _ := sp.Read()
		return obs.Bypass
	}
	if v := tick(0); !strings.Contains(v, "youtube.com") || strings.Contains(v, "domain:") || strings.Contains(v, "geosite:") {
		t.Fatal(v)
	}
	if v := tick(46); strings.Contains(v, "youtube.com") || !strings.Contains(v, "intranet.example") {
		t.Fatal(v)
	}
	s.SetDPIController(&fakeDPI{observed: "running"})
	raw, err := json.Marshal(map[string]any{"fresh_until_ms": now.Add(time.Hour).UnixMilli(), "recovery": []map[string]any{{"id": "youtube", "path": "direct", "state": "ok"}, {"id": "discord", "path": "direct", "state": "ok"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.healthStore().Save(func(st *storage.State) { st.Data["report"] = string(raw) }); err != nil {
		t.Fatal(err)
	}
	if v := tick(50); strings.Contains(v, "youtube.com") {
		t.Fatal(v)
	}
	if v := tick(96); !strings.Contains(v, "youtube.com") {
		t.Fatal(v)
	}
	if *n != 2 {
		t.Fatal(*n)
	}
	prev, ok := s.loadProxyPrevious()
	if !ok || prev.Bypass != "intranet.example" {
		t.Fatal(prev)
	}
}

func TestPlannerFirstAudit(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	prober := &fakeDomainProber{}
	s.SetDomainProber(prober)
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	if prober.count() != 0 {
		t.Fatal("premature audit")
	}
	plannerNow(s, now.Add(time.Hour))
	s.routingTick()
	waitFor(t, func() bool {
		s.healthMu.Lock()
		defer s.healthMu.Unlock()
		return !s.auditPending && s.lastAuditMS() != 0
	})
	if prober.count() != 2*auditDomains() {
		t.Fatal(prober.count())
	}
}

func TestPlannerRouteOnlyChange(t *testing.T) {
	s, _, n := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	s.routingTick()
	if _, err := s.store.Save(func(st *storage.State) { st.Data["xray_routes"] = map[string]any{"example.org": "proxy"} }); err != nil {
		t.Fatal(err)
	}
	s.routingTick()
	s.routingTick()
	if *n != 1 {
		t.Fatal(*n)
	}
}

type recoveryCheck struct{ paths []bool }

func (p *recoveryCheck) Run(_ context.Context, env HealthEnv, items []string) []HealthProbeResult {
	p.paths = append(p.paths, env.YouTubeViaProxy)
	if env.YouTubeViaProxy {
		return []HealthProbeResult{{ID: "youtube", Path: "proxy", State: "ok"}}
	}
	return []HealthProbeResult{{ID: "youtube", Path: "direct", State: "bad"}}
}

func TestPlannerRecoveryRespectsForcedVPN(t *testing.T) {
	for _, forced := range []bool{false, true} {
		s, _, _ := plannerServer(t)
		s.SetDPIController(&fakeDPI{observed: "running"})
		st, err := s.store.Save(func(st *storage.State) { st.Data["youtube_via_vpn"] = forced })
		if err != nil {
			t.Fatal(err)
		}
		s.recordRouting(EffectiveRouting{YouTubeViaVPN: true}, s.routingSettingsKey(st))
		p := &recoveryCheck{}
		s.SetHealthProber(p)
		s.runHealthCycle(context.Background(), []map[string]any{{"probe": "youtube"}})
		if len(p.paths) == 0 || !p.paths[0] {
			t.Fatal(p.paths)
		}
		if forced {
			if len(p.paths) != 1 {
				t.Fatal("direct probe despite forced VPN")
			}
			continue
		}
		if len(p.paths) != 2 || p.paths[1] {
			t.Fatal(p.paths)
		}
		evidence := s.healthEvidence(s.nowFunc().UnixMilli())
		if len(evidence) != 2 || evidence[1].Path != "direct" || !evidence[1].Fresh {
			t.Fatal(evidence)
		}
	}
}

func TestPlannerRetainsTunnelDuringOutage(t *testing.T) {
	s, _, calls := plannerServer(t)
	st, err := s.store.Save(func(st *storage.State) { st.Data["capture_mode"] = "tun_split" })
	if err != nil {
		t.Fatal(err)
	}
	ex := s.currentExecutor().(*fakeExecutor)
	ex.mu.Lock()
	ex.status.TUN = true
	ex.status.Path = "suspect"
	ex.mu.Unlock()
	s.recordRouting(EffectiveRouting{}, s.routingSettingsKey(st))
	d := krouting.Decision{Actions: []krouting.Action{{Kind: krouting.ActReconfigureXray, Reason: "catalog"}}}
	s.applyRoutingDecision(st, &d, nil)
	if *calls != 0 {
		t.Fatal("teardown during outage")
	}
	st.Data["capture_mode"] = "tun_full"
	s.applyRoutingDecision(st, &d, nil)
	if *calls != 1 {
		t.Fatal("explicit policy change ignored")
	}
}

func TestPlannerIgnoresStaleAdviceAfterStart(t *testing.T) {
	s, _, calls := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	eff := s.executorRouting(st)
	s.recordRouting(eff, s.routingSettingsKey(st))
	// An old tick wanted VPN. A new session already uses the correct exits.
	old := krouting.Plan(s.buildKernelInput(st))
	old.Groups["youtube"] = "vpn"
	s.setRoutingAdvisor(old)
	s.routingTickPlanner(st)
	if *calls != 0 {
		t.Fatalf("unexpected rebuild of live session: %d", *calls)
	}
}
