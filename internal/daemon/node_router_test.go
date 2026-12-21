package daemon

import (
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/kernel/nodepool"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

const (
	routerSlowRate  = 4096  // деградировавший выход, байт/с (ниже ClassMinGoodput general 16 КиБ/с)
	routerFastRate  = 65536 // здоровый выход, байт/с
	routerFeedSecs  = 60    // 6 десятисекундных агрегатов (≥5 отсчётов)
	routerShortSecs = 12    // 2 агрегата (<5 отсчётов — неуверенность)
)

type routerOpts struct {
	auto          automation.Settings
	reach         map[string]any
	rules         []any
	catalog       []any
	selectionMode string
	activeNode    string
	engine        string
}

func routerCatalog(ids ...string) []any {
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{"id": id, "name": id, "endpoint": "127.0.0.1:1"})
	}
	return out
}

func routerReachNoPrefer() map[string]any {
	m := adaptivePlanReachability()
	m["prefer_direct"] = false
	return m
}

// newRouterSession поднимает production-путь daemon: состояние с каталогом,
// профилем и automation → buildRoutingInput → newAdaptive → Ready (движок
// подтверждён). Часы подменены, фоновый тикер выключен.
func newRouterSession(t *testing.T, o routerOpts) (*Server, *AdaptiveSession, *fakeQualityClock, *kernel.Subscription) {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if o.reach == nil {
		o.reach = adaptivePlanReachability()
	}
	if o.rules == nil {
		o.rules = adaptivePlanRules
	}
	st, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = o.auto.ToMap()
		st.Data["reachability"] = o.reach
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": o.rules}}
		st.Data["routing_active"] = "p"
		if o.catalog != nil {
			st.Data["catalog"] = map[string]any{"rev": 1, "nodes": o.catalog}
		}
		if o.selectionMode != "" {
			st.Data["selection_mode"] = o.selectionMode
		}
		if o.activeNode != "" {
			st.Data["active_node"] = o.activeNode
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, o.engine, in)
	if a == nil {
		t.Fatal("сессия не создана")
	}
	a.clock = clk.now
	a.qualityNoLoop = true
	a.Ready()
	t.Cleanup(func() {
		s.bus.Unsubscribe(sub)
		a.Retire()
	})
	return s, a, clk, sub
}

// feedKeyRate подаёт в реальный Tracker секунды download с заданной
// скоростью и подтверждённым спросом; после интервала спрос снимается.
func feedKeyRate(clk *fakeQualityClock, tr *quality.Tracker, key quality.Key, start time.Time, seconds int, rate int64) time.Time {
	for i := 0; i < seconds; i++ {
		ts := start.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		tr.OnDemand(key, quality.DirDownload, true)
		tr.OnBytes(key, quality.DirDownload, rate, ts)
	}
	end := start.Add(time.Duration(seconds) * time.Second)
	clk.set(end)
	tr.OnDemand(key, quality.DirDownload, false)
	tr.Tick(end)
	return end
}

func pathQualityKey(t *testing.T, a *AdaptiveSession, path string) quality.Key {
	t.Helper()
	k, ok := a.qualityKey("unknown.example:443", path, false)
	if !ok {
		t.Fatalf("не удалось построить ключ пути %s", path)
	}
	return k
}

// nodeQualityKey — отдельный ключ по nodeID (маппинг пула узлов); Path "node"
// не смешивается с path-ключами direct/proxy существующего сбора.
func nodeQualityKey(nodeID string) quality.Key {
	return quality.Key{
		NetworkID: "net", PolicyRevision: "p", RuleScope: "adaptive", Protocol: "tcp",
		Family: "ipv4", Host: nodeID + ".example", Port: 443, Path: "node", NodeID: quality.NodeID(nodeID),
	}
}

// feedTwoKeys подаёт оба ключа в одном временном цикле (Tick один раз в
// конце: иначе Tick одного ключа продвигает второй и обратная подача
// отклоняется монотонной защитой трекера).
func feedTwoKeys(clk *fakeQualityClock, tr *quality.Tracker, k1, k2 quality.Key, start time.Time, seconds int, r1, r2 int64) time.Time {
	for i := 0; i < seconds; i++ {
		ts := start.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		tr.OnDemand(k1, quality.DirDownload, true)
		tr.OnBytes(k1, quality.DirDownload, r1, ts)
		tr.OnDemand(k2, quality.DirDownload, true)
		tr.OnBytes(k2, quality.DirDownload, r2, ts)
	}
	end := start.Add(time.Duration(seconds) * time.Second)
	clk.set(end)
	tr.OnDemand(k1, quality.DirDownload, false)
	tr.OnDemand(k2, quality.DirDownload, false)
	tr.Tick(end)
	return end
}

