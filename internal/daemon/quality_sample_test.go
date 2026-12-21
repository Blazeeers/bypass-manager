package daemon

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// sampleFeed — управляемый источник Flows() для проверки посекундного
// сэмплирования: накопленные RX/TX меняет тест, часы идут вручную (без sleep).
type sampleFeed struct {
	mu    sync.Mutex
	flows []ConnectionInfo
}

func (f *sampleFeed) snapshot() []ConnectionInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ConnectionInfo(nil), f.flows...)
}

func (f *sampleFeed) update(id uint64, fn func(*ConnectionInfo)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.flows {
		if f.flows[i].FlowID == id {
			fn(&f.flows[i])
			return
		}
	}
}

// sumHistoryBytes — сумма полезных байт направления по завершённым
// секундам истории (после Tick на now+1).
func sumHistoryBytes(tr *quality.Tracker, key quality.Key, dir quality.Direction, now time.Time) int64 {
	var total int64
	for _, b := range tr.Buckets(key, now) {
		total += b.Bytes[dir]
	}
	return total
}

// TestQualityLiveSamplingDegradesContinuousFlow — непрерывный TCP-поток:
// 5 с по 8 МиБ/с, затем 20 с по 1024 Б/с; каждый такт — fake clock 1 с и
// снимок Flows(). Через 3 медленных окна классификатор даёт degraded,
// публикуется quality.degraded, Plan новых потоков уходит на proxy.
func TestQualityLiveSamplingDegradesContinuousFlow(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	feed := &sampleFeed{flows: []ConnectionInfo{
		{FlowID: 1, Epoch: a.Epoch(), Target: "live.example.com:443", Upstream: "direct"},
		// Поток чужого поколения не должен попадать в трекер.
		{FlowID: 2, Epoch: a.Epoch() + 1, Target: "stale.example.org:443", Upstream: "direct", RX: 1 << 40, TX: 1 << 40},
	}}
	a.Flows = feed.snapshot

	const (
		goodRate = 8 * 1024 * 1024
		slowRate = 1024
	)
	if p, allowed, _ := a.Plan("live.example.com:443", false); p != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) {
		t.Fatalf("до сэмплирования: primary=%q allowed=%v", p, allowed)
	}

	var tx int64
	for i := 0; i <= 20; i++ {
		tm := base.Add(time.Duration(i) * time.Second)
		clk.set(tm)
		if i < 5 {
			tx += goodRate
		} else {
			tx += slowRate
		}
		feed.update(1, func(f *ConnectionInfo) { f.TX = tx })
		a.evaluateQuality(tm)
	}

	evs := busEvents(sub)
	degraded := eventsOfType(evs, "quality.degraded")
	if len(degraded) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1 (всего событий %d)", len(degraded), len(evs))
	}
	if sw, _ := degraded[0]["slow_windows"].(int); sw != 3 {
		t.Fatalf("slow_windows = %v, хотим 3", degraded[0]["slow_windows"])
	}
	if eventString(t, degraded[0], "direction") != "download" || eventString(t, degraded[0], "path") != "direct" {
		t.Fatalf("событие деградации = %#v", degraded[0])
	}
	primary, allowed, reason := a.Plan("live.example.com:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != reasonQualityDegraded {
		t.Fatalf("после деградации: primary=%q allowed=%v reason=%q, хотим proxy [proxy] %s", primary, allowed, reason, reasonQualityDegraded)
	}

	// Ключ один: чужой epoch не засэмплирован, ключ совпал с qualityKey.
	snap := a.QualitySnapshot()
	if len(snap) != 1 {
		t.Fatalf("ключей = %d, хотим 1 (поток чужого epoch игнорируется): %+v", len(snap), snap)
	}
	if snap[0].Path != "direct" || snap[0].Protocol != "tcp" || snap[0].State != "degraded" {
		t.Fatalf("узел после деградации = %+v", snap[0])
	}

	// Все байты учтены ровно один раз и без переполнений/сбросов.
	key := directQualityKey(t, a, "live.example.com:443")
	tr := a.qualityTracker()
	tickAt := base.Add(21 * time.Second)
	tr.Tick(tickAt)
	if got := sumHistoryBytes(tr, key, quality.DirDownload, tickAt); got != tx {
		t.Fatalf("сумма download = %d, хотим %d", got, tx)
	}
	if ov := tr.Overflow(); ov != 0 {
		t.Fatalf("Overflow = %d, хотим 0", ov)
	}
}

