package daemon

import (
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// feedSampledFlow подаёт поток через реальный путь сэмплирования
// (sampleQualityFlows → Tracker.OnBytesOnce/OnDemand → классификатор):
// rate Б/с каждую секунду, evaluateQuality на каждом такте.
func feedSampledFlow(t *testing.T, clk *fakeQualityClock, a *AdaptiveSession, target, upstream string, rate int64, seconds int) time.Time {
	t.Helper()
	return feedSampledFlowID(t, clk, a, target, upstream, 99, rate, seconds)
}

// feedSampledFlowID — то же для конкретного FlowID (закрытие/новый поток).
func feedSampledFlowID(t *testing.T, clk *fakeQualityClock, a *AdaptiveSession, target, upstream string, flowID uint64, rate int64, seconds int) time.Time {
	t.Helper()
	start := clk.now()
	var tx int64
	for i := 0; i < seconds; i++ {
		now := start.Add(time.Duration(i) * time.Second)
		clk.set(now)
		tx += rate
		bytes := tx
		a.Flows = func() []ConnectionInfo {
			return []ConnectionInfo{{FlowID: flowID, Epoch: a.Epoch(), Target: target, Upstream: upstream, RX: 1024, TX: bytes}}
		}
		a.evaluateQuality(now)
	}
	end := start.Add(time.Duration(seconds) * time.Second)
	clk.set(end)
	a.evaluateQuality(end)
	return end
}

// TestQualitySmallStreamNotDegradedByBytes — §4 п.3: чат/голос/малый поток
// игры (2 КиБ/с, ниже минимального уровня класса) не классифицируется как
// замедление только по числу байт: спрос не подтверждается объёмом,
// классификатор не выдаёт degraded, Plan остаётся direct.
func TestQualitySmallStreamNotDegradedByBytes(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	const target = "chat.example:443"
	key, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatal("key")
	}
	// 60 секунд ровного малого потока 2 КиБ/с (12 окон по 5 с).
	end := feedSampledFlow(t, clk, a, target, "direct", 2048, 60)
	if got := a.classifier.Snapshot(key, quality.DirDownload).State; got == quality.StateDegraded {
		t.Fatalf("малый поток классифицирован как degraded (state=%v, end=%v)", got, end.Sub(base))
	}
	if p, allowed, reason := a.Plan(target, false); p != "direct" || len(allowed) == 0 || allowed[0] != "direct" || reason == reasonQualityDegraded {
		t.Fatalf("после малого потока Plan=%q %v reason=%q, хотим direct", p, allowed, reason)
	}
	if evs := eventsOfType(busEvents(sub), "quality.degraded"); len(evs) != 0 {
		t.Fatalf("малый поток опубликовал quality.degraded: %v", evs)
	}
}

// TestQualityBulkClosedThenSmallSameKeyNotDegraded — регрессия ревью §4:
// признак объёма принадлежит потоку (FlowID). После закрытия объёмного
// потока новый малый поток (чат/телеметрия 2 КиБ/с) на том же ключе
// host:port/path/upstream не наследует bulk/старую базу и не даёт degraded.
func TestQualityBulkClosedThenSmallSameKeyNotDegraded(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	const target = "shared-host.example:443"
	key, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatal("key")
	}
	// 1) Объёмный поток 64 КиБ/с, 40 с: healthy, база 64 КиБ/с.
	t1 := feedSampledFlowID(t, clk, a, target, "direct", 99, 64*1024, 40)
	if st := a.classifier.Snapshot(key, quality.DirDownload).State; st == quality.StateDegraded {
		t.Fatalf("до ограничения degraded: %v", st)
	}
	// 2) Поток закрыт: Flows() пуст 5 с (пауза/закрытие соединения).
	for i := 0; i < 5; i++ {
		now := t1.Add(time.Duration(i) * time.Second)
		clk.set(now)
		a.Flows = func() []ConnectionInfo { return nil }
		a.evaluateQuality(now)
	}
	// 3) Новый малый поток (FlowID 100) на том же ключе: 2 КиБ/с, 30 с.
	clk.set(t1.Add(5 * time.Second))
	_ = feedSampledFlowID(t, clk, a, target, "direct", 100, 2048, 30)

	if st := a.classifier.Snapshot(key, quality.DirDownload).State; st == quality.StateDegraded {
		t.Fatalf("новый малый поток на том же ключе унаследовал bulk закрытого потока: state=%v", st)
	}
	if p, allowed, reason := a.Plan(target, false); p != "direct" || len(allowed) == 0 || allowed[0] != "direct" || reason == reasonQualityDegraded {
		t.Fatalf("Plan=%q %v reason=%q, хотим direct", p, allowed, reason)
	}
	if evs := eventsOfType(busEvents(sub), "quality.degraded"); len(evs) != 0 {
		t.Fatalf("малый поток на том же ключе опубликовал quality.degraded: %v", evs)
	}
}