func feedPathRates(t *testing.T, clk *fakeQualityClock, a *AdaptiveSession, start time.Time, directRate, proxyRate int64) time.Time {
	t.Helper()
	tr := a.qualityTracker()
	kd := pathQualityKey(t, a, "direct")
	kp := pathQualityKey(t, a, "proxy")
	return feedTwoKeys(clk, tr, kd, kp, start, routerFeedSecs, directRate, proxyRate)
}

func nodeChangedOfScope(evs []kernel.Event, scope string) []map[string]any {
	var out []map[string]any
	for _, ev := range eventsOfType(evs, "node.changed") {
		if ev["scope"] == scope {
			out = append(out, ev)
		}
	}
	return out
}

func actionRequiredOf(evs []kernel.Event, blocked string) []map[string]any {
	var out []map[string]any
	for _, ev := range eventsOfType(evs, "routing.action_required") {
		if ev["blocked_by"] == blocked {
			out = append(out, ev)
		}
	}
	return out
}

// TestNodeRouterRankPathSwitchesNewFlows — метрики A (direct) падают, B
// (proxy) здоров → после 3 последовательных оценок Plan нового потока
// выбирает proxy с reason=quality_rank и публикует node.changed (path).
func TestNodeRouterRankPathSwitchesNewFlows(t *testing.T) {
	_, a, clk, sub := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	base := clk.now()
	// Движок подтверждён: узел A Ready в пуле.
	snap := a.nr.snapshot()
	if snap["active_node"] != "A" || snap["ready"] != 1 {
		t.Fatalf("пул после Ready: %#v", snap)
	}

	t1 := feedPathRates(t, clk, a, base, routerSlowRate, routerFastRate)
	if t1.Sub(base) != routerFeedSecs*time.Second {
		t.Fatalf("конец подачи = %v", t1.Sub(base))
	}
	for i := 1; i <= 2; i++ {
		if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
			t.Fatalf("оценка %d: primary=%q reason=%q, хотим direct (гистерезис)", i, p, r)
		}
	}
	primary, allowed, reason := a.Plan("unknown.example:443", false)
	if primary != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != reasonQualityRank {
		t.Fatalf("3-я оценка: primary=%q allowed=%v reason=%q, хотим proxy [proxy] %s", primary, allowed, reason, reasonQualityRank)
	}
	changed := nodeChangedOfScope(busEvents(sub), "path")
	if len(changed) != 1 {
		t.Fatalf("node.changed(path) = %d, хотим 1", len(changed))
	}
	if changed[0]["old"] != "direct" || changed[0]["new"] != "proxy" || eventString(t, changed[0], "reason") != "rank:optimization" {
		t.Fatalf("node.changed(path) = %#v", changed[0])
	}

	// Явное правило профиля (vpn → proxy) сильнее ранжирования: даже когда
	// ранжирование уже выбрало proxy/может выбрать иное, правило не отменяется.
	if p, allowed, _ := a.Plan("forced.example:443", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" {
		t.Fatalf("явное правило vpn: primary=%q allowed=%v, хотим proxy [proxy]", p, allowed)
	}

	// Новый поток получает lease на подтверждённый узел движка (A);
	// PlanFlow без flowID и закрытие потока освобождают lease.
	if p, _, _ := a.PlanFlow(11, "unknown.example:443", false); p != "proxy" {
		t.Fatalf("PlanFlow после переключения = %q, хотим proxy", p)
	}
	if a.nr.flowNodes[11] != "A" {
		t.Fatalf("lease потока 11 на узле %q, хотим A", a.nr.flowNodes[11])
	}
	leaseID := a.nr.flows[11]
	if leaseID == "" {
		t.Fatal("lease потока 11 не выдан")
	}
	a.ReleaseFlow(11)
	if _, ok := a.nr.flows[11]; ok {
		t.Fatal("lease потока 11 не освобождён")
	}
	if l, ok := a.nr.pool.Lease(leaseID); !ok || !l.Released {
		t.Fatalf("lease после Release = %#v ok=%v", l, ok)
	}
}

