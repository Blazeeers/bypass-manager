package quality

import (
	"math"
	"testing"
	"time"
)

func TestTrackerOnUDPObservationQuality(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	if tr.cfg != DefaultTrackerConfig() {
		t.Fatalf("NewTracker config = %+v, want defaults", tr.cfg)
	}
	if JitterAlpha != 1.0/16 || tr.cfg.Alpha != JitterAlpha || tr.cfg.MinPairs != 5 || tr.cfg.MinPackets != 30 || tr.cfg.Freshness != 120*time.Second {
		t.Fatalf("defaults changed: %+v", tr.cfg)
	}
	key := testKey("udp.example")
	tr.OnUDPObservation(key, UDPObservation{
		RTTMS: 42, JitterMS: 3.5, Loss: 0.1,
		Pairs: 5, Sent: 30, Received: 27, Reordered: 1, Duplicated: 2,
	})
	// Старые геттеры работают как раньше.
	if v, ok := tr.RTT(key); !ok || v != 42 {
		t.Fatalf("RTT = %v,%v", v, ok)
	}
	if v, ok := tr.Jitter(key); !ok || v != 3.5 {
		t.Fatalf("Jitter = %v,%v", v, ok)
	}
	if v, ok := tr.Loss(key); !ok || v != 0.1 {
		t.Fatalf("Loss = %v,%v", v, ok)
	}
	if tr.Duplicates(key) != 2 || tr.Reordered(key) != 1 {
		t.Fatalf("counters = dup %d reord %d", tr.Duplicates(key), tr.Reordered(key))
	}

	m, ok := tr.Quality(key, baseTime())
	if !ok {
		t.Fatal("Quality must be valid")
	}
	if !m.RTTMS.Valid || m.RTTMS.Value != 42 || !m.JitterMS.Valid || m.JitterMS.Value != 3.5 || !m.Loss.Valid || m.Loss.Value != 0.1 {
		t.Fatalf("Quality metrics = %+v", m)
	}
	if m.Goodput.Valid || m.OpenErrors.Valid {
		t.Fatalf("unexpected metrics: %+v", m)
	}

	// Свежесть 120 с: ровно 120 — ещё свежо, 121 — уже нет.
	clk.t = baseTime().Add(120 * time.Second)
	if m, ok := tr.Quality(key, clk.t); !ok || !m.RTTMS.Valid || !m.Loss.Valid {
		t.Fatalf("at 120s must be fresh: %+v ok=%v", m, ok)
	}
	clk.t = baseTime().Add(121 * time.Second)
	m, ok = tr.Quality(key, clk.t)
	if ok {
		t.Fatalf("at 121s must be invalid: %+v", m)
	}
	if m.RTTMS.Valid || m.JitterMS.Valid || m.Loss.Valid || m.Goodput.Valid {
		t.Fatalf("stale metrics must be invalid: %+v", m)
	}
	// Старые геттеры свежесть не применяют.
	if v, ok := tr.RTT(key); !ok || v != 42 {
		t.Fatalf("legacy RTT after freshness = %v,%v", v, ok)
	}

	// Новая серия обновляет метки времени и счётчики (снимок, не накопление).
	clk.t = baseTime().Add(150 * time.Second)
	tr.OnUDPObservation(key, UDPObservation{
		RTTMS: 40, JitterMS: 2, Loss: 4.0 / 30.0,
		Pairs: 26, Sent: 30, Received: 26, Reordered: 1, Duplicated: 2,
	})
	m, ok = tr.Quality(key, clk.t)
	if !ok || m.RTTMS.Value != 40 || math.Abs(m.Loss.Value-4.0/30.0) > 1e-12 {
		t.Fatalf("refreshed Quality = %+v ok=%v", m, ok)
	}
	// Повтор с нулевыми счётчиками перестановок/дублей обнуляет их.
	tr.OnUDPObservation(key, UDPObservation{Pairs: 5, Sent: 30, Received: 30, RTTMS: 39, JitterMS: 1.5, Loss: 0})
	if tr.Duplicates(key) != 0 || tr.Reordered(key) != 0 {
		t.Fatalf("snapshot counters not reset: dup %d reord %d", tr.Duplicates(key), tr.Reordered(key))
	}
	// Loss < 0 (не задан) выводится из Sent−Received.
	tr.OnUDPObservation(key, UDPObservation{Sent: 10, Received: 8, Loss: -1})
	if v, ok := tr.Loss(key); !ok || math.Abs(v-0.2) > 1e-12 {
		t.Fatalf("derived loss = %v,%v", v, ok)
	}
	// Невалидные значения не пишутся и не ломают прошлые измерения.
	tr.OnUDPObservation(key, UDPObservation{RTTMS: math.NaN(), JitterMS: math.Inf(1), Pairs: 10, Loss: 0.5, Sent: 30, Received: 15})
	if v, _ := tr.RTT(key); v != 39 {
		t.Fatalf("NaN RTT overwrote value: %v", v)
	}
	// Прошлые RTT/jitter сохранились, NaN их не перезаписал.
	if v, ok := tr.Quality(key, clk.t); !ok || !v.RTTMS.Valid || v.RTTMS.Value != 39 || v.JitterMS.Value != 1.5 {
		t.Fatalf("invalid RTT must not overwrite previous: %+v ok=%v", v, ok)
	}
}