// TestQualityBulkTTLExpiresForThrottledFlow — признак объёма потока
// снимается по TTL без объёмного прироста (sampleBulkTTL > qualityDegradeHold):
// уже открытый throttled-поток сначала подтверждает degraded за 3 окна, а
// затем (после TTL) demand по одному приросту больше не продлевается;
// запись потока удаляется из таблицы.
func TestQualityBulkTTLExpiresForThrottledFlow(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	const target = "ttl.example:443"
	key, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatal("key")
	}
	if sampleBulkTTL <= qualityDegradeHold {
		t.Fatalf("sampleBulkTTL=%v должен быть больше qualityDegradeHold=%v", sampleBulkTTL, qualityDegradeHold)
	}
	_ = feedSampledFlowID(t, clk, a, target, "direct", 99, 64*1024, 40)
	_ = feedSampledFlowID(t, clk, a, target, "direct", 99, 1024, 15)
	if st := a.classifier.Snapshot(key, quality.DirDownload).State; st != quality.StateDegraded {
		t.Fatalf("throttled-поток не дал degraded за 3 окна: %v", st)
	}
	// Тот же поток «открыт», но без объёмного прироста дольше TTL.
	_ = feedSampledFlowID(t, clk, a, target, "direct", 99, 1024, int(sampleBulkTTL/time.Second)+5)
	a.sampleMu.Lock()
	bulk, exists := a.sampleBulk[99]
	n := len(a.sampleBulk)
	a.sampleMu.Unlock()
	if exists && bulk[quality.DirDownload] {
		t.Fatalf("признак объёма не снят по TTL: %+v", bulk)
	}
	if n != 0 {
		t.Fatalf("таблица sampleBulk не очищена: %d записей", n)
	}
	// После TTL прирост 1024 Б/с не синтезирует demand.
	_ = feedSampledFlowID(t, clk, a, target, "direct", 99, 1024, 2)
	a.sampleMu.Lock()
	demand := a.sampleDemand[key]
	a.sampleMu.Unlock()
	if demand[quality.DirDownload] {
		t.Fatal("после TTL demand продолжает синтезироваться по приросту")
	}
}

// TestRankCandidatesViewFieldsOnlyWhenMeasured — nit ревью: в candidates
// метрики присутствуют только при измерении (нет null/нулей-заглушек).
func TestRankCandidatesViewFieldsOnlyWhenMeasured(t *testing.T) {
	now := time.Unix(degradeBaseUnix, 0).UTC()
	cands := []quality.Candidate{
		{NodeID: "proxy", Samples: 5, WindowID: "w1", ObservedAt: now, Metrics: quality.Metrics{}},
		{NodeID: "B", Samples: 7, WindowID: "w1", ObservedAt: now, Metrics: quality.Metrics{
			Goodput: quality.Measured(1024), RTTMS: quality.Measured(5), JitterMS: quality.Measured(1), Loss: quality.Measured(0.1),
		}},
	}
	view := rankCandidatesView(cands, "B")
	if len(view) != 2 {
		t.Fatalf("кандидатов = %d, хотим 2", len(view))
	}
	for _, k := range []string{"goodput_bps", "rtt_ms", "jitter_ms", "loss"} {
		if _, exists := view[0][k]; exists {
			t.Fatalf("у неизмеренного кандидата есть поле %q: %#v", k, view[0])
		}
	}
	if view[0]["selected"] != false || view[0]["exit"] != "proxy" || view[0]["samples"] != 5 || view[0]["window"] != "w1" {
		t.Fatalf("базовые поля кандидата: %#v", view[0])
	}
	if view[1]["selected"] != true || view[1]["goodput_bps"] != 1024.0 || view[1]["rtt_ms"] != 5.0 {
		t.Fatalf("измеренные поля кандидата: %#v", view[1])
	}
}