// TestNodeRouterRankTieAndUncertainKeepDirect — при равенстве оценок и при
// <5 отсчётах/отсутствии данных сохраняется текущий выход direct.
func TestNodeRouterRankTieAndUncertainKeepDirect(t *testing.T) {
	t.Run("tie", func(t *testing.T) {
		_, a, clk, sub := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		base := clk.now()
		feedPathRates(t, clk, a, base, routerFastRate, routerFastRate)
		for i := 0; i < 4; i++ {
			if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
				t.Fatalf("tie, оценка %d: primary=%q reason=%q, хотим direct", i, p, r)
			}
		}
		if got := nodeChangedOfScope(busEvents(sub), "path"); len(got) != 0 {
			t.Fatalf("при равенстве switch не ожидался: %#v", got)
		}
	})
	t.Run("few_samples", func(t *testing.T) {
		_, a, clk, sub := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		base := clk.now()
		tr := a.qualityTracker()
		feedKeyRate(clk, tr, pathQualityKey(t, a, "direct"), base, routerShortSecs, routerSlowRate)
		feedKeyRate(clk, tr, pathQualityKey(t, a, "proxy"), base, routerShortSecs, routerFastRate)
		for i := 0; i < 4; i++ {
			if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
				t.Fatalf("<5 отсчётов, оценка %d: primary=%q reason=%q, хотим direct", i, p, r)
			}
		}
		if got := nodeChangedOfScope(busEvents(sub), "path"); len(got) != 0 {
			t.Fatalf("при неуверенности switch не ожидался: %#v", got)
		}
	})
	t.Run("only_current", func(t *testing.T) {
		_, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		base := clk.now()
		tr := a.qualityTracker()
		feedKeyRate(clk, tr, pathQualityKey(t, a, "direct"), base, routerFeedSecs, routerSlowRate)
		for i := 0; i < 4; i++ {
			if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
				t.Fatalf("нет данных proxy, оценка %d: primary=%q reason=%q, хотим direct", i, p, r)
			}
		}
	})
}

// TestNodeRouterAutomationGatesRankSwitch — switch_node=false,
// ask_before_switch=true, select_path=false/manual: автопереключения нет,
// публикуется routing.action_required с blocked_by; VPN-only и block не
// обходятся.
func TestNodeRouterAutomationGatesRankSwitch(t *testing.T) {
	cases := []struct {
		name    string
		auto    func(t *testing.T) automation.Settings
		blocked string
	}{
		{"switch_node_off", func(t *testing.T) automation.Settings {
			return degradeAuto(t, map[string]any{"switch_node": false})
		}, "switch_node_off"},
		{"ask_before_switch", func(t *testing.T) automation.Settings {
			return degradeAuto(t, map[string]any{"ask_before_switch": true})
		}, "ask_before_switch"},
		{"select_path_off", func(t *testing.T) automation.Settings {
			return degradeAuto(t, map[string]any{"select_path": false, "ask_before_switch": false})
		}, "select_path_off"},
		{"manual", func(t *testing.T) automation.Settings {
			s := automation.Defaults()
			s.Preset = automation.PresetManual
			if err := s.Validate(); err != nil {
				t.Fatal(err)
			}
			return s
		}, "select_path_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, a, clk, sub := newRouterSession(t, routerOpts{
				auto: tc.auto(t), reach: routerReachNoPrefer(),
				catalog: routerCatalog("A", "B"), engine: "A",
			})
			base := clk.now()
			feedPathRates(t, clk, a, base, routerSlowRate, routerFastRate)
			for i := 0; i < 4; i++ {
				if p, _, _ := a.Plan("unknown.example:443", false); p != "direct" {
					t.Fatalf("оценка %d: primary=%q, хотим direct (автопереключение запрещено)", i, p)
				}
			}
			evs := busEvents(sub)
			if got := nodeChangedOfScope(evs, "path"); len(got) != 0 {
				t.Fatalf("node.changed(path) при запрете: %#v", got)
			}
			actions := actionRequiredOf(evs, tc.blocked)
			if len(actions) != 1 {
				t.Fatalf("routing.action_required(%s) = %d, хотим 1", tc.blocked, len(actions))
			}
			if actions[0]["reason"] != reasonQualityRank || actions[0]["old_decision"] != "direct" || actions[0]["new_decision"] != "proxy" {
				t.Fatalf("routing.action_required = %#v", actions[0])
			}
		})
	}

	t.Run("vpn_only_no_direct", func(t *testing.T) {
		_, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		a.policy.DirectAllowed = false
		base := clk.now()
		feedPathRates(t, clk, a, base, routerFastRate, routerSlowRate) // direct даже «лучше»
		primary, allowed, _ := a.Plan("unknown.example:443", false)
		if primary != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" {
			t.Fatalf("VPN-only: primary=%q allowed=%v, хотим proxy [proxy]", primary, allowed)
		}
		// Явное правило direct (passive=false, чтобы правило профиля решало)
		// при VPN-only отклоняется: direct не попадает в allowed никогда.
		forced := degradeAuto(t, map[string]any{"passive": false, "ask_before_switch": false})
		_, b, clk2, _ := newRouterSession(t, routerOpts{
			auto: forced, reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		b.policy.DirectAllowed = false
		feedPathRates(t, clk2, b, clk2.now(), routerFastRate, routerSlowRate)
		if p, allowed, r := b.Plan("linedirect.example:443", false); p != "" || len(allowed) != 0 || r != "direct_forbidden" {
			t.Fatalf("VPN-only правило direct: primary=%q allowed=%v reason=%q, хотим direct_forbidden", p, allowed, r)
		}
	})

	t.Run("block_not_bypassed", func(t *testing.T) {
		_, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeAuto(t, map[string]any{"passive": false, "ask_before_switch": false}), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		base := clk.now()
		feedPathRates(t, clk, a, base, routerSlowRate, routerFastRate)
		for i := 0; i < 4; i++ {
			if p, allowed, r := a.Plan("blocked.example:443", false); p != "" || len(allowed) != 0 || r != "blocked" {
				t.Fatalf("block: primary=%q allowed=%v reason=%q, хотим отказ blocked", p, allowed, r)
			}
		}
	})
}

