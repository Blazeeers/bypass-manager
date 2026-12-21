package quality

import (
	"strings"
	"testing"
	"time"
)

type harness struct {
	clk *fakeClock
	tr  *Tracker
	cl  *Classifier
}

func newHarness() *harness {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	return &harness{clk: clk, tr: tr, cl: NewClassifier(tr, DefaultClassifierConfig())}
}

// feed — наблюдения одного ключа за пятисекундное окно.
type feed struct {
	key    Key
	dir    Direction
	bps    int64 // байт в каждой секунде окна
	first  int64 // байт в первой секунде окна (0 — как bps); быстрый первый фрагмент
	demand bool
}

// step проходит 5 секунд окна, подаёт байты посекундно и вызывает Evaluate
// в конце окна. Возвращает события этого Evaluate.
func (h *harness) step(feeds ...feed) []Event {
	start := h.clk.t
	for _, f := range feeds {
		h.clk.t = start
		if f.demand {
			h.tr.OnDemand(f.key, f.dir, true)
		} else {
			h.tr.OnDemand(f.key, f.dir, false)
		}
	}
	for s := 0; s < WindowSeconds; s++ {
		h.clk.t = start.Add(time.Duration(s) * time.Second)
		for _, f := range feeds {
			b := f.bps
			if s == 0 && f.first > 0 {
				b = f.first
			}
			if b > 0 {
				h.tr.OnBytes(f.key, f.dir, b, h.clk.t)
			}
		}
	}
	h.clk.t = start.Add(WindowSeconds * time.Second)
	return h.cl.Evaluate(h.clk.t)
}

func (h *harness) idle(d time.Duration) {
	h.clk.t = h.clk.t.Add(d)
	h.cl.Evaluate(h.clk.t)
}

func eventsOf(evs []Event, kind EventKind, dir Direction) []Event {
	var out []Event
	for _, ev := range evs {
		if ev.Kind == kind && ev.Direction == dir {
			out = append(out, ev)
		}
	}
	return out
}

const healthyBps = int64(8 * 1024 * 1024)

// feedBaseline набирает 7 здоровых окон: медиана ≥6 окон готова, состояние healthy.
func (h *harness) feedBaseline(keys ...Key) []Event {
	var all []Event
	for i := 0; i < 7; i++ {
		feeds := make([]feed, 0, len(keys))
		for _, k := range keys {
			feeds = append(feeds, feed{key: k, dir: DirDownload, bps: healthyBps, demand: true})
		}
		all = append(all, h.step(feeds...)...)
	}
	return all
}