// TestQualityBulkDemandDegradesAndEventsCarryMetrics — объёмный поток
// (64 КиБ/с, спрос подтверждён объёмом), затем ограничение до 1024 Б/с:
// три плохих окна → degraded → proxy; событие несёт шкалу/Б/с, RTT и jitter
// в мс, потери с размером выборки, кандидатов и причины выбора/отказа.
func TestQualityBulkDemandDegradesAndEventsCarryMetrics(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	const target = "video.example:443"
	key, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatal("key")
	}
	tr := a.qualityTracker()
	// Парные RTT (jitter EWMA) и потери по 30 нумерованным подтверждениям.
	for i := 0; i < 8; i++ {
		ts := base.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		tr.OnRTT(key, 12+float64(i%2)*4) // 12/16 мс → jitter EWMA > 0
	}
	tr.OnLoss(key, 30, 27, 0, 0) // 3/30 = 0.1
	t1 := feedSampledFlow(t, clk, a, target, "direct", 64*1024, 40)
	if snap := a.classifier.Snapshot(key, quality.DirDownload); snap.State == quality.StateDegraded {
		t.Fatalf("до ограничения degraded (end=%v)", t1.Sub(base))
	}
	_ = feedSampledFlow(t, clk, a, target, "direct", 1024, 20)

	if p, allowed, reason := a.Plan(target, false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != reasonQualityDegraded {
		t.Fatalf("после ограничения Plan=%q %v reason=%q, хотим proxy [proxy] %s", p, allowed, reason, reasonQualityDegraded)
	}
	degraded := eventsOfType(busEvents(sub), "quality.degraded")
	if len(degraded) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1", len(degraded))
	}
	ev := degraded[0]
	if got, _ := ev["window_goodput_bps"].(float64); got != 1024 {
		t.Fatalf("window_goodput_bps = %v, хотим 1024 (байт/с)", ev["window_goodput_bps"])
	}
	if got, _ := ev["rtt_ms"].(float64); got < 12 || got > 16 {
		t.Fatalf("rtt_ms = %v, хотим 12..16 мс", ev["rtt_ms"])
	}
	if got, ok := ev["jitter_ms"].(float64); !ok || got <= 0 {
		t.Fatalf("jitter_ms = %v, хотим > 0 мс", ev["jitter_ms"])
	}
	if got, _ := ev["loss"].(float64); got < 0.099 || got > 0.101 {
		t.Fatalf("loss = %v, хотим 0.1", ev["loss"])
	}
	if got, _ := ev["loss_sample"].(int); got != 30 {
		t.Fatalf("loss_sample = %v, хотим 30", ev["loss_sample"])
	}
	if ev["goodput_unit"] != "bytes/s" || ev["jitter_unit"] != "ms" {
		t.Fatalf("единицы не сохранены: goodput_unit=%v jitter_unit=%v", ev["goodput_unit"], ev["jitter_unit"])
	}
	tl, ok := ev["timeline"].([]map[string]any)
	if !ok || len(tl) == 0 {
		t.Fatalf("timeline отсутствует: %#v", ev["timeline"])
	}
	last := tl[len(tl)-1]
	if b, _ := last["goodput_bps"].(float64); b <= 0 {
		t.Fatalf("timeline без скорости Б/с: %#v", last)
	}
	cands, ok := ev["candidates"].([]map[string]any)
	if !ok || len(cands) == 0 {
		t.Fatalf("candidates отсутствуют: %#v", ev["candidates"])
	}
	if ev["choice_reason"] == "" || ev["reject_reason"] != "" {
		t.Fatalf("причины выбора/отказа: choice=%v reject=%v", ev["choice_reason"], ev["reject_reason"])
	}
}