// TestNodeRouterRankBudgetAndWindow — не более 2 неаварийных переключений
// пути за 10 минут; третье блокируется с routing.action_required
// (blocked_by=switch_budget_exhausted); после окна бюджет снова доступен.
func TestNodeRouterRankBudgetAndWindow(t *testing.T) {
	_, a, clk, sub := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	base := clk.now()
	// #1 direct→proxy
	t1 := feedPathRates(t, clk, a, base, routerSlowRate, routerFastRate)
	for i := 0; i < 2; i++ {
		if p, _, _ := a.Plan("unknown.example:443", false); p != "direct" {
			t.Fatalf("фаза 1, оценка %d: primary=%q", i, p)
		}
	}
	if p, _, r := a.Plan("unknown.example:443", false); p != "proxy" || r != reasonQualityRank {
		t.Fatalf("фаза 1: primary=%q reason=%q, хотим proxy quality_rank", p, r)
	}
	// #2 proxy→direct
	t2 := feedPathRates(t, clk, a, t1, routerFastRate, routerSlowRate)
	for i := 0; i < 2; i++ {
		if p, _, _ := a.Plan("unknown.example:443", false); p != "proxy" {
			t.Fatalf("фаза 2, оценка %d: primary=%q, хотим proxy (текущий)", i, p)
		}
	}
	if p, _, _ := a.Plan("unknown.example:443", false); p != "direct" {
		t.Fatalf("фаза 2: primary=%q, хотим direct", p)
	}
	// #3 direct→proxy — бюджет исчерпан (2 за 10 мин)
	t3 := feedPathRates(t, clk, a, t2, routerSlowRate, routerFastRate)
	for i := 0; i < 4; i++ {
		if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
			t.Fatalf("фаза 3, оценка %d: primary=%q reason=%q, хотим direct (бюджет)", i, p, r)
		}
	}
	evs := busEvents(sub)
	if got := nodeChangedOfScope(evs, "path"); len(got) != 2 {
		t.Fatalf("node.changed(path) после 2 переключений = %d, хотим 2", len(got))
	}
	if got := actionRequiredOf(evs, "switch_budget_exhausted"); len(got) != 1 {
		t.Fatalf("routing.action_required(switch_budget_exhausted) = %d, хотим 1", len(got))
	}
	// Окно 10 минут истекло (первое переключение в t1): бюджет снова доступен,
	// метрики свежие.
	start4 := t1.Add(10 * time.Minute)
	if start4.Before(t3) {
		t.Fatal("расчёт времени теста: t1+10m раньше t3")
	}
	clk.set(start4)
	t4 := feedPathRates(t, clk, a, start4, routerSlowRate, routerFastRate)
	if t4.Sub(start4) != routerFeedSecs*time.Second {
		t.Fatal("фаза 4: неверный интервал")
	}
	// После заблокированной 3-й смены серия гистерезиса сброшена (осталась
	// одна оценка с фазы 3), поэтому до смены нужна одна оценка ожидания.
	if p, _, _ := a.Plan("unknown.example:443", false); p != "direct" {
		t.Fatalf("фаза 4, ожидание: primary=%q, хотим direct (гистерезис)", p)
	}
	if p, _, r := a.Plan("unknown.example:443", false); p != "proxy" || r != reasonQualityRank {
		t.Fatalf("фаза 4: primary=%q reason=%q, хотим proxy после окна бюджета", p, r)
	}
}

