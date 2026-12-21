//go:build lab

package main

import (
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// qualityKey — ключ наблюдения quality.Tracker для потока стенда.
func qualityKey(target string, udp bool, upstream string) quality.Key {
	host, portStr, err := net.SplitHostPort(target)
	port := 0
	if err == nil {
		port, _ = strconv.Atoi(portStr)
	} else {
		host = target
	}
	proto := "tcp"
	if udp {
		proto = "udp"
	}
	if upstream == "" {
		upstream = "direct"
	}
	return quality.Key{
		NetworkID:          "loopback",
		PolicyRevision:     "lab-1",
		RuleScope:          "lab",
		Protocol:           proto,
		Family:             "ipv4",
		Host:               host,
		Port:               port,
		Path:               upstream,
		NodeID:             "lab",
		StrategyGeneration: 1,
	}
}

func keyLabel(k quality.Key) string {
	return fmt.Sprintf("%s/%s:%d/%s", k.Protocol, k.Host, k.Port, k.Path)
}

// EventRec — переход классификатора в удобном для отчёта виде.
type EventRec struct {
	AtMs             int64   `json:"atMs"`
	Kind             string  `json:"kind"`
	Reason           string  `json:"reason"`
	Direction        string  `json:"direction"`
	State            string  `json:"state"`
	Key              string  `json:"key"`
	WindowGoodputBps float64 `json:"windowGoodputBps"`
	BaselineBps      float64 `json:"baselineBps"`
	Drop             float64 `json:"drop"`
	SlowWindows      int     `json:"slowWindows"`
	DemandConfirmed  bool    `json:"demandConfirmed"`
}

// AnalyticsStats — итог пассивной аналитики варианта C за измерение.
type AnalyticsStats struct {
	Ticks            int64              `json:"ticks"`
	Events           map[string]int     `json:"events"`
	ClassifierEvents int                `json:"classifierEvents"`
	EventList        []EventRec         `json:"eventList,omitempty"`
	Keys             int                `json:"keys"`
	TrackerOverflow  uint64             `json:"trackerOverflow"`
	Probes           int64              `json:"probes"`
	CacheWrites      int64              `json:"cacheWrites"`
	OnDemandToggles  int64              `json:"onDemandToggles"`
	FlowSnapshots    int64              `json:"flowSnapshots"`
	BytesUp          int64              `json:"bytesUp"`
	BytesDown        int64              `json:"bytesDown"`
	EvConnectOK      int64              `json:"evConnectOk"`
	EvConnectError   int64              `json:"evConnectError"`
	EvFirstReply     int64              `json:"evFirstReply"`
	EvFlowClose      int64              `json:"evFlowClose"`
	EvFlowOpen       int64              `json:"evFlowOpen"`
	GoodputBps       map[string]float64 `json:"goodputBps,omitempty"`
	States           map[string]string  `json:"states,omitempty"`
}

// analytics — пассивная аналитика C: события flowproxy + снимки Flows() по
// таймеру → quality.Tracker.OnBytesOnce/OnDemand/Tick → Classifier.Evaluate.
// Активных проб и кеша здесь нет по построению (счётчики probes/cacheWrites = 0).
type analytics struct {
	srv            *flowproxy.Server
	scenario       string
	class          quality.TrafficClass
	demandTracking bool
	pauseThreshold time.Duration
	tickInterval   time.Duration

	tr  atomic.Pointer[quality.Tracker]
	cls atomic.Pointer[quality.Classifier]

	enabled atomic.Bool
	evStart atomic.Int64 // unixnano начала измерения

	stop     chan struct{}
	stopOnce sync.Once
	tickerWg sync.WaitGroup

	ticks                 atomic.Int64
	snapshots             atomic.Int64
	evConnectOK           atomic.Int64
	evConnectError        atomic.Int64
	evFirstReply          atomic.Int64
	evFlowClose           atomic.Int64
	evFlowOpen            atomic.Int64
	bytesUp               atomic.Int64
	bytesDown             atomic.Int64
	demandToggles         atomic.Int64
	probes                atomic.Int64
	cacheWrites           atomic.Int64
	classifierEventsTotal atomic.Int64

	clsMu    sync.Mutex
	classed  map[quality.Key]bool
	eventsMu sync.Mutex
	events   []quality.Event

	// Принадлежит только горутине ticker.
	demandOn map[quality.Key]bool
}

func newAnalytics(srv *flowproxy.Server, scenario string) *analytics {
	a := &analytics{
		srv:            srv,
		scenario:       scenario,
		class:          quality.TrafficClass(stateClass(scenario)),
		demandTracking: scenario == "video" || scenario == "bulk" || scenario == "throttle",
		pauseThreshold: 750 * time.Millisecond,
		tickInterval:   250 * time.Millisecond,
		stop:           make(chan struct{}),
		classed:        map[quality.Key]bool{},
		demandOn:       map[quality.Key]bool{},
	}
	return a
}

func (a *analytics) startTicker() {
	a.tickerWg.Add(1)
	go func() {
		defer a.tickerWg.Done()
		t := time.NewTicker(a.tickInterval)
		defer t.Stop()
		for {
			select {
			case <-a.stop:
				return
			case now := <-t.C:
				a.tick(now)
			}
		}
	}()
}

func (a *analytics) stopTicker() {
	a.stopOnce.Do(func() { close(a.stop) })
	a.tickerWg.Wait()
}

// reset очищает наблюдения (после прогрева или Stop/Start) и включает учёт.
func (a *analytics) reset() {
	a.enabled.Store(false)
	tr := quality.NewTracker(nil)
	cls := quality.NewClassifier(tr, quality.DefaultClassifierConfig())
	a.tr.Store(tr)
	a.cls.Store(cls)
	a.ticks.Store(0)
	a.snapshots.Store(0)
	a.evConnectOK.Store(0)
	a.evConnectError.Store(0)
	a.evFirstReply.Store(0)
	a.evFlowClose.Store(0)
	a.evFlowOpen.Store(0)
	a.bytesUp.Store(0)
	a.bytesDown.Store(0)
	a.demandToggles.Store(0)
	a.classifierEventsTotal.Store(0)
	a.probes.Store(0)
	a.cacheWrites.Store(0)
	a.clsMu.Lock()
	a.classed = map[quality.Key]bool{}
	a.clsMu.Unlock()
	a.eventsMu.Lock()
	a.events = nil
	a.eventsMu.Unlock()
	a.demandOn = map[quality.Key]bool{}
	a.evStart.Store(time.Now().UnixNano())
	a.enabled.Store(true)
}

func (a *analytics) ensureClass(cls *quality.Classifier, k quality.Key) {
	a.clsMu.Lock()
	if !a.classed[k] {
		cls.SetClass(k, a.class)
		a.classed[k] = true
	}
	a.clsMu.Unlock()
}

// onEvent — обработчик flowproxy.ServerOptions.OnEvent (вызывается из горутин сервера).
func (a *analytics) onEvent(ev flowproxy.Event) {
	if a == nil || !a.enabled.Load() {
		return
	}
	tr, cls := a.tr.Load(), a.cls.Load()
	if tr == nil || cls == nil {
		return
	}
	now := time.Now()
	switch ev.Type {
	case flowproxy.EventConnectOK:
		a.evConnectOK.Add(1)
		if ev.Target != "" {
			k := qualityKey(ev.Target, ev.UDP, ev.Upstream)
			a.ensureClass(cls, k)
			tr.OnOpenOK(k)
		}
	case flowproxy.EventConnectError:
		a.evConnectError.Add(1)
		if ev.Target != "" {
			k := qualityKey(ev.Target, ev.UDP, ev.Upstream)
			a.ensureClass(cls, k)
			tr.OnOpenError(k)
		}
	case flowproxy.EventFirstReply:
		a.evFirstReply.Add(1)
		a.accountBytes(tr, cls, ev, now)
	case flowproxy.EventFlowClose:
		a.evFlowClose.Add(1)
		a.accountBytes(tr, cls, ev, now)
	case flowproxy.EventFlowOpen:
		a.evFlowOpen.Add(1)
	}
}

func (a *analytics) accountBytes(tr *quality.Tracker, cls *quality.Classifier, ev flowproxy.Event, now time.Time) {
	if ev.FlowID == 0 || ev.Target == "" {
		return
	}
	k := qualityKey(ev.Target, ev.UDP, ev.Upstream)
	a.ensureClass(cls, k)
	if ev.RX > 0 {
		if n := tr.OnBytesOnce(ev.FlowID, k, quality.DirUpload, ev.RX, now); n > 0 {
			a.bytesUp.Add(n)
		}
	}
	if ev.TX > 0 {
		if n := tr.OnBytesOnce(ev.FlowID, k, quality.DirDownload, ev.TX, now); n > 0 {
			a.bytesDown.Add(n)
		}
	}
}

// tick — такт аналитики: снимок активных потоков, учёт накопленных байт,
// пассивный признак спроса (видео/загрузка/лимит), Tick и Evaluate.
func (a *analytics) tick(now time.Time) {
	if !a.enabled.Load() {
		return
	}
	tr, cls := a.tr.Load(), a.cls.Load()
	if tr == nil || cls == nil {
		return
	}
	a.ticks.Add(1)
	flows := a.srv.Flows()
	a.snapshots.Add(1)

	if a.demandTracking {
		active := make(map[quality.Key]bool, 4)
		for _, fi := range flows {
			if fi.RX <= 0 && fi.TX <= 0 {
				continue
			}
			last := fi.LastActivity
			if last == 0 {
				continue
			}
			// Пауза получателя/плеера: тишина дольше порога снимает спрос.
			if now.Sub(time.Unix(0, last)) <= a.pauseThreshold {
				active[qualityKey(fi.Target, fi.UDP, fi.Upstream)] = true
			}
		}
		for k := range active {
			if !a.demandOn[k] {
				a.demandOn[k] = true
				a.ensureClass(cls, k)
				tr.OnDemand(k, quality.DirDownload, true)
				tr.OnDemand(k, quality.DirUpload, true)
				a.demandToggles.Add(1)
			}
		}
		for k := range a.demandOn {
			if !active[k] {
				delete(a.demandOn, k)
				tr.OnDemand(k, quality.DirDownload, false)
				tr.OnDemand(k, quality.DirUpload, false)
				a.demandToggles.Add(1)
			}
		}
	}

	for _, fi := range flows {
		k := qualityKey(fi.Target, fi.UDP, fi.Upstream)
		a.ensureClass(cls, k)
		if fi.RX > 0 {
			if n := tr.OnBytesOnce(fi.FlowID, k, quality.DirUpload, fi.RX, now); n > 0 {
				a.bytesUp.Add(n)
			}
		}
		if fi.TX > 0 {
			if n := tr.OnBytesOnce(fi.FlowID, k, quality.DirDownload, fi.TX, now); n > 0 {
				a.bytesDown.Add(n)
			}
		}
	}

	tr.Tick(now)
	for _, ev := range a.cls.Load().Evaluate(now) {
		a.classifierEventsTotal.Add(1)
		a.eventsMu.Lock()
		if len(a.events) < 2048 {
			a.events = append(a.events, ev)
		}
		a.eventsMu.Unlock()
	}
}

// summary собирает итог аналитики на момент now (goodputWindow — окно Goodput).
func (a *analytics) summary(now time.Time, goodputWindow time.Duration) *AnalyticsStats {
	tr, cls := a.tr.Load(), a.cls.Load()
	out := &AnalyticsStats{
		Ticks:           a.ticks.Load(),
		Events:          map[string]int{},
		Probes:          a.probes.Load(),
		CacheWrites:     a.cacheWrites.Load(),
		OnDemandToggles: a.demandToggles.Load(),
		FlowSnapshots:   a.snapshots.Load(),
		BytesUp:         a.bytesUp.Load(),
		BytesDown:       a.bytesDown.Load(),
		EvConnectOK:     a.evConnectOK.Load(),
		EvConnectError:  a.evConnectError.Load(),
		EvFirstReply:    a.evFirstReply.Load(),
		EvFlowClose:     a.evFlowClose.Load(),
		EvFlowOpen:      a.evFlowOpen.Load(),
		GoodputBps:      map[string]float64{},
		States:          map[string]string{},
	}
	if tr == nil || cls == nil {
		return out
	}
	out.TrackerOverflow = tr.Overflow()
	keys := tr.Keys()
	out.Keys = len(keys)
	evStart := a.evStart.Load()
	a.eventsMu.Lock()
	for _, ev := range a.events {
		out.Events[string(ev.Kind)]++
		out.EventList = append(out.EventList, EventRec{
			AtMs:             (ev.Time.UnixNano() - evStart) / int64(time.Millisecond),
			Kind:             string(ev.Kind),
			Reason:           ev.Reason,
			Direction:        ev.Direction.String(),
			State:            ev.State.String(),
			Key:              keyLabel(ev.Key),
			WindowGoodputBps: ev.Evidence.WindowGoodput,
			BaselineBps:      ev.Evidence.Baseline,
			Drop:             ev.Evidence.Drop,
			SlowWindows:      ev.Evidence.SlowWindows,
			DemandConfirmed:  ev.Evidence.DemandConfirmed,
		})
	}
	out.ClassifierEvents = len(out.EventList)
	a.eventsMu.Unlock()
	for _, k := range keys {
		for _, dir := range []quality.Direction{quality.DirDownload, quality.DirUpload} {
			name := dir.String() + "/" + keyLabel(k)
			if gp, ok := tr.Goodput(k, dir, goodputWindow, now); ok {
				out.GoodputBps[name] = gp
			}
			out.States[name] = cls.Snapshot(k, dir).State.String()
		}
	}
	return out
}