// TestQualityPinnedKeepsRouteWithDiagnostics — §4 п.4: закреплённый A
// сохраняет маршрут (Plan остаётся direct), но диагностика доступна:
// quality.degraded с blocked_by=pinned и routing.action_required.
func TestQualityPinnedKeepsRouteWithDiagnostics(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	a.nr.pinned = "A" // ручной выбор узла: автосмена запрещена

	const target = "pinned-a.example:443"
	warmAndDegradeDirect(t, clk, a, directQualityKey(t, a, target))
	if p, allowed, reason := a.Plan(target, false); p != "direct" || len(allowed) == 0 || allowed[0] != "direct" || reason == reasonQualityDegraded {
		t.Fatalf("pinned A: Plan=%q %v reason=%q, хотим маршрут direct сохранён", p, allowed, reason)
	}
	evs := busEvents(sub)
	degraded := eventsOfType(evs, "quality.degraded")
	if len(degraded) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1", len(degraded))
	}
	if eventString(t, degraded[0], "blocked_by") != "pinned" || eventString(t, degraded[0], "reject_reason") != "pinned" {
		t.Fatalf("blocked_by=%v reject_reason=%v, хотим pinned", degraded[0]["blocked_by"], degraded[0]["reject_reason"])
	}
	actions := eventsOfType(evs, "routing.action_required")
	if len(actions) != 1 || eventString(t, actions[0], "blocked_by") != "pinned" {
		t.Fatalf("routing.action_required = %v, хотим 1 с blocked_by=pinned", actions)
	}
}

// TestQualityNoAlternativeNoCycles — §4 п.4: альтернативы нет (proxy
// запрещён политикой) — циклических переключений/перезапусков нет:
// degraded фиксируется один раз, маршрут остаётся direct, budget не растёт.
func TestQualityNoAlternativeNoCycles(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	a.policy.ProxyAllowed = false

	const target = "no-alt.example:443"
	key := directQualityKey(t, a, target)
	t0 := warmAndDegradeDirect(t, clk, a, key)
	for i := 0; i < 5; i++ {
		t0 = feedDownload(t, clk, a.qualityTracker(), key, t0, 5, degradeSlowRate, true)
		a.evaluateQuality(t0)
	}
	if p, allowed, _ := a.Plan(target, false); p != "direct" || len(allowed) == 0 || allowed[0] != "direct" {
		t.Fatalf("без альтернативы Plan=%q %v, хотим direct", p, allowed)
	}
	evs := busEvents(sub)
	if n := len(eventsOfType(evs, "quality.degraded")); n != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1 (без циклов)", n)
	}
	if a.switchBud.SwitchCount(clk.now()) != 0 {
		t.Fatalf("переключений = %d, хотим 0", a.switchBud.SwitchCount(clk.now()))
	}
	if n := len(eventsOfType(evs, "quality.recovered")); n != 0 {
		t.Fatalf("quality.recovered без восстановления = %d", n)
	}
}

