package daemon

import "sync"

// qualityProbeStats — только счётчики диагностических проб и пропусков
// (формат lab-стенда). Не влияет на планирование и бюджеты: поведение
// production-сравнений exits остаётся прежним.
type qualityProbeStats struct {
	mu sync.Mutex

	QualityRequests int64
	QualityRuns     int64
	Attempts        int64
	OK              int64
	Failed          int64
	Skipped         int64
	SkipReasons     map[string]int64

	TCPBytes   int64
	UDPBytes   int64
	UDPPackets int64
}

type qualityProbeStatsSnap struct {
	QualityRequests int64
	QualityRuns     int64
	Attempts        int64
	OK              int64
	Failed          int64
	Skipped         int64
	SkipReasons     map[string]int64
	TCPBytes        int64
	UDPBytes        int64
	UDPPackets      int64
}

func (q *qualityProbeStats) request() {
	q.mu.Lock()
	q.QualityRequests++
	q.mu.Unlock()
}

func (q *qualityProbeStats) run() {
	q.mu.Lock()
	q.QualityRuns++
	q.mu.Unlock()
}

func (q *qualityProbeStats) skip(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	q.mu.Lock()
	q.Skipped++
	if q.SkipReasons == nil {
		q.SkipReasons = map[string]int64{}
	}
	q.SkipReasons[reason]++
	q.mu.Unlock()
}

func (q *qualityProbeStats) attempt() {
	q.mu.Lock()
	q.Attempts++
	q.mu.Unlock()
}

func (q *qualityProbeStats) tcpResult(failed bool, bytesRead int64) {
	q.mu.Lock()
	if failed {
		q.Failed++
	} else {
		q.OK++
	}
	if bytesRead > 0 {
		q.TCPBytes += bytesRead
	}
	q.mu.Unlock()
}

func (q *qualityProbeStats) udpResult(failed bool, bytes, packets int64) {
	q.mu.Lock()
	if failed {
		q.Failed++
	} else {
		q.OK++
	}
	if bytes > 0 {
		q.UDPBytes += bytes
	}
	if packets > 0 {
		q.UDPPackets += packets
	}
	q.mu.Unlock()
}

func (q *qualityProbeStats) snapshot() qualityProbeStatsSnap {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := qualityProbeStatsSnap{
		QualityRequests: q.QualityRequests,
		QualityRuns:     q.QualityRuns,
		Attempts:        q.Attempts,
		OK:              q.OK,
		Failed:          q.Failed,
		Skipped:         q.Skipped,
		TCPBytes:        q.TCPBytes,
		UDPBytes:        q.UDPBytes,
		UDPPackets:      q.UDPPackets,
	}
	if len(q.SkipReasons) > 0 {
		out.SkipReasons = make(map[string]int64, len(q.SkipReasons))
		for k, v := range q.SkipReasons {
			out.SkipReasons[k] = v
		}
	}
	return out
}