// Сценарий: A ping/TCP ок, скорость падает до 1024 B/s при спросе.
// База 8 МиБ/с → 3 окна по 1024 B/s → degraded.
func TestDegradeSlowAfterPingOK(t *testing.T) {
	h := newHarness()
	key := testKey("game.example")
	h.cl.SetClass(key, ClassBulk)
	h.tr.OnRTT(key, 20)

	for _, ev := range h.feedBaseline(key) {
		if ev.Kind == KindDegraded {
			t.Fatalf("unexpected degraded during baseline: %+v", ev)
		}
	}
	snap := h.cl.Snapshot(key, DirDownload)
	if snap.State != StateHealthy || !snap.BaselineReady {
		t.Fatalf("baseline state = %+v", snap)
	}
	approx(t, "baseline", snap.Baseline, float64(healthyBps), 1e-6)

	ev1 := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	s1 := eventsOf(ev1, KindSuspect, DirDownload)
	if len(s1) != 1 {
		t.Fatalf("first slow window: suspect events = %d (%+v)", len(s1), ev1)
	}
	if len(eventsOf(ev1, KindDegraded, DirDownload)) != 0 {
		t.Fatal("one window must not degrade")
	}
	if snap := h.cl.Snapshot(key, DirDownload); snap.State != StateSuspect {
		t.Fatalf("state after 1 window = %s", snap.State)
	}

	ev2 := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	if len(eventsOf(ev2, KindDegraded, DirDownload)) != 0 {
		t.Fatal("two windows must not degrade")
	}
	if snap := h.cl.Snapshot(key, DirDownload); snap.State != StateSuspect || snap.Streak != 2 {
		t.Fatalf("state after 2 windows = %+v", snap)
	}

	ev3 := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	d1 := eventsOf(ev3, KindDegraded, DirDownload)
	if len(d1) != 1 {
		t.Fatalf("third slow window: degraded events = %d (%+v)", len(d1), ev3)
	}
	ev := d1[0]
	if ev.Key != key || ev.State != StateDegraded {
		t.Fatalf("degraded event = %+v", ev)
	}
	approx(t, "evidence baseline", ev.Evidence.Baseline, float64(healthyBps), 1e-6)
	approx(t, "evidence sustained", ev.Evidence.WindowGoodput, 1024, 1e-6)
	if ev.Evidence.Drop < 0.8 || !ev.Evidence.DemandConfirmed || ev.Evidence.SlowWindows != 3 {
		t.Fatalf("evidence = %+v", ev.Evidence)
	}
	if ev.Evidence.WindowBytes != 1024*5 {
		t.Fatalf("window bytes = %d", ev.Evidence.WindowBytes)
	}
	if ev.Confidence < 0.5 {
		t.Fatalf("confidence = %v", ev.Confidence)
	}

	snap = h.cl.Snapshot(key, DirDownload)
	if snap.State != StateDegraded || !snap.Frozen {
		t.Fatalf("state after degrade = %+v", snap)
	}
	if !snap.HoldUntil.Equal(h.clk.t.Add(120 * time.Second)) {
		t.Fatalf("hold until = %v, want %v", snap.HoldUntil, h.clk.t.Add(120*time.Second))
	}
	if snap.FailureVolume < 1024*15 || snap.FailureDuration != 15*time.Second {
		t.Fatalf("failure stats = %d bytes / %v", snap.FailureVolume, snap.FailureDuration)
	}
	// RTT/Jitter не изменились: ping ok, проблема только в скорости.
	if rtt, ok := h.tr.RTT(key); !ok || rtt != 20 {
		t.Fatalf("rtt = %v,%v", rtt, ok)
	}
	// upload-направление не деградировало (разделение направлений)
	if up := h.cl.Snapshot(key, DirUpload); up.State == StateDegraded {
		t.Fatalf("upload must not degrade from download: %+v", up)
	}
}

func TestDegradePauseBreaksSeries(t *testing.T) {
	h := newHarness()
	key := testKey("video.example")
	h.cl.SetClass(key, ClassBulk)
	h.feedBaseline(key)

	h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	if st := h.cl.Snapshot(key, DirDownload).State; st != StateSuspect {
		t.Fatalf("state = %s, want suspect", st)
	}
	// пауза/бездействие: спроса нет, байт нет — это не деградация и серия рвётся
	evPause := h.step(feed{key: key, dir: DirDownload, bps: 0, demand: false})
	for _, ev := range evPause {
		if ev.Kind == KindDegraded && ev.Direction == DirDownload {
			t.Fatalf("pause must not degrade: %+v", ev)
		}
	}
	snap := h.cl.Snapshot(key, DirDownload)
	if snap.State == StateDegraded || snap.State == StateSuspect || snap.Streak != 0 {
		t.Fatalf("after pause = %+v", snap)
	}
	// серия начинается заново: 2 медленных окна → только suspect
	h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	if st := h.cl.Snapshot(key, DirDownload); st.State != StateSuspect || st.Streak != 2 {
		t.Fatalf("restarted series = %+v", st)
	}
	ev := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
	if len(eventsOf(ev, KindDegraded, DirDownload)) != 1 {
		t.Fatalf("third consecutive window must degrade: %+v", ev)
	}
}

func TestDegradeFastFirstFragmentSlowTail(t *testing.T) {
	h := newHarness()
	key := testKey("cdn.example")
	h.cl.SetClass(key, ClassBulk)
	h.feedBaseline(key)

	// Первая секунда окна быстрая (64 МиБ за секунду → среднее окна ~13 МиБ/с,
	// выше базы), хвост 4 с — по 1024 B/s. Устойчивый участок = минимум хвоста.
	fastFirst := int64(64 * 1024 * 1024)
	var lastEv []Event
	for i := 0; i < 3; i++ {
		lastEv = h.step(feed{key: key, dir: DirDownload, bps: 1024, first: fastFirst, demand: true})
	}
	d := eventsOf(lastEv, KindDegraded, DirDownload)
	if len(d) != 1 {
		t.Fatalf("fast first fragment masked slow tail: %+v (state %s)", lastEv, h.cl.Snapshot(key, DirDownload).State)
	}
	approx(t, "sustained tail", d[0].Evidence.WindowGoodput, 1024, 1e-6)
	if d[0].Evidence.WindowBytes < fastFirst {
		t.Fatalf("window bytes = %d, expected fast burst included", d[0].Evidence.WindowBytes)
	}
}