// TestNodeRouterPreferDirectKeepsHealthyDirect — prefer_direct=true:
// исправный текущий direct сохраняется, несмотря на выигрыш proxy.
func TestNodeRouterPreferDirectKeepsHealthyDirect(t *testing.T) {
	reach := adaptivePlanReachability() // prefer_direct по умолчанию true
	_, a, clk, sub := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: reach,
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	base := clk.now()
	feedPathRates(t, clk, a, base, routerSlowRate, routerFastRate)
	for i := 0; i < 5; i++ {
		if p, _, r := a.Plan("unknown.example:443", false); p != "direct" || r == reasonQualityRank {
			t.Fatalf("prefer_direct, оценка %d: primary=%q reason=%q, хотим direct", i, p, r)
		}
	}
	if got := nodeChangedOfScope(busEvents(sub), "path"); len(got) != 0 {
		t.Fatalf("prefer_direct: переключение не ожидалось: %#v", got)
	}
}

// TestNodeRouterPoolDegradeHoldAndDrain — два готовых узла A и B в пуле;
// A деградировал, B здоров: поток на A остаётся на A, после удержания 120 с
// (критерии quality/degrade) активным становится B, новый поток получает B;
// старый A дренирует до освобождения последнего lease + 60 с и закрывается.
func TestNodeRouterPoolDegradeHoldAndDrain(t *testing.T) {
	_, a, clk, sub := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: adaptivePlanReachability(),
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	base := clk.now()
	// Два готовых узла в пуле: A — движок, B подтверждён (реальный старт).
	if !a.nr.confirmNode(a, "B", true, clk.now()) {
		t.Fatal("B не подтверждён в пуле")
	}
	snap := a.nr.pool.Snapshot()
	if snap.Ready != 2 || a.nr.pool.ActiveNode() != "A" {
		t.Fatalf("пул после подтверждения B: ready=%d active=%q", snap.Ready, a.nr.pool.ActiveNode())
	}
	// Существующий поток на A (до появления метрик, пока оценки равны).
	if err := a.nr.acquireFlow(a, 1, clk.now()); err != nil {
		t.Fatalf("поток 1: lease не выдан: %v", err)
	}
	if a.nr.flowNodes[1] != "A" {
		t.Fatalf("поток 1 закреплён на %q, хотим A", a.nr.flowNodes[1])
	}
	lease1 := a.nr.flows[1]
	if lease1 == "" {
		t.Fatal("поток 1 без lease")
	}

	tr := a.qualityTracker()
	kA, kB := nodeQualityKey("A"), nodeQualityKey("B")
	// 60 с: A медленный, B здоровый → сравнимые метрики (≥5 отсчётов).
	t1 := feedTwoKeys(clk, tr, kA, kB, base, routerFeedSecs, routerSlowRate, routerFastRate)
	// A деградировал (статус пула degraded; действующий узел не меняется).
	var genA uint64
	for _, n := range a.nr.pool.Snapshot().Nodes {
		if n.ID == "A" {
			genA = n.Generation
		}
	}
	if err := a.nr.pool.MarkDegraded("A", genA, "снижение скорости"); err != nil {
		t.Fatalf("MarkDegraded: %v", err)
	}
	if a.nr.pool.ActiveNode() != "A" {
		t.Fatalf("MarkDegraded сменил active: %q", a.nr.pool.ActiveNode())
	}

	a.evaluateQuality(t1) // деградация замечена, удержание 120 с началось
	if a.nr.pool.ActiveNode() != "A" {
		t.Fatalf("переключение до удержания: %q", a.nr.pool.ActiveNode())
	}
	// Продолжаем подавать свежие метрики (active-поток A ещё идёт).
	t2 := feedTwoKeys(clk, tr, kA, kB, t1, routerFeedSecs, routerSlowRate, routerFastRate)
	a.evaluateQuality(t2) // 60 с < 120 с — удержание
	if a.nr.pool.ActiveNode() != "A" {
		t.Fatalf("переключение на 60 с удержания: %q", a.nr.pool.ActiveNode())
	}
	t3 := feedTwoKeys(clk, tr, kA, kB, t2, routerFeedSecs, routerSlowRate, routerFastRate)
	a.evaluateQuality(t3) // 120 с — критерии соблюдены
	if got := a.nr.pool.ActiveNode(); got != "B" {
		t.Fatalf("после удержания active=%q, хотим B", got)
	}
	snap = a.nr.pool.Snapshot()
	statuses := map[string]nodepool.Status{}
	for _, n := range snap.Nodes {
		statuses[n.ID] = n.Status
	}
	if statuses["A"] != nodepool.StatusDraining || statuses["B"] != nodepool.StatusReady {
		t.Fatalf("статусы после переключения: %v", statuses)
	}
	evs := busEvents(sub)
	changes := nodeChangedOfScope(evs, "node")
	if len(changes) != 2 { // ""→A при Ready, A→B при переключении
		t.Fatalf("node.changed(node) = %d, хотим 2: %#v", len(changes), changes)
	}
	last := changes[1]
	if last["old"] != "A" || last["new"] != "B" || eventString(t, last, "reason") != "rank:optimization" {
		t.Fatalf("node.changed(node) = %#v", last)
	}
	if last["timestamp"] == "" || last["generation"] == nil {
		t.Fatalf("node.changed без timestamp/generation: %#v", last)
	}
	if _, err := time.Parse(time.RFC3339Nano, eventString(t, last, "timestamp")); err != nil {
		t.Fatalf("timestamp не RFC3339Nano: %v", err)
	}

	// Существующий поток остался на A (lease не тронут и не мигрировал).
	l1, ok := a.nr.pool.Lease(lease1)
	if !ok || l1.Released || l1.NodeID != "A" {
		t.Fatalf("lease потока 1 после переключения: %#v ok=%v", l1, ok)
	}
	// Новый поток получает B (единственный готовый узел).
	if err := a.nr.acquireFlow(a, 2, clk.now()); err != nil {
		t.Fatalf("поток 2: lease не выдан: %v", err)
	}
	if a.nr.flowNodes[2] != "B" {
		t.Fatalf("поток 2 закреплён на %q, хотим B", a.nr.flowNodes[2])
	}

	// Закрытие последнего lease на A запускает отсчёт 60 с покоя.
	a.ReleaseFlow(1)
	after := clk.now()
	if n := findPoolNode(a, "A"); n == nil || n.Status != nodepool.StatusDraining || n.ActiveFlows != 0 {
		t.Fatalf("A после Release: %#v", n)
	}
	clk.set(after.Add(59 * time.Second))
	a.nr.tick(after.Add(59 * time.Second))
	if findPoolNode(a, "A") == nil {
		t.Fatal("A закрыт раньше 60 с покоя")
	}
	clk.set(after.Add(60 * time.Second))
	a.nr.tick(after.Add(60 * time.Second))
	if findPoolNode(a, "A") != nil {
		t.Fatal("A не закрыт после 60 с покоя без lease")
	}
	if got := a.nr.snapshot()["draining"]; got != 0 {
		t.Fatalf("draining после закрытия = %v, хотим 0", got)
	}
	// Поток 2 на B остаётся закреплённым.
	l2, ok := a.nr.pool.Lease(a.nr.flows[2])
	if !ok || l2.Released || l2.NodeID != "B" {
		t.Fatalf("lease потока 2: %#v ok=%v", l2, ok)
	}
}

