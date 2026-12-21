package quality

import (
	"math"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func baseTime() time.Time {
	return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
}

func testKey(host string) Key {
	return Key{
		NetworkID: "net-home", PolicyRevision: "rev-1", RuleScope: "browser",
		Protocol: "tcp", Family: "ipv4", Host: host, Port: 443,
		Path: "vpn-a", NodeID: "node-1", StrategyGeneration: 1,
	}
}

func approx(t *testing.T, name string, got, want, eps float64) {
	t.Helper()
	if math.Abs(got-want) > eps {
		t.Fatalf("%s = %v, want %v (±%v)", name, got, want, eps)
	}
}

func TestPenaltyForExactTable(t *testing.T) {
	cases := []struct {
		class TrafficClass
		want  Penalty
	}{
		{ClassRealtime, Penalty{35, 25, 30, 0, 10}},
		{ClassVoice, Penalty{20, 35, 35, 0, 10}},
		{ClassVideo, Penalty{5, 10, 10, 60, 15}},
		{ClassBulk, Penalty{5, 0, 5, 75, 15}},
		{ClassGeneral, Penalty{30, 10, 10, 30, 20}},
	}
	for _, tc := range cases {
		if got := PenaltyFor(tc.class); got != tc.want {
			t.Errorf("PenaltyFor(%q) = %+v, want %+v", tc.class, got, tc.want)
		}
	}
	if got := PenaltyFor("unknown"); got != PenaltyFor(ClassGeneral) {
		t.Errorf("unknown class must fall back to general, got %+v", got)
	}
	if ScaleRTTMS != 300 || ScaleJitterMS != 80 || ScaleLoss != 0.05 || ScaleOpenErrors != 0.20 {
		t.Errorf("scales changed: %v %v %v %v", ScaleRTTMS, ScaleJitterMS, ScaleLoss, ScaleOpenErrors)
	}
}

func TestDirectionString(t *testing.T) {
	if DirDownload.String() != "download" || DirUpload.String() != "upload" || Direction(9).String() != "unknown" {
		t.Fatal("bad direction strings")
	}
}

func TestTrackerOnBytesGoodputCoverage(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("cdn.example")
	for s := 0; s < 10; s++ {
		now := baseTime().Add(time.Duration(s) * time.Second)
		if got := tr.OnBytes(key, DirDownload, 1000, now); got != 1000 {
			t.Fatalf("accepted = %d, want 1000", got)
		}
	}
	now := baseTime().Add(9 * time.Second)
	gp, ok := tr.Goodput(key, DirDownload, 10*time.Second, now)
	if !ok {
		t.Fatal("goodput must be measured")
	}
	approx(t, "goodput", gp, 1000, 1e-6)
	// upload не измерялся — это null, а не 0 B/s
	if _, ok := tr.Goodput(key, DirUpload, 10*time.Second, now); ok {
		t.Fatal("unmeasured upload must not report 0 B/s as measured")
	}
	cov, ok := tr.Coverage(key, now)
	if !ok || cov != 10 {
		t.Fatalf("coverage = %d,%v want 10,true", cov, ok)
	}
	if _, ok := tr.Coverage(testKey("never.example"), now); ok {
		t.Fatal("inactive key must have no coverage")
	}
	if _, ok := tr.Goodput(testKey("never.example"), DirDownload, time.Second, now); ok {
		t.Fatal("inactive key must have no goodput")
	}
}

func TestTrackerZeroIntervalSkippedTickAndStall(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("game.example")
	tr.OnDemand(key, DirDownload, true) // t=0, спрос подтверждён
	if got := tr.OnBytes(key, DirDownload, 5000, baseTime()); got != 5000 {
		t.Fatalf("first = %d", got)
	}
	// нулевой интервал: два вызова в одну секунду накапливаются
	if got := tr.OnBytes(key, DirDownload, 1000, baseTime()); got != 1000 {
		t.Fatalf("same-second = %d", got)
	}
	// пропуск тактов: до t=5 с нет вызовов OnBytes, но спрос удерживается —
	// секунды 1..4 зависли и НЕ исключаются из знаменателя.
	clk.t = baseTime().Add(5 * time.Second)
	tr.Tick(clk.t)
	cov, ok := tr.Coverage(key, clk.t)
	if !ok || cov != 6 {
		t.Fatalf("coverage = %d,%v want 6,true", cov, ok)
	}
	// Завершённые секунды 0..4: 6000 байт / 5 с (секунды 1..4 — зависшие при
	// спросе, они входят в знаменатель); секунда 5 только началась.
	gp, ok := tr.Goodput(key, DirDownload, 6*time.Second, clk.t)
	if !ok {
		t.Fatal("goodput must be ok")
	}
	approx(t, "goodput with stalled seconds", gp, 6000.0/5.0, 1e-6)
	// окно 5 с [0,5): устойчивая скорость хвоста = 0 (секунды 1..4 без байт)
	tr.Tick(baseTime().Add(5 * time.Second))
	wins := tr.Windows(key, baseTime().Add(5*time.Second))
	if len(wins) != 1 {
		t.Fatalf("windows = %d, want 1: %+v", len(wins), wins)
	}
	w := wins[0]
	if !w.Valid || !w.DemandConfirmed[DirDownload] || w.Sustained[DirDownload] != 0 {
		t.Fatalf("stalled window = %+v", w)
	}
}

func TestTrackerOnBytesOnceDoublePass(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("relay.example")
	t0 := baseTime()
	if got := tr.OnBytesOnce(7, key, DirDownload, 1000, t0); got != 1000 {
		t.Fatalf("first pass = %d, want 1000", got)
	}
	// второй проход через локальный relay с тем же значением — не считается
	if got := tr.OnBytesOnce(7, key, DirDownload, 1000, t0); got != 0 {
		t.Fatalf("second pass = %d, want 0", got)
	}
	if got := tr.OnBytesOnce(7, key, DirDownload, 2500, t0); got != 1500 {
		t.Fatalf("growth = %d, want 1500", got)
	}
	// сброс счётчика потока назад: новая база, Overflow++, учтена заново
	if got := tr.OnBytesOnce(7, key, DirDownload, 1500, t0); got != 1500 {
		t.Fatalf("counter reset = %d, want 1500", got)
	}
	if tr.Overflow() != 1 {
		t.Fatalf("overflow = %d, want 1", tr.Overflow())
	}
	gp, _ := tr.Goodput(key, DirDownload, time.Second, t0)
	approx(t, "goodput once", gp, 4000, 1e-6)
	// другой поток учитывается отдельно
	if got := tr.OnBytesOnce(8, key, DirDownload, 500, t0); got != 500 {
		t.Fatalf("other flow = %d", got)
	}
}

func TestTrackerOverflowNegativeAndClear(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("ovf.example")
	t0 := baseTime()
	if got := tr.OnBytes(key, DirDownload, -10, t0); got != 0 {
		t.Fatalf("negative accepted: %d", got)
	}
	if tr.Overflow() != 1 {
		t.Fatalf("overflow = %d, want 1", tr.Overflow())
	}
	if got := tr.OnBytes(key, DirDownload, math.MaxInt64, t0); got != math.MaxInt64 {
		t.Fatalf("max accepted: %d", got)
	}
	if got := tr.OnBytes(key, DirDownload, 1, t0); got != 0 {
		t.Fatalf("overflow accepted: %d", got)
	}
	if tr.Overflow() != 2 {
		t.Fatalf("overflow = %d, want 2", tr.Overflow())
	}
	if got := tr.OnBytes(key, DirDownload, 0, t0); got != 0 {
		t.Fatalf("zero accepted: %d", got)
	}
	// время назад игнорируется
	if got := tr.OnBytes(key, DirDownload, 5, baseTime().Add(-time.Second)); got != 0 {
		t.Fatalf("backward time accepted: %d", got)
	}

	tr.Clear(key)
	if _, ok := tr.Coverage(key, t0); ok {
		t.Fatal("coverage after Clear must be null")
	}
	if _, ok := tr.Goodput(key, DirDownload, time.Second, t0); ok {
		t.Fatal("goodput after Clear must be null")
	}
	tr.OnBytes(key, DirDownload, 100, t0)
	tr.ClearAll()
	if _, ok := tr.Goodput(key, DirDownload, time.Second, t0); ok {
		t.Fatal("goodput after ClearAll must be null")
	}
	if tr.Overflow() != 0 {
		t.Fatalf("overflow after ClearAll = %d", tr.Overflow())
	}
}

func TestTrackerJitterEWMA(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("jitter.example")
	seq := []float64{100, 120, 100, 160}
	wantJitter := []float64{0, 20, 20, 22.5} // alpha 1/16: 20 + (60-20)/16 = 22.5
	for i, rtt := range seq {
		clk.t = baseTime().Add(time.Duration(i) * time.Second)
		tr.OnRTT(key, rtt)
		got, ok := tr.Jitter(key)
		if i == 0 {
			if ok {
				t.Fatal("jitter must be absent after a single RTT")
			}
			continue
		}
		if !ok {
			t.Fatalf("step %d: jitter missing", i)
		}
		approx(t, "jitter", got, wantJitter[i], 1e-9)
	}
	rtt, ok := tr.RTT(key)
	if !ok || rtt != 160 {
		t.Fatalf("rtt = %v,%v", rtt, ok)
	}
	// нечисловые и неположительные RTT отбрасываются
	bad := tr.Overflow()
	tr.OnRTT(key, 0)
	tr.OnRTT(key, -5)
	tr.OnRTT(key, math.NaN())
	tr.OnRTT(key, math.Inf(1))
	if tr.Overflow() != bad+4 {
		t.Fatalf("bad RTT not counted: %d -> %d", bad, tr.Overflow())
	}
	if rtt2, _ := tr.RTT(key); rtt2 != 160 {
		t.Fatalf("bad RTT changed value: %v", rtt2)
	}
}

func TestTrackerLossClampReorderDuplicates(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("loss.example")
	cases := []struct {
		name                        string
		sent, acked, reordered, dup int64
		want                        float64
		ok                          bool
	}{
		{"reordered not loss", 100, 95, 3, 0, 0.02, true},
		{"reordered clamps to zero", 100, 97, 5, 0, 0, true},
		{"plain loss", 100, 80, 0, 0, 0.20, true},
		{"duplicates are not loss", 100, 90, 0, 10, 0.10, true},
		{"clamp above one", 10, 0, 0, 0, 1.0, true},
		{"acked beyond sent clamps to zero", 100, 120, 0, 0, 0, true},
		{"zero sent is no measurement", 0, 0, 0, 0, 0, false},
		{"negative acked rejected", 100, -1, 0, 0, 0, false},
	}
	for _, tc := range cases {
		got, ok := tr.OnLoss(key, tc.sent, tc.acked, tc.reordered, tc.dup)
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v want %v", tc.name, ok, tc.ok)
		}
		if tc.ok {
			approx(t, tc.name, got, tc.want, 1e-12)
			if got < 0 || got > 1 {
				t.Fatalf("%s: loss out of [0,1]: %v", tc.name, got)
			}
		}
	}
}