func TestDegradeColdStart1024(t *testing.T) {
	h := newHarness()
	key := testKey("cold.example")
	h.cl.SetClass(key, ClassBulk)

	var degraded *Event
	for i := 0; i < 3; i++ {
		evs := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
		if i == 0 && len(eventsOf(evs, KindSuspect, DirDownload)) != 1 {
			t.Fatalf("cold start first window must be suspect: %+v", evs)
		}
		if i < 2 && len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
			t.Fatal("cold start degraded too early")
		}
		if d := eventsOf(evs, KindDegraded, DirDownload); len(d) == 1 {
			degraded = &d[0]
		}
	}
	if degraded == nil {
		t.Fatalf("cold start 1024 B/s must degrade by class minimum, state=%s", h.cl.Snapshot(key, DirDownload).State)
	}
	if degraded.Reason != "below_class_minimum" {
		t.Fatalf("reason = %q", degraded.Reason)
	}
	if degraded.Evidence.Baseline != 0 {
		t.Fatalf("cold start has no baseline: %+v", degraded.Evidence)
	}
	approx(t, "sustained", degraded.Evidence.WindowGoodput, 1024, 1e-6)

	// Холодный старт с нормальной скоростью: warming → baseline → healthy.
	good := testKey("cold-good.example")
	h.cl.SetClass(good, ClassBulk)
	evs := h.step(feed{key: good, dir: DirDownload, bps: 1024 * 1024, demand: true})
	if len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
		t.Fatal("above-minimum cold start must not degrade")
	}
	snap := h.cl.Snapshot(good, DirDownload)
	if snap.State != StateWarming || snap.BaselineReady {
		t.Fatalf("after first healthy window: %+v", snap)
	}
	for i := 0; i < 6; i++ {
		h.step(feed{key: good, dir: DirDownload, bps: 1024 * 1024, demand: true})
	}
	snap = h.cl.Snapshot(good, DirDownload)
	if snap.State != StateHealthy || !snap.BaselineReady {
		t.Fatalf("after 7 healthy windows: %+v", snap)
	}
}

func TestDegradeNoDemandOpaqueOnlySuspect(t *testing.T) {
	h := newHarness()
	plain := testKey("slow-receiver.example")
	opaque := testKey("tls.example")
	opaque.Host = "tls.example"
	h.cl.SetClass(plain, ClassBulk)
	h.cl.SetClass(opaque, ClassBulk)
	h.cl.SetOpaqueTLS(opaque, true)
	h.feedBaseline(plain, opaque)

	// Медленные окна БЕЗ подтверждённого спроса: медленный получатель,
	// backpressure, пауза плеера — не подтверждение ограничения.
	gotSuspect := false
	for i := 0; i < 5; i++ {
		evs := h.step(
			feed{key: plain, dir: DirDownload, bps: 1024, demand: false},
			feed{key: opaque, dir: DirDownload, bps: 1024, demand: false},
		)
		if len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
			t.Fatalf("no-demand window must not degrade: %+v", evs)
		}
		if len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
			t.Fatalf("opaque TLS without demand degraded: %+v", evs)
		}
		for _, ev := range eventsOf(evs, KindSuspect, DirDownload) {
			if ev.Key == opaque {
				gotSuspect = true
				if ev.Reason != "no_confirmed_demand" || ev.Confidence > 0.5 {
					t.Fatalf("opaque suspect = %+v", ev)
				}
			} else {
				t.Fatalf("plain key raised suspect without demand: %+v", ev)
			}
		}
	}
	if st := h.cl.Snapshot(plain, DirDownload).State; st == StateDegraded || st == StateSuspect {
		t.Fatalf("plain without demand = %s", st)
	}
	// Непрозрачный TLS без спроса — только подозрение, никогда degraded.
	for i := 0; i < 5; i++ {
		evs := h.step(feed{key: opaque, dir: DirDownload, bps: 1024, demand: false})
		if len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
			t.Fatalf("opaque TLS without demand degraded: %+v", evs)
		}
	}
	if !gotSuspect {
		t.Fatal("opaque TLS without demand must raise suspect")
	}
	if st := h.cl.Snapshot(opaque, DirDownload).State; st != StateSuspect {
		t.Fatalf("opaque state = %s, want suspect", st)
	}
	// подтверждённый спрос и здоровое окно снимают подозрение
	evs := h.step(feed{key: opaque, dir: DirDownload, bps: healthyBps, demand: true})
	if len(eventsOf(evs, KindDegraded, DirDownload)) != 0 {
		t.Fatalf("healthy window degraded: %+v", evs)
	}
	if st := h.cl.Snapshot(opaque, DirDownload).State; st != StateHealthy {
		t.Fatalf("opaque state after healthy window = %s", st)
	}
}

