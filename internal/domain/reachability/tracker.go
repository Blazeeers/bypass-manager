package reachability

import "time"

// EventType — тип события назначения (план §3.1).
type EventType string

const (
	EventOpen          EventType = "open"
	EventConnectOK     EventType = "connect_ok"
	EventConnectError  EventType = "connect_error"
	EventFirstReply    EventType = "first_reply"
	EventTimeout       EventType = "timeout"
	EventReset         EventType = "reset"
	EventClose         EventType = "close"
	EventProbeResult   EventType = "probe_result"
	EventNetworkChange EventType = "network_changed"
	EventPolicyChange  EventType = "policy_changed"
)

// Event — событие назначения для машины переходов.
type Event struct {
	Type       EventType
	Path       Path
	Now        time.Time
	ErrorClass ErrorClass
	Quality    Quality
	RTTMS      float64
	// FlowID — идентификатор потока (для подсчёта независимых попыток: пара
	// Timeout и Close не считается двумя отказами).
	FlowID uint64
	// Generation — поколение исполнителя (устаревшие события отбрасываются).
	Generation int64
}

// TTL-константы переходов (план §3.2, §5.3).
const (
	failWindow       = 30 * time.Second  // окно двух сбоев разных потоков
	proxyFreshWindow = 60 * time.Second  // свежесть успеха proxy
	proxyHold        = 120 * time.Second // удержание proxy_ok
	directGapMin     = 10 * time.Second  // минимальный интервал двух прямых успехов
	directWindow     = 2 * time.Minute   // окно двух прямых успехов
)

// Record — состояние и доказательства одного назначения.
type Record struct {
	State         State
	Preferred     Path
	LastConfirmed Path
	Direct        PathEvidence
	Proxy         PathEvidence
	HoldUntil     time.Time

	// Вспомогательные метки для переходов.
	failFlows  map[uint64]time.Time // сбой -> время (разные потоки)
	directWins []time.Time          // успехи direct (интервалы)
	proxyWins  []time.Time          // успехи proxy
	lastFlow   uint64               // последний поток, давший сбой
	generation int64                // поколение записи
}

func newRecord(gen int64) *Record {
	return &Record{State: StateUnknown, generation: gen, failFlows: map[uint64]time.Time{}}
}

// Snapshot — снимок записи для Decide.
func (r *Record) Snapshot() Snapshot {
	return Snapshot{
		State: r.State, Preferred: r.Preferred, LastConfirmed: r.LastConfirmed,
		Direct: r.Direct, Proxy: r.Proxy, HoldUntil: r.HoldUntil,
	}
}

// Tracker — машина переходов состояний назначений. Хранит записи по ключам;
// события применяются детерминированно (время из события, не из часов ОС).
type Tracker struct {
	records    map[EndpointKey]*Record
	generation int64
}

// NewTracker создаёт трекер. generation — текущее поколение исполнителя
// (события старых поколений отбрасываются).
func NewTracker(generation int64) *Tracker {
	return &Tracker{records: map[EndpointKey]*Record{}, generation: generation}
}

// SetGeneration обновляет поколение (смена исполнителя): наблюдения старого
// поколения не переносятся.
func (t *Tracker) SetGeneration(gen int64) {
	t.generation = gen
}

// Record возвращает запись назначения (создаёт при необходимости).
func (t *Tracker) Record(key EndpointKey) *Record {
	r, ok := t.records[key]
	if !ok {
		r = newRecord(t.generation)
		t.records[key] = r
	}
	return r
}

// Apply применяет событие к записи назначения согласно таблице переходов.
// События устаревшего поколения отбрасываются. Возвращает новое состояние.
func (t *Tracker) Apply(key EndpointKey, ev Event) State {
	if ev.Generation != 0 && ev.Generation != t.generation {
		return t.Lookup(key).State // stale_generation: состояние не меняется
	}
	r := t.Record(key)
	switch ev.Type {
	case EventNetworkChange:
		// Смена сети: unknown для новых потоков.
		*r = *newRecord(t.generation)
		r.failFlows = map[uint64]time.Time{}
		r.directWins = nil
		r.proxyWins = nil
		return r.State
	case EventConnectOK:
		return r.State
	case EventFirstReply:
		return r.applySuccess(ev)
	case EventConnectError, EventTimeout, EventReset:
		return r.applyFailure(ev)
	case EventClose:
		// Close сам по себе не ухудшает рейтинг (штатное завершение).
		return r.State
	case EventOpen:
		return r.State
	case EventProbeResult:
		return r.applyProbe(ev)
	case EventPolicyChange:
		return r.State
	}
	return r.State
}

