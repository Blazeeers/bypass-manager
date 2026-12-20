package daemon

import (
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"github.com/Blazeeers/bypass-manager/internal/kernel/stats"
)

// M12: поток статистики измерений трафика. Необязательный сборщик
// запускается один раз на активный источник после подписки и
// останавливается при отключении последнего потребителя (отдельного
// таймера на клиента нет). Публикация через существующую шину событий
// (неблокирующая: медленный подписчик не задерживает Stop/Panic).

// StatsSource — источник измерений (платформа/движок через интерфейс).
// ReadStats возвращает измерение и признак доступности источника.
type StatsSource interface {
	ReadStats() (stats.Measurement, bool)
}

// statsInterval — период сбора (один сборщик на источник).
const statsInterval = time.Second

// SetStatsSource задаёт источник статистики (DI из cmd/адаптера щита).
func (s *Server) SetStatsSource(src StatsSource) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.statsDone != nil {
		close(s.statsDone)
		s.statsDone = nil
	}
	s.statsSource = src
	s.statsSeries = nil
	s.startStatsLocked()
}

// guardStatsSource — адаптер источника статистики от щита (M12): счётчики
// RX/TX интерфейса TUN из отчёта щита. Щит — общий счётчик интерфейса
// (Scope=interface), не трафик одного приложения.
type guardStatsSource struct {
	g          guardPort
	mu         sync.Mutex
	lastTime   int64
	instance   string
	handle     uint64
	index      int
	generation int
}

func (a *guardStatsSource) ReadStats() (stats.Measurement, bool) {
	r, err := a.g.GuardCall(guardipc.Request{Action: "status"})
	if err != nil || r.Counters == nil || !r.Valid(time.Now()) {
		return stats.Measurement{}, false
	}
	now := r.Measured
	a.mu.Lock()
	dur := now - a.lastTime
	if a.instance != r.Instance || a.handle != uint64(r.Handle) || a.index != int(r.Counters.Index) {
		a.generation++
		a.instance = r.Instance
		a.handle = uint64(r.Handle)
		a.index = int(r.Counters.Index)
		dur = 0
	}
	generation := a.generation
	a.lastTime = now
	a.mu.Unlock()
	if dur < 0 {
		dur = 0
	}
	return stats.Measurement{
		Source: "linux_tun", Scope: stats.ScopeInterface,
		Generation: generation, Seq: now, TimeMS: now, DurationMS: dur,
		RX: r.Counters.RX, TX: r.Counters.TX,
	}, true
}

// statsSubscriberAdded/Removed — учёт подписчиков для жизненного цикла
// сборщика: запуск после первой подписки, остановка после последней.
func (s *Server) statsSubscriberAdded() {
	s.statsMu.Lock()
	s.statsSubs++
	defer s.statsMu.Unlock()
	s.startStatsLocked()
}
func (s *Server) startStatsLocked() {
	if s.statsDone == nil && s.statsSubs > 0 && s.statsSource != nil && !s.statsStopping() {
		src := s.statsSource
		done := make(chan struct{})
		s.statsDone = done
		go func() {
			s.collectStats(src, done)
			ticker := time.NewTicker(statsInterval)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-s.stopCh:
					return
				case <-ticker.C:
					s.collectStats(src, done)
				}
			}
		}()
	}
}
func (s *Server) statsSubscriberRemoved() {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	s.statsSubs--
	if s.statsSubs == 0 && s.statsDone != nil {
		close(s.statsDone)
		s.statsDone = nil
	}
}
func (s *Server) statsStopping() bool {
	select {
	case <-s.stopCh:
		return true
	default:
		return false
	}
}

// collectStats — один сбор с источника; публикация stats.updated.
// Недоступный источник — без события (тихого ложного нуля нет).
func (s *Server) collectStats(src StatsSource, done chan struct{}) {
	select {
	case <-done:
		return
	case <-s.stopCh:
		return
	default:
	}
	m, ok := src.ReadStats()
	if !ok {
		return
	}
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.statsSubs == 0 || s.statsDone != done || s.statsStopping() {
		return
	}
	if s.statsSeries == nil {
		s.statsSeries = stats.NewSeries(m.Source)
	}
	point := s.statsSeries.Add(m)
	s.statsBus.Publish("stats.updated", map[string]any{
		"source": m.Source, "scope": m.Scope, "generation": m.Generation,
		"seq": m.Seq, "time_ms": m.TimeMS, "duration_ms": m.DurationMS,
		"rx_bytes": m.RX, "tx_bytes": m.TX, "rate_bps": point.RateBPS,
		"delta_rx": point.DeltaRX, "delta_tx": point.DeltaTX, "valid": point.Valid,
	})
}