func TestDegradeRecoveryHoldAndTwoObservations(t *testing.T) {
	h := newHarness()
	key := testKey("recover.example")
	h.cl.SetClass(key, ClassBulk)
	h.feedBaseline(key)

	var degradedAt time.Time
	for i := 0; i < 3; i++ {
		evs := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: true})
		if d := eventsOf(evs, KindDegraded, DirDownload); len(d) == 1 {
			degradedAt = d[0].Time
		}
	}
	if degradedAt.IsZero() {
		t.Fatal("not degraded")
	}
	holdUntil := degradedAt.Add(120 * time.Second)
	snap := h.cl.Snapshot(key, DirDownload)
	if !snap.HoldUntil.Equal(holdUntil) {
		t.Fatalf("holdUntil = %v want %v", snap.HoldUntil, holdUntil)
	}

	// Здоровые окна до истечения удержания не восстанавливают.
	for i := 0; i < 2; i++ {
		evs := h.step(feed{key: key, dir: DirDownload, bps: healthyBps, demand: true})
		if len(eventsOf(evs, KindRecovered, DirDownload)) != 0 {
			t.Fatalf("recovered during hold: %+v", evs)
		}
		if st := h.cl.Snapshot(key, DirDownload).State; st != StateDegraded {
			t.Fatalf("state during hold = %s", st)
		}
	}

	// Снимаем спрос и ждём окончания удержания без данных.
	h.tr.OnDemand(key, DirDownload, false)
	for h.clk.t.Before(holdUntil) {
		h.step()
	}
	if !h.clk.t.Equal(holdUntil) {
		t.Fatalf("clock = %v, hold = %v", h.clk.t, holdUntil)
	}
	if st := h.cl.Snapshot(key, DirDownload).State; st != StateDegraded {
		t.Fatalf("hold ended but state = %s", st)
	}

	// Первое здоровое наблюдение → recovering.
	evs := h.step(feed{key: key, dir: DirDownload, bps: healthyBps, demand: true})
	if len(eventsOf(evs, KindRecovered, DirDownload)) != 0 {
		t.Fatalf("recovered after one observation: %+v", evs)
	}
	snap = h.cl.Snapshot(key, DirDownload)
	if snap.State != StateRecovering || snap.RecoveryObservations != 1 {
		t.Fatalf("after first healthy = %+v", snap)
	}

	// Второе окно ближе 10 с к первому — не независимо, восстановления нет.
	evs = h.step(feed{key: key, dir: DirDownload, bps: healthyBps, demand: true})
	if len(eventsOf(evs, KindRecovered, DirDownload)) != 0 {
		t.Fatalf("recovered with observations 5s apart: %+v", evs)
	}
	if st := h.cl.Snapshot(key, DirDownload).State; st != StateRecovering {
		t.Fatalf("state after close observation = %s", st)
	}

	// Третье окно: начало на 10 с позже первого независимого → recovered.
	evs = h.step(feed{key: key, dir: DirDownload, bps: healthyBps, demand: true})
	rec := eventsOf(evs, KindRecovered, DirDownload)
	if len(rec) != 1 {
		t.Fatalf("recovered events = %d (%+v)", len(rec), evs)
	}
	if rec[0].State != StateHealthy || rec[0].Evidence.FailureVolume == 0 || rec[0].Evidence.FailureDuration == 0 {
		t.Fatalf("recovered event = %+v", rec[0])
	}
	snap = h.cl.Snapshot(key, DirDownload)
	if snap.State != StateHealthy || snap.Frozen || snap.Streak != 0 {
		t.Fatalf("after recovery = %+v", snap)
	}
}