// TestQualityStarterConfigApplied — §4 п.2–3: стартовые настройки стенда
// (StarterClassifierConfig: окна 5 с, 3 плохих окна, минимум 30 с между
// переключениями, 3 хороших окна для восстановления) реально применяются
// классификатором и бюджетом сессии через единую конфигурацию.
func TestQualityStarterConfigApplied(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	a.setQualityConfig(quality.StarterClassifierConfig())
	if got := a.qualityConfig(); got.MinSwitchInterval != 30*time.Second || got.RecoveryObservations != 3 || got.ConsecutiveWindows != 3 || got.Window != 5*time.Second {
		t.Fatalf("конфигурация не применена: %+v", got)
	}
	if got := a.switchBud.MinInterval(); got != 30*time.Second {
		t.Fatalf("бюджет переключений min interval = %v, хотим 30s", got)
	}
	if a.nr == nil || a.nr.switchBud == nil || a.nr.switchBud.MinInterval() != 30*time.Second {
		t.Fatalf("бюджет пути не получил min interval 30s")
	}
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	const target = "starter.example:443"
	key := directQualityKey(t, a, target)
	tr := a.qualityTracker()
	start := clk.now()
	t1 := feedDownload(t, clk, tr, key, start, 35, degradeGoodRate, true)
	a.evaluateQuality(t1)
	t2 := feedDownload(t, clk, tr, key, t1, 10, degradeSlowRate, true)
	a.evaluateQuality(t2)
	if snap := a.classifier.Snapshot(key, quality.DirDownload); snap.State == quality.StateDegraded {
		t.Fatalf("два плохих окна дали degraded (хотим порог 3 окна)")
	}
	t3 := feedDownload(t, clk, tr, key, t2, 5, degradeSlowRate, true)
	a.evaluateQuality(t3)
	if snap := a.classifier.Snapshot(key, quality.DirDownload); snap.State != quality.StateDegraded {
		t.Fatalf("три плохих окна не дали degraded: %v", snap.State)
	}
	degradedAt := clk.now()

	// Восстановление: hold 120 с, затем три хороших окна (соседние, разнос 5 с).
	t4 := feedDownload(t, clk, tr, key, degradedAt.Add(qualityDegradeHold), 10, degradeGoodRate, true)
	a.evaluateQuality(t4)
	if p, _, _ := a.Plan(target, false); p != "proxy" {
		t.Fatalf("после двух хороших окон direct вернулся раньше трёх: %q", p)
	}
	t5 := feedDownload(t, clk, tr, key, t4, 5, degradeGoodRate, true)
	a.evaluateQuality(t5)
	if p, _, _ := a.Plan(target, false); p != "direct" {
		t.Fatalf("после трёх хороших окон direct не восстановлен: %q", p)
	}
	recoveredAt := clk.now()
	evs := busEvents(sub)
	if n := len(eventsOfType(evs, "quality.recovered")); n != 1 {
		t.Fatalf("quality.recovered = %d, хотим 1", n)
	}
	if n := len(eventsOfType(evs, "quality.degraded")); n != 1 {
		t.Fatalf("quality.degraded после первого переключения = %d, хотим 1", n)
	}

	// Минимум 30 с между переключениями: повторная деградация через 15 с
	// после восстановления блокируется cooldown, маршрут остаётся direct.
	t6 := feedDownload(t, clk, tr, key, recoveredAt, 15, degradeSlowRate, true)
	a.evaluateQuality(t6)
	if p, _, reason := a.Plan(target, false); p != "direct" || reason == reasonQualityDegraded {
		t.Fatalf("cooldown не удержал маршрут: primary=%q reason=%q", p, reason)
	}
	evs = append(evs, busEvents(sub)...)
	degraded := eventsOfType(evs, "quality.degraded")
	if len(degraded) != 2 {
		t.Fatalf("quality.degraded = %d, хотим 2", len(degraded))
	}
	if eventString(t, degraded[1], "blocked_by") != "switch_cooldown" {
		t.Fatalf("blocked_by = %v, хотим switch_cooldown", degraded[1]["blocked_by"])
	}
}

// TestQualitySetConfigWithLoopRunningRefused — §4 nit: после запуска
// фонового цикла оценки setQualityConfig не подменяет живые classifier/
// switchBud (гонка с читателями без qualityMu), возвращает false, конфиг
// остаётся прежним; до запуска/без цикла (qualityNoLoop) — применяется.
func TestQualitySetConfigWithLoopRunningRefused(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, degradeSwitchAuto(t), clk.now, true)
	if ok := a.setQualityConfig(quality.StarterClassifierConfig()); ok {
		t.Fatal("setQualityConfig при работающем цикле оценки вернул true")
	}
	if got := a.qualityConfig(); got.MinSwitchInterval != 0 || got.RecoveryObservations != 2 {
		t.Fatalf("конфигурация подменена на ходу: %+v", got)
	}
	a.Retire()
	// После остановки цикла (qualStop == nil) подмена снова допустима.
	if ok := a.setQualityConfig(quality.StarterClassifierConfig()); !ok {
		t.Fatal("setQualityConfig после остановки цикла отклонён")
	}
	if got := a.qualityConfig(); got.MinSwitchInterval != 30*time.Second || got.RecoveryObservations != 3 {
		t.Fatalf("конфигурация не применена после остановки цикла: %+v", got)
	}
}

