package flowproxy

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// FlowInfo — снимок активного потока (TCP-соединение или UDP-ассоциация).
// Времена — unixnano (0 = ещё не было). RX/TX — успешно записанные полезные
// байты без заголовков SOCKS; RXRate/TXRate — приближённые байты/с за
// интервал между снимками Flows().
type FlowInfo struct {
	FlowID       uint64
	Epoch        uint64
	UDP          bool
	Target       string
	Upstream     string
	RX, TX       int64
	UDPRX, UDPTX int64
	FirstByteAt  int64
	LastActivity int64
	StartedAt    int64
	RXRate       float64
	TXRate       float64
	Allowed      []string
}

// flowRecord — запись потока под мьютексом сервера; счётчики атомарные,
// метаданные и прошлый снимок для скоростей — под r.mu.
type flowRecord struct {
	FlowID     uint64
	Epoch      uint64
	UDP        bool
	StartedAt  int64
	stats      *LiveStats
	udpRX      atomic.Int64
	udpTX      atomic.Int64
	firstReply atomic.Int64

	// txMu упорядочивает учёт успешно записанной дейтаграммы (RX) и
	// событие FirstReply: встречный ответ не может сообщить RX=0 о
	// дейтаграмме, на которую он уже ответил.
	txMu sync.Mutex

	mu             sync.Mutex
	target         string
	upstream       string
	allowed        []string
	decisionReason string
	scope          string
	policyRevision string
	prevRX, prevTX int64
	prevAt         time.Time
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func newFlowRecord(id, epoch uint64, udp bool, target string, started time.Time, allowed []string, decisionReason, scope, policyRevision string) *flowRecord {
	return &flowRecord{
		FlowID:         id,
		Epoch:          epoch,
		UDP:            udp,
		StartedAt:      started.UnixNano(),
		stats:          new(LiveStats),
		target:         target,
		allowed:        cloneStrings(allowed),
		decisionReason: decisionReason,
		scope:          scope,
		policyRevision: policyRevision,
		prevAt:         started,
	}
}

func (r *flowRecord) setTarget(target string) {
	r.mu.Lock()
	r.target = target
	r.mu.Unlock()
}

func (r *flowRecord) setUpstream(tag string) {
	r.mu.Lock()
	r.upstream = tag
	r.mu.Unlock()
}

func (r *flowRecord) setAllowed(allowed []string) {
	r.mu.Lock()
	r.allowed = cloneStrings(allowed)
	r.mu.Unlock()
}

func (r *flowRecord) setDecision(d RouteDecision, allowed []string) {
	r.mu.Lock()
	r.allowed = cloneStrings(allowed)
	r.decisionReason = d.Reason
	r.scope = d.Scope
	r.policyRevision = d.PolicyRevision
	r.mu.Unlock()
}

// lastActive — максимум из ненулевых меток времени.
func lastActive(ts ...int64) int64 {
	var max int64
	for _, t := range ts {
		if t > max {
			max = t
		}
	}
	return max
}

func (r *flowRecord) info(now time.Time) FlowInfo {
	rx := r.stats.RX.Load()
	tx := r.stats.TX.Load()
	first := r.stats.FirstByte.Load()
	if r.UDP {
		first = r.firstReply.Load()
	}
	last := lastActive(first, r.stats.LastRX.Load(), r.stats.LastTX.Load())
	udpRX, udpTX := r.udpRX.Load(), r.udpTX.Load()

	r.mu.Lock()
	var rxRate, txRate float64
	if dt := now.Sub(r.prevAt).Seconds(); dt > 0 {
		if d := rx - r.prevRX; d > 0 {
			rxRate = float64(d) / dt
		}
		if d := tx - r.prevTX; d > 0 {
			txRate = float64(d) / dt
		}
	}
	r.prevRX, r.prevTX, r.prevAt = rx, tx, now
	fi := FlowInfo{
		FlowID:       r.FlowID,
		Epoch:        r.Epoch,
		UDP:          r.UDP,
		Target:       r.target,
		Upstream:     r.upstream,
		RX:           rx,
		TX:           tx,
		UDPRX:        udpRX,
		UDPTX:        udpTX,
		FirstByteAt:  first,
		LastActivity: last,
		StartedAt:    r.StartedAt,
		RXRate:       rxRate,
		TXRate:       txRate,
		Allowed:      cloneStrings(r.allowed),
	}
	r.mu.Unlock()
	return fi
}

func (s *Server) addFlow(id, epoch uint64, udp bool, target string, started time.Time, allowed []string, decisionReason, scope, policyRevision string) *flowRecord {
	rec := newFlowRecord(id, epoch, udp, target, started, allowed, decisionReason, scope, policyRevision)
	s.flowsMu.Lock()
	s.flows[id] = rec
	s.flowsMu.Unlock()
	return rec
}

func (s *Server) removeFlow(id uint64) {
	s.flowsMu.Lock()
	delete(s.flows, id)
	s.flowsMu.Unlock()
}

// Flows возвращает снимок активных TCP-соединений и UDP-ассоциаций,
// упорядоченный по FlowID. Записи удаляются при закрытии потока.
func (s *Server) Flows() []FlowInfo {
	s.flowsMu.Lock()
	recs := make([]*flowRecord, 0, len(s.flows))
	for _, r := range s.flows {
		recs = append(recs, r)
	}
	s.flowsMu.Unlock()

	now := time.Now()
	out := make([]FlowInfo, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.info(now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FlowID < out[j].FlowID })
	return out
}