func TestDegradeSwitchBudget(t *testing.T) {
	h := newHarness()
	b := NewSwitchBudget(DefaultClassifierConfig())
	now := baseTime()
	if !b.AllowSwitch(now, false) {
		t.Fatal("first switch must be allowed")
	}
	b.RecordSwitch(now)
	b.RecordSwitch(now.Add(time.Minute))
	if b.AllowSwitch(now.Add(2*time.Minute), false) {
		t.Fatal("third switch within 10 min must be forbidden")
	}
	if !b.AllowSwitch(now.Add(2*time.Minute), true) {
		t.Fatal("urgent (confirmed outage) switch must bypass limit")
	}
	if b.SwitchCount(now.Add(2*time.Minute)) != 2 {
		t.Fatalf("switch count = %d", b.SwitchCount(now.Add(2*time.Minute)))
	}
	if !b.AllowSwitch(now.Add(11*time.Minute), false) {
		t.Fatal("after 10 min window switches must be allowed again")
	}
	// отдельный лимит ротации узла
	if !b.AllowNodeRotation(now, false) {
		t.Fatal("first node rotation must be allowed")
	}
	b.RecordNodeRotation(now)
	b.RecordNodeRotation(now.Add(time.Minute))
	if b.AllowNodeRotation(now.Add(2*time.Minute), false) {
		t.Fatal("third node rotation within window must be forbidden")
	}
	if b.NodeRotationCount(now.Add(2*time.Minute)) != 2 {
		t.Fatalf("rotation count = %d", b.NodeRotationCount(now.Add(2*time.Minute)))
	}
	if !b.AllowNodeRotation(now.Add(2*time.Minute), true) {
		t.Fatal("urgent rotation must bypass limit")
	}
	if !b.AllowNodeRotation(now.Add(31*time.Minute), false) {
		t.Fatal("rotation must be allowed after node window")
	}
	_ = h
}

func TestDegradeLocalization(t *testing.T) {
	// Три независимые медленные цели на одном узле при здоровой альтернативе.
	h := newHarness()
	targets := []Key{
		testKey("a.example"), testKey("b.example"), testKey("c.example"),
	}
	for i := range targets {
		targets[i].NodeID = "node-1"
		targets[i].Path = "vpn-a"
		h.cl.SetClass(targets[i], ClassBulk)
	}
	alt := testKey("alt.example")
	alt.NodeID = "node-2"
	alt.Path = "vpn-b"
	h.cl.SetClass(alt, ClassBulk)

	all := append([]Key{alt}, targets...)
	h.feedBaseline(all...)
	if loc := h.cl.Localize(h.clk.t); loc.Result != LocalHealthy {
		t.Fatalf("healthy localization = %+v", loc)
	}

	for i := 0; i < 3; i++ {
		feeds := []feed{{key: alt, dir: DirDownload, bps: healthyBps, demand: true}}
		for _, k := range targets {
			feeds = append(feeds, feed{key: k, dir: DirDownload, bps: 1024, demand: true})
		}
		h.step(feeds...)
	}
	loc := h.cl.Localize(h.clk.t)
	if loc.Result != LocalNodeProblem {
		t.Fatalf("localization = %+v, want node_problem", loc)
	}
	if loc.NodeID != "node-1" || !loc.RotationAllowed {
		t.Fatalf("node localization = %+v", loc)
	}
	if loc.Confidence < 0.5 {
		t.Fatalf("confidence = %v", loc.Confidence)
	}
}

func TestDegradeLocalizationSingleTarget(t *testing.T) {
	h := newHarness()
	slow := testKey("slow.example")
	slow.NodeID = "node-1"
	slow.Path = "vpn-a"
	alt := testKey("alt.example")
	alt.NodeID = "node-2"
	alt.Path = "vpn-b"
	h.cl.SetClass(slow, ClassBulk)
	h.cl.SetClass(alt, ClassBulk)
	h.feedBaseline(slow, alt)
	for i := 0; i < 3; i++ {
		h.step(
			feed{key: slow, dir: DirDownload, bps: 1024, demand: true},
			feed{key: alt, dir: DirDownload, bps: healthyBps, demand: true},
		)
	}
	loc := h.cl.Localize(h.clk.t)
	if loc.Result != LocalSingleTarget {
		t.Fatalf("localization = %+v, want single_target", loc)
	}
	if loc.NodeID != "node-1" {
		t.Fatalf("single target node = %q", loc.NodeID)
	}
}