func findPoolNode(a *AdaptiveSession, id string) *nodepool.NodeState {
	for _, n := range a.nr.pool.Snapshot().Nodes {
		if n.ID == id {
			c := n
			return &c
		}
	}
	return nil
}

// TestNodeRouterPinnedExplicitNotDisplaced — закреплённый/явный узел не
// вытесняется, не отдаётся авто-потокам и не меняется автоматически.
func TestNodeRouterPinnedExplicitNotDisplaced(t *testing.T) {
	t.Run("pinned", func(t *testing.T) {
		auto := degradeAuto(t, map[string]any{"ask_before_switch": false})
		auto, err := auto.ApplyPatch(map[string]any{"pool": map[string]any{"allow": []any{}, "max_ready": 1}})
		if err != nil {
			t.Fatal(err)
		}
		_, a, clk, _ := newRouterSession(t, routerOpts{
			auto: auto, reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), selectionMode: "manual", activeNode: "A", engine: "A",
		})
		if !a.nr.metas["A"].pinned || a.nr.pinned != "A" {
			t.Fatalf("A не pinned: meta=%v pinned=%q", a.nr.metas["A"].pinned, a.nr.pinned)
		}
		// Второй узел не вытесняет закреплённый A (max_ready=1, слот занят).
		if a.nr.confirmNode(a, "B", true, clk.now()) {
			t.Fatal("B вытеснил закреплённый A")
		}
		if snap := a.nr.pool.Snapshot(); snap.Ready != 1 || a.nr.pool.ActiveNode() != "A" {
			t.Fatalf("пул: ready=%d active=%q", snap.Ready, a.nr.pool.ActiveNode())
		}
		// Авто-поток не получает закреплённый узел.
		if _, err := a.nr.pool.Acquire(nodepool.AcquireRequest{FlowID: "auto-1"}); err != nodepool.ErrDeferred {
			t.Fatalf("авто-поток на pinned: err=%v, хотим ErrDeferred", err)
		}
		// Явный поток на закреплённый узел — lease выдаётся (pinned=active).
		if err := a.nr.acquireFlow(a, 6, clk.now()); err != nil || a.nr.flowNodes[6] != "A" {
			t.Fatalf("pinned поток: err=%v node=%q", err, a.nr.flowNodes[6])
		}
		// Автосмена пути не выполняется; уход с proxy на direct запрещён.
		if w, why, ch := a.nr.rankPaths(a, clk.now(), "proxy"); w != "proxy" || why != "pinned" || ch {
			t.Fatalf("rankPaths pinned: winner=%q why=%q changed=%v", w, why, ch)
		}
		// Деградация A не меняет его автоматически.
		a.evaluateQuality(clk.now())
		if a.nr.pool.ActiveNode() != "A" {
			t.Fatalf("pinned узел сменён автоматически: %q", a.nr.pool.ActiveNode())
		}
	})

	t.Run("explicit", func(t *testing.T) {
		rules := append([]any{}, adaptivePlanRules...)
		rules = append(rules, map[string]any{"path": "vpn", "domains": []any{"pin.example"}, "server": "B"})
		_, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			rules: rules, catalog: routerCatalog("A", "B"), engine: "A",
		})
		if !a.nr.metas["B"].explicit || a.nr.metas["A"].explicit {
			t.Fatalf("explicit: B=%v A=%v", a.nr.metas["B"].explicit, a.nr.metas["A"].explicit)
		}
		if !a.nr.confirmNode(a, "B", true, clk.now()) {
			t.Fatal("B не подтверждён")
		}
		// Авто-поток выбирает незакреплённый A, а не explicit B.
		lease, err := a.nr.pool.Acquire(nodepool.AcquireRequest{FlowID: "auto-2"})
		if err != nil || lease.NodeID != "A" {
			t.Fatalf("авто-поток при explicit B: lease=%#v err=%v", lease, err)
		}
		// Явный поток на explicit B — можно.
		leaseB, err := a.nr.pool.Acquire(nodepool.AcquireRequest{FlowID: "explicit-1", PinnedNode: "B"})
		if err != nil || leaseB.NodeID != "B" {
			t.Fatalf("explicit поток: lease=%#v err=%v", leaseB, err)
		}
	})
}