func (r *Record) applySuccess(ev Event) State {
	pe := r.evidenceFor(ev.Path)
	pe.RecordSuccess(ev.Now, ev.Quality, ev.RTTMS)
	if ev.Path == PathDirect {
		if r.State == StateProxyOK || r.State == StateRecovering {
			if ev.Now.Before(r.HoldUntil) {
				return r.State
			}
			r.directWins = trimWindow(r.directWins, ev.Now, directWindow)
			if len(r.directWins) == 0 || ev.Now.Sub(r.directWins[0]) >= directGapMin {
				r.directWins = append(r.directWins, ev.Now)
			}
			if len(r.directWins) < 2 || ev.Now.Sub(r.directWins[0]) < directGapMin {
				r.State = StateRecovering
				return r.State
			}
		}
		r.directWins = nil
		r.failFlows = map[uint64]time.Time{}
		r.State = StateDirectOK
		r.HoldUntil = time.Time{}
	} else if len(trimFailFlows(r.failFlows, ev.Now, failWindow)) >= 2 && r.State != StateProxyOK {
		r.State = StateProxyOK
		r.HoldUntil = ev.Now.Add(proxyHold)
		r.directWins = nil
	}
	r.LastConfirmed = ev.Path
	r.Preferred = ev.Path
	if ev.Path == PathDirect {
		return r.State
	}
	// proxy success
	r.proxyWins = []time.Time{ev.Now}
	return r.State
}

func (r *Record) applyFailure(ev Event) State {
	class := ev.ErrorClass
	if !class.HurtsRating() {
		return r.State // не ухудшает рейтинг
	}
	pe := r.evidenceFor(ev.Path)
	pe.RecordFailure(ev.Now, class)

	// Пара Timeout и Close не считается двумя отказами: считаем только
	// квалифицированные сбои разных потоков.
	if ev.FlowID != 0 && ev.FlowID == r.lastFlow {
		return r.State // тот же поток — не новый отказ
	}
	r.lastFlow = ev.FlowID
	if ev.Path != PathDirect {
		return r.State
	}
	r.directWins = nil
	if r.State == StateRecovering {
		r.State = StateProxyOK
		r.HoldUntil = ev.Now.Add(proxyHold)
	}
	r.failFlows[ev.FlowID] = ev.Now
	r.failFlows = trimFailFlows(r.failFlows, ev.Now, failWindow)
	if len(r.failFlows) > 2 {
		for id := range r.failFlows {
			if id != ev.FlowID {
				delete(r.failFlows, id)
				break
			}
		}
	}

	if r.State == StateUnavailable {
		return r.State
	}
	// Два сбоя разных потоков за 30 с и свежий успех proxy за 60 с → proxy_ok.
	if ev.Path == PathDirect && len(r.failFlows) >= 2 && r.proxyFresh(ev.Now) {
		r.State = StateProxyOK
		r.Preferred = PathProxy
		r.HoldUntil = ev.Now.Add(proxyHold)
		return r.State
	}
	// Единичный квалифицированный сбой → suspect.
	if r.State == StateUnknown || r.State == StateDirectOK {
		r.State = StateSuspect
		return r.State
	}
	return r.State
}

func (r *Record) applyProbe(ev Event) State {
	pe := r.evidenceFor(ev.Path)
	if ev.Quality >= QualityStrong {
		pe.RecordSuccess(ev.Now, ev.Quality, ev.RTTMS)
	} else {
		pe.RecordFailure(ev.Now, ev.ErrorClass)
	}
	return r.State
}

func (r *Record) evidenceFor(p Path) *PathEvidence {
	if p == PathDirect {
		return &r.Direct
	}
	return &r.Proxy
}

func (r *Record) proxyFresh(now time.Time) bool {
	for _, w := range r.proxyWins {
		if now.Sub(w) <= proxyFreshWindow {
			return true
		}
	}
	return false
}

func trimWindow(times []time.Time, now time.Time, window time.Duration) []time.Time {
	out := times[:0]
	for _, t := range times {
		if now.Sub(t) <= window {
			out = append(out, t)
		}
	}
	return out
}

func trimFailFlows(m map[uint64]time.Time, now time.Time, window time.Duration) map[uint64]time.Time {
	out := make(map[uint64]time.Time, len(m))
	for id, t := range m {
		if now.Sub(t) <= window {
			out[id] = t
		}
	}
	return out
}

func gapOK(times []time.Time, minGap time.Duration) bool {
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < minGap {
			return false
		}
	}
	return true
}

func (t *Tracker) Forget(k EndpointKey) { delete(t.records, k) }
func (t *Tracker) Lookup(k EndpointKey) Record {
	if r := t.records[k]; r != nil {
		return *r
	}
	return Record{}
}