func TestDegradeLocalizationSharedNetwork(t *testing.T) {
	h := newHarness()
	direct := testKey("direct.example")
	direct.Path = "direct"
	direct.NodeID = ""
	vpn := testKey("vpn.example")
	vpn.Path = "vpn-a"
	vpn.NodeID = "node-1"
	h.cl.SetClass(direct, ClassBulk)
	h.cl.SetClass(vpn, ClassBulk)
	for i := 0; i < 3; i++ {
		h.step(
			feed{key: direct, dir: DirDownload, bps: 1024, demand: true},
			feed{key: vpn, dir: DirDownload, bps: 1024, demand: true},
		)
	}
	// холодный старт 1024 B/s без истории уже даёт degraded у обоих путей
	if h.cl.Snapshot(direct, DirDownload).State != StateDegraded ||
		h.cl.Snapshot(vpn, DirDownload).State != StateDegraded {
		t.Fatalf("paths not degraded: %+v / %+v",
			h.cl.Snapshot(direct, DirDownload), h.cl.Snapshot(vpn, DirDownload))
	}
	loc := h.cl.Localize(h.clk.t)
	if loc.Result != LocalSharedNetwork {
		t.Fatalf("localization = %+v, want shared_network_problem", loc)
	}
	if loc.RotationAllowed || h.cl.RotationAllowed(h.clk.t) {
		t.Fatal("shared network problem must forbid pointless rotation")
	}
	if !strings.Contains(loc.Reason, SpeedReductionReason) {
		t.Fatalf("reason must use neutral wording: %q", loc.Reason)
	}
	if strings.Contains(strings.ToLower(loc.Reason), "провайдер") {
		t.Fatalf("reason must not blame provider: %q", loc.Reason)
	}
}

func TestAlternativeSufficient(t *testing.T) {
	cases := []struct {
		name     string
		cur, alt float64
		class    TrafficClass
		want     bool
	}{
		{"1024 vs 1300 bulk insufficient", 1024, 1300, ClassBulk, false},
		{"25% and min level sufficient", 65536, 81920, ClassBulk, true},
		{"gain below 25% insufficient", 65536, 80000, ClassBulk, false},
		{"realtime min level met", 4096, 8192, ClassRealtime, true},
		{"realtime below min level", 4096, 5000, ClassRealtime, false},
		{"zero current", 0, 100000, ClassBulk, false},
		{"zero alt", 1000, 0, ClassBulk, false},
	}
	for _, tc := range cases {
		if got := AlternativeSufficient(tc.cur, tc.alt, tc.class); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestStateStrings(t *testing.T) {
	want := map[State]string{
		StateIdle: "idle", StateWarming: "warming", StateHealthy: "healthy",
		StateSuspect: "suspect", StateDegraded: "degraded", StateRecovering: "recovering",
		StateInsufficientData: "insufficient_data",
	}
	for st, s := range want {
		if st.String() != s {
			t.Errorf("State(%d).String() = %q, want %q", st, st.String(), s)
		}
	}
}

func TestDegradeInsufficientDataAndIdle(t *testing.T) {
	h := newHarness()
	key := testKey("nodemand.example")
	h.cl.SetClass(key, ClassBulk)
	// Данные есть, но спрос не подтверждён → insufficient_data, не деградация.
	evs := h.step(feed{key: key, dir: DirDownload, bps: 1024, demand: false})
	ins := eventsOf(evs, KindInsufficientData, DirDownload)
	if len(ins) != 1 {
		t.Fatalf("insufficient_data events = %d (%+v)", len(ins), evs)
	}
	if ins[0].Reason != "no_confirmed_demand" {
		t.Fatalf("reason = %q", ins[0].Reason)
	}
	if st := h.cl.Snapshot(key, DirDownload).State; st != StateInsufficientData {
		t.Fatalf("state = %s", st)
	}
	// Повторный Evaluate без новых данных не плодит событий.
	if again := h.cl.Evaluate(h.clk.t); len(again) != 0 {
		t.Fatalf("duplicate events: %+v", again)
	}
	// 30 секунд без активности → idle.
	h.tr.OnDemand(key, DirDownload, false)
	for i := 0; i < 6; i++ {
		h.step()
	}
	if st := h.cl.Snapshot(key, DirDownload).State; st != StateIdle {
		t.Fatalf("state after idle = %s", st)
	}
}
