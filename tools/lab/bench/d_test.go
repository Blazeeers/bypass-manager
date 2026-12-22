//go:build lab

package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
)

func TestParseVariants(t *testing.T) {
	got, err := parseVariants("A,B,C")
	if err != nil || !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
		t.Fatalf("A,B,C -> %v, %v", got, err)
	}
	got, err = parseVariants("D,B")
	if err != nil || !reflect.DeepEqual(got, []string{"B", "D"}) {
		t.Fatalf("D,B -> %v, %v", got, err)
	}
	if _, err := parseVariants("A,A"); err == nil {
		t.Fatal("дубль не отклонён")
	}
	if _, err := parseVariants("Z"); err == nil {
		t.Fatal("неизвестный вариант не отклонён")
	}
	if got, err := parseVariants("E"); err != nil || !reflect.DeepEqual(got, []string{"E"}) {
		t.Fatalf("E -> %v, %v", got, err)
	}
	if _, err := parseVariants(" , "); err == nil {
		t.Fatal("пустой список не отклонён")
	}
}

func TestSelectScenariosFailoverNeedsD(t *testing.T) {
	names, err := selectScenarios("all", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n == "failover" {
			t.Fatal("failover попал в all без D")
		}
	}
	names, err = selectScenarios("all", false, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range names {
		if n == "failover" {
			found = true
		}
	}
	if !found {
		t.Fatal("failover не попал в all с D")
	}
	if _, err := selectScenarios("failover", false, false); err == nil {
		t.Fatal("явный failover без D должен быть ошибкой")
	}
	if _, err := selectScenarios("idle,failover", false, true); err != nil {
		t.Fatalf("failover с D отклонён: %v", err)
	}
	spec, ok := specByName("failover")
	if !ok || !spec.DOnly || spec.PlanSec != 120 {
		t.Fatalf("spec failover: %+v ok=%v", spec, ok)
	}
}

func TestDCollectorReserveTTFBAndSwitches(t *testing.T) {
	col := newDCollector(nil, 42)
	start := time.Unix(1700000000, 0)
	col.reset(start)
	col.recordDecision(1, false, "proxy", []string{"proxy"})
	col.recordDecision(2, false, "alt-b", []string{"alt-b", "proxy"})
	col.recordDecision(3, false, "alt-b", []string{"alt-b", "proxy"})
	col.recordDecision(4, true, "proxy", []string{"proxy"})
	now := time.Now().UnixNano()
	col.OnEvent(flowproxy.Event{Type: flowproxy.EventConnectOK, FlowID: 2, Upstream: "alt-b"})
	col.OnEvent(flowproxy.Event{Type: flowproxy.EventFirstReply, FlowID: 2, Upstream: "alt-b", FirstReplyAt: now + int64(20*time.Millisecond)})
	col.OnEvent(flowproxy.Event{Type: flowproxy.EventFirstReply, FlowID: 1, Upstream: "proxy", FirstReplyAt: now + int64(5*time.Millisecond)})
	col.OnEvent(flowproxy.Event{Type: flowproxy.EventFlowClose, FlowID: 2})
	dec, decTCP, decUDP, sw, reserve, _, rTTFB, pTTFB := col.snapshot()
	if dec != 4 || decTCP != 3 || decUDP != 1 || sw != 1 || reserve != 1 {
		t.Fatalf("счётчики: dec=%d tcp=%d udp=%d sw=%d reserve=%d", dec, decTCP, decUDP, sw, reserve)
	}
	if rTTFB.N != 1 || rTTFB.P50Ms < 10 || rTTFB.P50Ms > 500 {
		t.Fatalf("reserve TTFB: %+v", rTTFB)
	}
	if pTTFB.N != 1 {
		t.Fatalf("proxy TTFB: %+v", pTTFB)
	}
	// Переключение назад и снова на резерв — второй свап.
	col.recordDecision(5, false, "proxy", []string{"proxy"})
	col.recordDecision(6, false, "", []string{"alt-b"})
	_, _, _, sw, _, _, _, _ = col.snapshot()
	if sw != 2 {
		t.Fatalf("switches=%d, ожидалось 2", sw)
	}
}

func TestDCollectorDecideAvoidFilter(t *testing.T) {
	// nil-сессия: PlanFlow возвращает not_ready; проверяем только фильтр Avoid
	// и счётчики решений.
	col := newDCollector(nil, 1)
	dec := col.Decide(flowproxy.Request{FlowID: 7, Avoid: "proxy"})
	if dec.Primary != "" || len(dec.Allowed) != 0 || dec.Reason != "not_ready" {
		t.Fatalf("решение nil-сессии: %+v", dec)
	}
	d, tcp, udp, _, _, _, _, _ := col.snapshot()
	if d != 1 || tcp != 1 || udp != 0 {
		t.Fatalf("решения: %d/%d/%d", d, tcp, udp)
	}
}

func TestComputeReleased(t *testing.T) {
	if ok, note := computeReleased("windows", 0, 0, 0, 10, 12, 100, 228); !ok {
		t.Fatalf("windows в допуске: %s", note)
	}
	if ok, _ := computeReleased("windows", 0, 0, 0, 10, 12, 100, 229); ok {
		t.Fatal("windows превышение допуска FD пропущено")
	}
	if ok, _ := computeReleased("linux", 0, 0, 0, 10, 12, 100, 102); !ok {
		t.Fatal("linux +2 FD должен проходить")
	}
	if ok, _ := computeReleased("linux", 0, 0, 0, 10, 13, 100, 100); ok {
		t.Fatal("утечка горутин +3 пропущена")
	}
	if ok, _ := computeReleased("linux", 1, 0, 0, 10, 10, 100, 100); ok {
		t.Fatal("activeAfter!=0 пропущен")
	}
	if ok, _ := computeReleased("linux", 0, 0, 2, 10, 10, 100, 100); ok {
		t.Fatal("flowsAfterClose!=0 пропущен")
	}
}

func TestDVerdictsFailover(t *testing.T) {
	mk := func(scale float64) []Verdict {
		rep := &BenchReport{Scale: scale, Scenarios: []string{"failover"}, EffectiveSec: map[string]float64{"failover": 120 * scale}}
		rep.Results = []Result{{
			Scenario: "failover", Variant: "D", Repeat: 1,
			D: &DStats{
				Decisions: 10, DecisionsTCP: 10, Switches: 1, SwitchAtMs: 61000, ReserveFlows: 50, ReserveTTFB: latencySummary{N: 50, P50Ms: 2, P95Ms: 5, P99Ms: 8},
				Counters:       daemon.LabCounters{QualityRequests: 1, QualityRuns: 1, Attempts: 2, OK: 2},
				GoroutinesBase: 20, GoroutinesAfterClose: 20, FDsBase: 100, FDsAfterClose: 100, FDsPeak: 120,
				Released: true,
			},
		}}
		sa := &ScenarioAgg{Scenario: "failover", Variants: map[string]VariantAgg{"D": {}}}
		return buildVerdicts("failover", rep, sa)
	}
	vs := mk(1)
	byCheck := map[string]Verdict{}
	for _, v := range vs {
		byCheck[v.Check] = v
		if v.Pass == "нет" {
			t.Fatalf("неожиданный провал: %+v", v)
		}
	}
	if byCheck["Смена пути на резерв (D)"].Pass != "да" || byCheck["TTFB через резерв измерен (D)"].Pass != "да" {
		t.Fatalf("вердикты failover: %+v", vs)
	}
	if byCheck["Освобождение ресурсов после Stop (D)"].Pass != "да" {
		t.Fatalf("Released вердикт: %+v", byCheck["Освобождение ресурсов после Stop (D)"])
	}
	for _, v := range mk(0.05) {
		if (v.Check == "Смена пути на резерв (D)" || v.Check == "TTFB через резерв измерен (D)") && v.Pass != "н/п" {
			t.Fatalf("при scale<1 ожидалось н/п: %+v", v)
		}
	}
}

func TestAutomationDShape(t *testing.T) {
	auto, err := dAutomation("failover")
	if err != nil {
		t.Fatal(err)
	}
	if auto.DefaultPath != automation.PathProxy || auto.Preset != automation.PresetAutomatic {
		t.Fatalf("automation: %+v", auto)
	}
	eff := auto.Effective()
	if eff[automation.SwitchAskBeforeSwitch].Effective != false ||
		eff[automation.SwitchUnknownDestinations].Effective != automation.UnknownDefaultPath {
		t.Fatalf("effective: %+v", eff)
	}
	idle, err := dAutomation("idle")
	if err != nil {
		t.Fatal(err)
	}
	if idle.Preset != automation.PresetManual || idle.Effective()[automation.SwitchPassive].Effective != false {
		t.Fatalf("idle automation: %+v", idle)
	}
}

func TestLongDStatsAggregator(t *testing.T) {
	agg := newLongDStatsAgg(7)
	agg.add(dCycleStats{
		decisions: 2, decisionsTCP: 2, switches: 0, reserveFlows: 0,
		reserveTTFB: latencySummary{N: 2}, reserveRaw: []float64{1, 2},
		proxyTTFB: latencySummary{N: 3}, proxyRaw: []float64{10, 20, 30},
		activeBefore: 1, activeAfter: 0, udpBefore: 0, udpAfter: 0, flowsAfterClose: 0,
	})
	agg.add(dCycleStats{
		decisions: 3, decisionsTCP: 1, decisionsUDP: 2, switches: 1, reserveFlows: 4,
		reserveTTFB: latencySummary{N: 4}, reserveRaw: []float64{3, 4, 5, 6},
		proxyTTFB: latencySummary{N: 1}, proxyRaw: []float64{40},
		activeBefore: 5, activeAfter: 2, udpBefore: 1, udpAfter: 1, flowsAfterClose: 3,
		releaseNote: "FD 10 > base 5 + 2",
	})
	if agg.cycles != 2 || agg.decisions != 5 || agg.decisionsTCP != 3 || agg.decisionsUDP != 2 ||
		agg.switches != 1 || agg.reserveFlows != 4 {
		t.Fatalf("суммы: cycles=%d dec=%d tcp=%d udp=%d sw=%d reserve=%d",
			agg.cycles, agg.decisions, agg.decisionsTCP, agg.decisionsUDP, agg.switches, agg.reserveFlows)
	}
	r, p := agg.summaries()
	if r.N != 6 || p.N != 4 {
		t.Fatalf("N не сумма по циклам: reserve=%d proxy=%d", r.N, p.N)
	}
	if r.P50Ms != 3.5 || r.P95Ms < 5.7 || r.P95Ms > 5.8 || r.P99Ms < 5.9 || r.P99Ms > 6.0 || r.MaxMs != 6 {
		t.Fatalf("объединённые квантили reserve: %+v", r)
	}
	if p.P50Ms != 25 || p.P95Ms != 38.5 || p.MaxMs != 40 {
		t.Fatalf("объединённые квантили proxy: %+v", p)
	}
	if agg.activeBefore != 5 || agg.activeAfter != 2 || agg.udpBefore != 1 || agg.udpAfter != 1 || agg.flowsAfterClose != 3 {
		t.Fatalf("худшее по циклам: active=%d/%d udp=%d/%d flows=%d",
			agg.activeBefore, agg.activeAfter, agg.udpBefore, agg.udpAfter, agg.flowsAfterClose)
	}
	if !strings.Contains(agg.releaseNote, "цикл 2") || !strings.Contains(agg.releaseNote, "FD 10") {
		t.Fatalf("releaseNote: %q", agg.releaseNote)
	}
}

func TestReportVariantsFallback(t *testing.T) {
	if got := reportVariants(&BenchReport{}); !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
		t.Fatalf("fallback: %v", got)
	}
	if got := reportVariants(&BenchReport{VariantsRun: []string{"D"}}); !reflect.DeepEqual(got, []string{"D"}) {
		t.Fatalf("variants: %v", got)
	}
}