func TestTrackerQualityMinimums(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("min.example")

	// Пар 4 < MinPairs 5: RTT/jitter недействительны, потери при Sent 30 — да.
	tr.OnUDPObservation(key, UDPObservation{RTTMS: 40, JitterMS: 2, Loss: 0.1, Pairs: 4, Sent: 30, Received: 27})
	m, ok := tr.Quality(key, clk.t)
	if !ok || m.RTTMS.Valid || m.JitterMS.Valid || !m.Loss.Valid || m.Loss.Value != 0.1 {
		t.Fatalf("pairs below min: %+v ok=%v", m, ok)
	}
	// Пар 5 достаточно; Sent 29 < 30: потери недействительны.
	tr.OnUDPObservation(key, UDPObservation{RTTMS: 40, JitterMS: 2, Loss: 0.1, Pairs: 5, Sent: 29, Received: 26})
	m, ok = tr.Quality(key, clk.t)
	if !ok || !m.RTTMS.Valid || !m.JitterMS.Valid || m.Loss.Valid {
		t.Fatalf("sent below min: %+v ok=%v", m, ok)
	}

	// Путь OnRTT: счётчик пар и свежесть.
	tr2 := NewTracker(clk.Now)
	k2 := testKey("rtt.example")
	for i := 0; i < 4; i++ {
		tr2.OnRTT(k2, 100+float64(i)*10)
	}
	if _, ok := tr2.Quality(k2, clk.t); ok {
		t.Fatal("4 pairs must be below MinPairs")
	}
	// Старые RTT/Jitter доступны и при 4 парах.
	if _, ok := tr2.RTT(k2); !ok {
		t.Fatal("legacy RTT must exist after 4 pairs")
	}
	tr2.OnRTT(k2, 140)
	m, ok = tr2.Quality(k2, clk.t)
	if !ok || !m.RTTMS.Valid || !m.JitterMS.Valid || m.Loss.Valid {
		t.Fatalf("5 pairs: %+v ok=%v", m, ok)
	}
	if m.RTTMS.Value != 140 {
		t.Fatalf("RTT = %v", m.RTTMS.Value)
	}
	// Пара спустя Freshness без новых пар → недействительно.
	clk.t = clk.t.Add(121 * time.Second)
	if m, ok := tr2.Quality(k2, clk.t); ok || m.RTTMS.Valid || m.JitterMS.Valid {
		t.Fatalf("stale RTT pairs must be invalid: %+v", m)
	}

	// OnLoss: минимум пакетов и свежесть.
	tr3 := NewTracker(clk.Now)
	k3 := testKey("loss.example")
	if _, ok := tr3.OnLoss(k3, 29, 29, 0, 0); !ok {
		t.Fatal("OnLoss must keep old contract")
	}
	if _, ok := tr3.Quality(k3, clk.t); ok {
		t.Fatal("29 packets must be below MinPackets")
	}
	if _, ok := tr3.OnLoss(k3, 30, 30, 0, 0); !ok {
		t.Fatal("OnLoss 30 failed")
	}
	if m, ok := tr3.Quality(k3, clk.t); !ok || !m.Loss.Valid || m.Loss.Value != 0 {
		t.Fatalf("30 packets: %+v ok=%v", m, ok)
	}
	if _, ok := tr3.Loss(k3); !ok {
		t.Fatal("legacy Loss must exist")
	}
}

func TestTrackerWithConfigAndGoodputFreshness(t *testing.T) {
	clk := &fakeClock{t: baseTime()}
	cfg := TrackerConfig{Alpha: 0.5, MinPairs: 2, MinPackets: 3, Freshness: 10 * time.Second}
	tr := NewTrackerWithConfig(clk.Now, cfg)
	key := testKey("custom.example")

	// Alpha 0.5: 100,120 → 20; 100 → d=20 → 20; 160 → d=60 → 20+0.5·40 = 40.
	for _, rtt := range []float64{100, 120, 100} {
		tr.OnRTT(key, rtt)
	}
	if v, ok := tr.Jitter(key); !ok || math.Abs(v-20) > 1e-12 {
		t.Fatalf("jitter after 3 = %v,%v", v, ok)
	}
	tr.OnRTT(key, 160)
	if v, ok := tr.Jitter(key); !ok || math.Abs(v-40) > 1e-12 {
		t.Fatalf("jitter after 4 = %v,%v", v, ok)
	}
	// MinPairs=2, Freshness=10s.
	if m, ok := tr.Quality(key, clk.t.Add(10*time.Second)); !ok || !m.RTTMS.Valid || m.RTTMS.Value != 160 {
		t.Fatalf("custom quality at 10s: %+v ok=%v", m, ok)
	}
	if m, ok := tr.Quality(key, clk.t.Add(11*time.Second)); ok || m.RTTMS.Valid {
		t.Fatalf("custom quality stale: %+v ok=%v", m, ok)
	}
	// MinPackets=3.
	newKey := testKey("custom-loss.example")
	tr.OnLoss(newKey, 3, 2, 0, 0)
	if m, ok := tr.Quality(newKey, clk.t); !ok || !m.Loss.Valid || math.Abs(m.Loss.Value-1.0/3.0) > 1e-12 {
		t.Fatalf("custom min packets: %+v ok=%v", m, ok)
	}

	// Нулевой конфиг → значения по умолчанию.
	zero := NewTrackerWithConfig(nil, TrackerConfig{})
	if zero.cfg != DefaultTrackerConfig() {
		t.Fatalf("zero config = %+v", zero.cfg)
	}

	// Goodput через Quality: окно равно Freshness, без байт — недействителен.
	gk := testKey("goodput.example")
	tr.OnBytes(gk, DirDownload, 4096, baseTime())
	m, ok := tr.Quality(gk, baseTime())
	if !ok || !m.Goodput.Valid || m.Goodput.Value != 4096 {
		t.Fatalf("goodput quality = %+v ok=%v", m, ok)
	}
	if m2, _ := tr.Quality(gk, baseTime().Add(11*time.Second)); m2.Goodput.Valid {
		t.Fatalf("goodput must be stale after Freshness: %+v", m2)
	}
}