// TestNodeRouterPoolStartLimitsAndFailedKeepsActive — одновременно один
// starting; max_ready=2 → третий не стартует; MarkFailed оставляет active.
func TestNodeRouterPoolStartLimitsAndFailedKeepsActive(t *testing.T) {
	_, a, clk, _ := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
		catalog: routerCatalog("A", "B", "C"), engine: "A",
	})
	p := a.nr.pool
	if snap := p.Snapshot(); snap.Ready != 1 || p.ActiveNode() != "A" {
		t.Fatalf("старт пула: ready=%d active=%q", snap.Ready, p.ActiveNode())
	}
	id, gen, ok := p.NextStart()
	if !ok || id != "B" {
		t.Fatalf("NextStart: id=%q gen=%d ok=%v, хотим B", id, gen, ok)
	}
	if id2, _, ok2 := p.NextStart(); ok2 {
		t.Fatalf("второй NextStart при starting выдал %q", id2)
	}
	if snap := p.Snapshot(); snap.Starting != 1 {
		t.Fatalf("starting = %d, хотим 1", snap.Starting)
	}
	// Сбой кандидата не меняет действующий узел и не закрывает пул.
	if err := p.MarkFailed("B", gen, errNodeNotSelected); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	if p.ActiveNode() != "A" {
		t.Fatalf("MarkFailed сменил active: %q", p.ActiveNode())
	}
	if snap := p.Snapshot(); snap.Starting != 0 || snap.Ready != 1 {
		t.Fatalf("пул после MarkFailed: starting=%d ready=%d", snap.Starting, snap.Ready)
	}
	// Cooldown 30 с → B снова cold; готовим второй готовый узел C.
	clk.set(clk.now().Add(31 * time.Second))
	p.Tick()
	if !a.nr.confirmNode(a, "C", true, clk.now()) {
		t.Fatal("C не подтверждён")
	}
	snap := p.Snapshot()
	if snap.Ready != 2 {
		t.Fatalf("ready=%d, хотим 2 (A и C)", snap.Ready)
	}
	// max_ready=2: третий (B) не стартует, пока слабейший готовый не слабее
	// кандидата по истории (у B истории нет — равенство → текущие остаются).
	clk.set(clk.now().Add(31 * time.Second))
	p.Tick()
	if id3, _, ok3 := p.NextStart(); ok3 {
		t.Fatalf("третий узел стартовал при max_ready=2: %q", id3)
	}
	if snap := p.Snapshot(); snap.Starting != 0 || snap.Ready != 2 {
		t.Fatalf("после отказа третьего: starting=%d ready=%d", snap.Starting, snap.Ready)
	}
}