// TestQualityLiveSamplingPauseNoDemandNoDegrade — после хорошего старта
// поток остаётся в Flows(), но прироста байт нет: спрос снимается, окон
// с подтверждённым спросом нет, деградации и переключения нет.
func TestQualityLiveSamplingPauseNoDemandNoDegrade(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	feed := &sampleFeed{flows: []ConnectionInfo{
		{FlowID: 5, Epoch: a.Epoch(), Target: "pause-live.example.com:443", Upstream: "direct"},
	}}
	a.Flows = feed.snapshot

	const goodRate = 8 * 1024 * 1024
	var tx int64
	for i := 0; i < 5; i++ {
		tm := base.Add(time.Duration(i) * time.Second)
		clk.set(tm)
		tx += goodRate
		feed.update(5, func(f *ConnectionInfo) { f.TX = tx })
		a.evaluateQuality(tm)
	}
	// 20 секунд без прироста: поток жив (тот же TX), RXRate/TXRate не растут.
	for i := 5; i < 25; i++ {
		tm := base.Add(time.Duration(i) * time.Second)
		clk.set(tm)
		a.evaluateQuality(tm)
	}

	if got := eventsOfType(busEvents(sub), "quality.degraded"); len(got) != 0 {
		t.Fatalf("пауза опубликовала quality.degraded: %v", got)
	}
	primary, allowed, reason := a.Plan("live.example.com:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) || reason == reasonQualityDegraded {
		t.Fatalf("после паузы: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", primary, allowed, reason)
	}
	// Ни одно окно после начала паузы не имеет подтверждённого спроса.
	key := directQualityKey(t, a, "pause-live.example.com:443")
	tr := a.qualityTracker()
	now := base.Add(25 * time.Second)
	firstPauseUnit := base.Add(5*time.Second).Unix() / 5
	for _, w := range tr.Windows(key, now) {
		if w.Unit < firstPauseUnit {
			continue
		}
		if w.DemandConfirmed[quality.DirDownload] || w.DemandSeconds[quality.DirDownload] != 0 {
			t.Fatalf("окно паузы %d с подтверждённым спросом: demandSec=%d confirmed=%v", w.Unit, w.DemandSeconds[quality.DirDownload], w.DemandConfirmed[quality.DirDownload])
		}
	}
	if got := a.classifier.Snapshot(key, quality.DirDownload).State; got == quality.StateDegraded {
		t.Fatalf("после паузы state = %v, хотим не degraded", got)
	}
}

// TestQualityLiveSamplingCloseNoDoubleCount — закрытие потока после
// посекундного сэмплирования добавляет только остаток дельты (OnBytesOnce по
// FlowID), повторное событие закрытия не дублирует байты; ключ из Flows и
// ObserveCloseFlow совпадает (канонизация хоста).
func TestQualityLiveSamplingCloseNoDoubleCount(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)

	feed := &sampleFeed{flows: []ConnectionInfo{
		{FlowID: 7, Epoch: a.Epoch(), Target: "close.example.com:443", Upstream: "direct"},
	}}
	a.Flows = feed.snapshot

	const goodRate = 8 * 1024 * 1024
	var tx int64
	for i := 0; i < 6; i++ {
		tm := base.Add(time.Duration(i) * time.Second)
		clk.set(tm)
		tx += goodRate
		feed.update(7, func(f *ConnectionInfo) { f.TX = tx })
		a.evaluateQuality(tm)
	}
	// Хвост байт пришёл между последним сэмплом и закрытием.
	const tail = int64(12345)
	final := tx + tail
	// Другой регистр хоста: ключ должен совпасть с ключом сэмплирования.
	a.ObserveCloseFlow(7, a.Epoch(), "CLOSE.example.com:443", "direct", false, 0, final)
	// Повторное событие закрытия того же потока не добавляет байты повторно.
	a.ObserveCloseFlow(7, a.Epoch(), "close.example.com:443", "direct", false, 0, final)

	key := directQualityKey(t, a, "close.example.com:443")
	tr := a.qualityTracker()
	tickAt := base.Add(6 * time.Second)
	tr.Tick(tickAt)
	if got := sumHistoryBytes(tr, key, quality.DirDownload, tickAt); got != final {
		t.Fatalf("сумма download = %d, хотим %d (без двойного счёта)", got, final)
	}
	if ov := tr.Overflow(); ov != 0 {
		t.Fatalf("Overflow = %d, хотим 0", ov)
	}
	if snap := a.QualitySnapshot(); len(snap) != 1 {
		t.Fatalf("ключей = %d, хотим 1 (ключ Flows и закрытия совпал): %+v", len(snap), snap)
	}
}
