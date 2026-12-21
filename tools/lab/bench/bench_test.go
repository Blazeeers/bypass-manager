//go:build lab

package main

import (
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

func TestPercentileAndReservoir(t *testing.T) {
	s := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := percentile(s, 0.5); got != 5.5 {
		t.Fatalf("p50 = %v, ожидалось 5.5", got)
	}
	if got := percentile(s, 0.99); got < 9.9 || got > 9.92 {
		t.Fatalf("p99 = %v, ожидалось ~9.91", got)
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Fatalf("пустая выборка: %v", got)
	}
	r := newReservoir(3, 42)
	for i := 0; i < 1000; i++ {
		r.add(float64(i))
	}
	sm := r.summary()
	if sm.N != 1000 || len(r.vals) != 3 {
		t.Fatalf("резервуар: N=%d len=%d, ожидалось 1000/3", sm.N, len(r.vals))
	}
	if sm.P99Ms < 0 || sm.P99Ms > 1000 {
		t.Fatalf("p99 вне диапазона: %v", sm.P99Ms)
	}
}

func TestQualityKey(t *testing.T) {
	k := qualityKey("127.0.0.1:5555", true, "direct")
	if k.Protocol != "udp" || k.Host != "127.0.0.1" || k.Port != 5555 || k.Path != "direct" || k.Family != "ipv4" {
		t.Fatalf("неожиданный ключ: %+v", k)
	}
	k2 := qualityKey("127.0.0.1:5555", false, "")
	if k2.Protocol != "tcp" || k2.Path != "direct" || k2 == k {
		t.Fatalf("tcp-ключ должен отличаться от udp: %+v", k2)
	}
}

func TestRotateOrder(t *testing.T) {
	base := []string{"A", "B", "C"}
	want := [][]string{{"A", "B", "C"}, {"B", "C", "A"}, {"C", "A", "B"}, {"A", "B", "C"}}
	for i, w := range want {
		got := rotate(base, i)
		if len(got) != 3 || got[0] != w[0] || got[1] != w[1] || got[2] != w[2] {
			t.Fatalf("rotate(%d) = %v, ожидалось %v", i, got, w)
		}
	}
}

// feedQuality воспроизводит такт аналитики C в ускоренном времени: на границе
// каждой секунды отдаёт накопленные байты (OnBytesOnce), признак спроса
// (OnDemand), Tick и Evaluate классификатора.
func feedQuality(t *testing.T, seconds int, class quality.TrafficClass, bytesPerSec func(s int) int64, demand func(s int) bool) ([]quality.Event, quality.StateSnapshot, *quality.Tracker, quality.Key) {
	t.Helper()
	base := time.Unix(1700000000, 0).UTC() // кратно 5 с — окна классификатора выровнены
	now := base
	tr := quality.NewTracker(func() time.Time { return now })
	cls := quality.NewClassifier(tr, quality.DefaultClassifierConfig())
	key := qualityKey("127.0.0.1:9000", false, "direct")
	cls.SetClass(key, class)
	var cum int64
	var events []quality.Event
	const flowID = 1
	for s := 0; s < seconds; s++ {
		now = base.Add(time.Duration(s) * time.Second)
		on := demand(s)
		tr.OnDemand(key, quality.DirDownload, on)
		if b := bytesPerSec(s); b > 0 {
			cum += b
			tr.OnBytesOnce(flowID, key, quality.DirDownload, cum, now)
		}
		now = base.Add(time.Duration(s+1) * time.Second)
		tr.Tick(now)
		events = append(events, cls.Evaluate(now)...)
	}
	return events, cls.Snapshot(key, quality.DirDownload), tr, key
}

func countKind(events []quality.Event, kind quality.EventKind) int {
	n := 0
	for _, ev := range events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

// Видео: порции 8 с по 512 КиБ/с и паузы 3 с без трафика. Пауза снимает
// спрос и не должна давать ни degraded, ни suspect.
func TestVideoPausesAreNotDegraded(t *testing.T) {
	const active, pause = 8, 3
	const cycle = active + pause
	events, snap, _, _ := feedQuality(t, 130, quality.ClassVideo,
		func(s int) int64 {
			if s%cycle < active {
				return 512 * 1024
			}
			return 0
		},
		func(s int) bool { return s%cycle < active },
	)
	if n := countKind(events, quality.KindDegraded); n != 0 {
		t.Fatalf("паузы дали degraded: %d, события: %+v", n, events)
	}
	if n := countKind(events, quality.KindSuspect); n != 0 {
		t.Fatalf("паузы дали suspect: %d, события: %+v", n, events)
	}
	if !snap.BaselineReady {
		t.Fatalf("база не сформировалась за 130 с: %+v", snap)
	}
	if snap.State != quality.StateHealthy {
		t.Fatalf("состояние %v, ожидалось healthy", snap.State)
	}
}

// Ограничение: 40 с на 8 МиБ/с, затем 1024 байт/с при подтверждённом спросе.
// Классификатор обязан сперва дать suspect, затем degraded.
func TestThrottleDegrades(t *testing.T) {
	events, snap, _, _ := feedQuality(t, 110, quality.ClassBulk,
		func(s int) int64 {
			if s < 40 {
				return 8 * 1024 * 1024
			}
			return 1024
		},
		func(s int) bool { return true },
	)
	if n := countKind(events, quality.KindSuspect); n == 0 {
		t.Fatalf("нет suspect: %+v", events)
	}
	var deg *quality.Event
	for i := range events {
		if events[i].Kind == quality.KindDegraded {
			deg = &events[i]
			break
		}
	}
	if deg == nil {
		t.Fatalf("нет degraded за 110 с: %+v", events)
	}
	if deg.Direction != quality.DirDownload {
		t.Fatalf("degraded по направлению %v", deg.Direction)
	}
	if deg.Evidence.WindowGoodput > 2048 {
		t.Fatalf("windowGoodput в деградации %v, ожидалось ~1024", deg.Evidence.WindowGoodput)
	}
	if deg.Evidence.Baseline < 7*1024*1024 || deg.Evidence.Baseline > 9*1024*1024 {
		t.Fatalf("база %v, ожидалось ~8 МиБ/с", deg.Evidence.Baseline)
	}
	if snap.State != quality.StateDegraded {
		t.Fatalf("состояние %v, ожидалось degraded", snap.State)
	}
}

// Ровная загрузка 8 МиБ/с на классе bulk не должна деградировать.
func TestBulkSteadyHealthy(t *testing.T) {
	events, snap, _, _ := feedQuality(t, 70, quality.ClassBulk,
		func(s int) int64 { return 8 * 1024 * 1024 },
		func(s int) bool { return true },
	)
	if n := countKind(events, quality.KindDegraded); n != 0 {
		t.Fatalf("ровный bulk дал degraded: %+v", events)
	}
	if !snap.BaselineReady || snap.State != quality.StateHealthy {
		t.Fatalf("ожидалось healthy с базой: %+v", snap)
	}
}

// Без подтверждённого спроса (короткие соединения) классификатор не
// деградирует и не пишет наблюдений при простое.
func TestIdleTrackerEmpty(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	tr := quality.NewTracker(nil)
	cls := quality.NewClassifier(tr, quality.DefaultClassifierConfig())
	for s := 0; s < 60; s++ {
		now := base.Add(time.Duration(s) * time.Second)
		tr.Tick(now)
		if ev := cls.Evaluate(now); len(ev) != 0 {
			t.Fatalf("на простое появились события: %+v", ev)
		}
	}
	if keys := tr.Keys(); len(keys) != 0 {
		t.Fatalf("на простое трекер создал ключи: %v", keys)
	}
}