// TestNodeRouterNodeChangedAcrossRestart — node.changed публикуется с old/new
// при подтверждении узла и при смене узла новым поколением движка.
func TestNodeRouterNodeChangedAcrossRestart(t *testing.T) {
	s, a, clk, sub := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	first := nodeChangedOfScope(busEvents(sub), "node")
	if len(first) != 1 {
		t.Fatalf("node.changed(node) при Ready = %d, хотим 1", len(first))
	}
	if first[0]["old"] != "" || first[0]["new"] != "A" || eventString(t, first[0], "reason") != "engine_ready" {
		t.Fatalf("первое node.changed = %#v", first[0])
	}
	if first[0]["generation"] == nil || first[0]["epoch"] == nil || first[0]["timestamp"] == nil {
		t.Fatalf("node.changed без служебных полей: %#v", first[0])
	}
	// Рестарт движка с другим applied-узлом: новое поколение сессии.
	a.Retire()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a2 := s.newAdaptive(st, "B", in)
	if a2 == nil {
		t.Fatal("сессия B не создана")
	}
	a2.clock = clk.now
	a2.qualityNoLoop = true
	a2.Ready()
	t.Cleanup(a2.Retire)
	second := nodeChangedOfScope(busEvents(sub), "node")
	if len(second) != 1 {
		t.Fatalf("node.changed(node) после рестарта = %d, хотим 1", len(second))
	}
	if second[0]["old"] != "A" || second[0]["new"] != "B" || eventString(t, second[0], "reason") != "engine_ready" {
		t.Fatalf("node.changed после рестарта = %#v", second[0])
	}
	if snap := a2.nr.snapshot(); snap["active_node"] != "B" {
		t.Fatalf("активный узел после рестарта = %v", snap["active_node"])
	}
}

// TestNodeRouterCloseOnStopPanicAndConcurrency — Stop/panic.disable_all/Close
// закрывают пул, lease освобождаются; конкурентные вызовы не паникуют.
func TestNodeRouterCloseOnStopPanicAndConcurrency(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		s, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		_ = a.nr.acquireFlow(a, 7, clk.now())
		leaseID := a.nr.flows[7]
		if leaseID == "" {
			t.Fatal("lease не выдан")
		}
		s.Stop()
		snap := a.nr.pool.Snapshot()
		if !snap.Closed || a.nr.pool.ActiveNode() != "" {
			t.Fatalf("пул после Stop: closed=%v active=%q", snap.Closed, a.nr.pool.ActiveNode())
		}
		if l, ok := a.nr.pool.Lease(leaseID); !ok || !l.Released {
			t.Fatalf("lease после Stop: %#v ok=%v", l, ok)
		}
		if got := a.nr.snapshot()["closed"]; got != true {
			t.Fatalf("snapshot.closed = %v", got)
		}
		// Пул закрыт: закрытие повторно — no-op, новые lease не выдаются.
		a.nr.close()
		if _, err := a.nr.pool.Acquire(nodepool.AcquireRequest{FlowID: "late"}); err != nodepool.ErrClosed {
			t.Fatalf("Acquire после Stop: err=%v, хотим ErrClosed", err)
		}
		_ = clk
	})

	t.Run("panic", func(t *testing.T) {
		s, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		_ = a.nr.acquireFlow(a, 8, clk.now())
		leaseID := a.nr.flows[8]
		if leaseID == "" {
			t.Fatal("lease не выдан")
		}
		if _, perr := s.handlePanicDisableAll(map[string]any{"operation_id": "panic-router"}); perr != nil {
			t.Fatalf("panic.disable_all: %v", perr)
		}
		snap := a.nr.pool.Snapshot()
		if !snap.Closed || a.nr.pool.ActiveNode() != "" {
			t.Fatalf("пул после panic: closed=%v active=%q", snap.Closed, a.nr.pool.ActiveNode())
		}
		if l, ok := a.nr.pool.Lease(leaseID); !ok || !l.Released {
			t.Fatalf("lease после panic: %#v ok=%v", l, ok)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		s, a, clk, _ := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		now := clk.now()
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			g := g
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					flow := uint64(100 + g*100 + i)
					a.PlanFlow(flow, "forced.example:443", false)
					_ = a.nr.snapshot()
					_, _, _ = a.nr.rankPaths(a, now, "direct")
					a.ReleaseFlow(flow)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				a.evaluateQuality(now)
			}
		}()
		s.Stop()
		wg.Wait()
		if !a.nr.pool.Snapshot().Closed {
			t.Fatal("пул не закрыт после Stop")
		}
	})
}