// TestRankEventsCarryCandidates — §4 nit: node.changed и
// routing.action_required ранжирования несут candidates (выход, Б/с,
// отсчёты, окно, observed_ms, selected).
func TestRankEventsCarryCandidates(t *testing.T) {
	checkCands := func(t *testing.T, ev map[string]any, wantSel string) {
		t.Helper()
		cands, ok := ev["candidates"].([]map[string]any)
		if !ok || len(cands) < 2 {
			t.Fatalf("candidates отсутствуют/мало: %#v", ev["candidates"])
		}
		sel := ""
		for _, c := range cands {
			if c["selected"] == true {
				sel, _ = c["exit"].(string)
			}
			if s, _ := c["samples"].(int); s <= 0 {
				t.Fatalf("кандидат без отсчётов: %#v", c)
			}
			if w, _ := c["window"].(string); w == "" {
				t.Fatalf("кандидат без окна: %#v", c)
			}
			if ms, _ := c["observed_ms"].(int64); ms <= 0 {
				t.Fatalf("кандидат без observed_ms: %#v", c)
			}
			if bps, ok := c["goodput_bps"].(float64); !ok || bps <= 0 {
				t.Fatalf("кандидат без скорости Б/с: %#v", c)
			}
		}
		if sel != wantSel {
			t.Fatalf("selected=%q, хотим %q (%#v)", sel, wantSel, cands)
		}
	}

	t.Run("node.changed rank", func(t *testing.T) {
		_, a, clk, sub := newRouterSession(t, routerOpts{
			auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(),
			catalog: routerCatalog("A", "B"), engine: "A",
		})
		feedPathRates(t, clk, a, clk.now(), routerSlowRate, routerFastRate)
		for i := 0; i < 3; i++ {
			a.Plan("unknown.example:443", false)
		}
		changed := nodeChangedOfScope(busEvents(sub), "path")
		if len(changed) != 1 {
			t.Fatalf("node.changed(path) = %d, хотим 1", len(changed))
		}
		checkCands(t, changed[0], "proxy")
	})

	t.Run("routing.action_required rank", func(t *testing.T) {
		_, a, clk, sub := newRouterSession(t, routerOpts{
			auto:  degradeAuto(t, map[string]any{"ask_before_switch": true}),
			reach: routerReachNoPrefer(), catalog: routerCatalog("A", "B"), engine: "A",
		})
		feedPathRates(t, clk, a, clk.now(), routerSlowRate, routerFastRate)
		for i := 0; i < 3; i++ {
			a.Plan("unknown.example:443", false)
		}
		evs := busEvents(sub)
		actions := eventsOfType(evs, "routing.action_required")
		rankBlocked := 0
		for _, act := range actions {
			if act["reason"] != reasonQualityRank {
				continue
			}
			rankBlocked++
			checkCands(t, act, "proxy")
			if act["reject_reason"] != "ask_before_switch" {
				t.Fatalf("reject_reason = %v, хотим ask_before_switch", act["reject_reason"])
			}
		}
		if rankBlocked == 0 {
			t.Fatalf("нет routing.action_required ранжирования: %v", actions)
		}
	})
}

// TestQualityUDPSilenceNoLoss — §4 п.4: потери не вычисляются из
// произвольного молчания UDP: без активной нумерованной пробы Loss
// недостоверен (Valid=false), классификатор не degraded.
func TestQualityUDPSilenceNoLoss(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	const target = "game.example:3478"
	k, ok := a.qualityKey(target, "direct", true)
	if !ok {
		t.Fatal("key")
	}
	tr := a.qualityTracker()
	for i := 0; i < 20; i++ {
		ts := base.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		tr.OnDemand(k, quality.DirDownload, true)
		tr.OnBytes(k, quality.DirDownload, 256, ts)
	}
	// Молчание 60 с: никаких пакетов, но и никакой активной пробы.
	silent := base.Add(80 * time.Second)
	clk.set(silent)
	tr.Tick(silent)
	if _, ok := tr.Loss(k); ok {
		t.Fatal("потери вычислены из молчания UDP без нумерованной пробы")
	}
	if m, _ := tr.Quality(k, silent); m.Loss.Valid {
		t.Fatalf("устаревшие/выдуманные потери стали валидными: %+v", m.Loss)
	}
	if snap := a.classifier.Snapshot(k, quality.DirDownload); snap.State == quality.StateDegraded {
		t.Fatalf("UDP-молчание дало degraded")
	}
}