func TestTrackerOpenErrorRate(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("open.example")
	if _, ok := tr.OpenErrorRate(key, baseTime()); ok {
		t.Fatal("no opens must be null, not 0%")
	}
	tr.OnOpenOK(key)
	tr.OnOpenOK(key)
	tr.OnOpenOK(key)
	tr.OnOpenError(key)
	rate, ok := tr.OpenErrorRate(key, baseTime())
	if !ok {
		t.Fatal("rate must be measured")
	}
	approx(t, "open error rate", rate, 0.25, 1e-9)
	// окно 30 с: через 31 с старые открытия не учитываются
	if _, ok := tr.OpenErrorRate(key, baseTime().Add(31*time.Second)); ok {
		t.Fatal("old opens must expire")
	}
}

func TestTrackerHistorySixWindowsBaseline(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("hist.example")
	clk.t = baseTime()
	tr.OnDemand(key, DirDownload, true)
	const bps = int64(8 * 1024 * 1024)
	for s := 0; s < 30; s++ {
		now := baseTime().Add(time.Duration(s) * time.Second)
		tr.OnBytes(key, DirDownload, bps, now)
	}
	end := baseTime().Add(30 * time.Second)
	wins := tr.Windows(key, end)
	if len(wins) != 6 {
		t.Fatalf("windows = %d, want 6", len(wins))
	}
	for i, w := range wins {
		if !w.Valid || !w.DemandConfirmed[DirDownload] {
			t.Fatalf("window %d invalid: %+v", i, w)
		}
		approx(t, "sustained", w.Sustained[DirDownload], float64(bps), 1e-6)
		if w.Bytes[DirDownload] != bps*5 {
			t.Fatalf("window %d bytes = %d", i, w.Bytes[DirDownload])
		}
		if w.Unit != baseTime().Unix()/5+int64(i) {
			t.Fatalf("window %d unit = %d", i, w.Unit)
		}
	}
	gp, ok := tr.Goodput(key, DirDownload, 30*time.Second, end)
	if !ok {
		t.Fatal("30s goodput missing")
	}
	approx(t, "30s goodput", gp, float64(bps), 1e-6)
	// история старше 5 минут не возвращается (спрос снят: иначе простой
	// при удерживаемом спросе — это зависшие интервалы)
	clk.t = end
	tr.OnDemand(key, DirDownload, false)
	if got := tr.Windows(key, end.Add(6*time.Minute)); len(got) != 0 {
		t.Fatalf("stale history returned: %d", len(got))
	}
}
