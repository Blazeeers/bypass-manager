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
func (s *Server) SetStatsSource(src StatsSource) { s.statsSource = src }

// guardStatsSource — адаптер источника статистики от щита (M12): счётчики
// RX/TX интерфейса TUN из отчёта щита. Щит — общий счётчик интерфейса
// (Scope=interface), не трафик одного приложения.
type guardStatsSource struct {
	g        guardPort
	mu       sync.Mutex
	lastTime int64
}

func (a *guardStatsSource) ReadStats() (stats.Measurement, bool) {
	r, err := a.g.GuardCall(guardipc.Request{Action: "status"})
	if err != nil || r.Counters == nil || !r.Valid(time.Now()) {
		return stats.Measurement{}, false
	}
	now := r.Measured
	a.mu.Lock()
	dur := now - a.lastTime
	a.lastTime = now
	a.mu.Unlock()
	if dur < 0 {
		dur = 0
	}
	return stats.Measurement{
		Source: "linux_tun", Scope: stats.ScopeInterface,
		Generation: int(r.Handle), Seq: now, TimeMS: now, DurationMS: dur,
		RX: r.Counters.RX, TX: r.Counters.TX,
	}, true
}

// statsSeries lazily — серия измерений (создаётся при первом сборе).
func (s *Server) ensureStatsSeries() *stats.Series {
	if s.statsSeries == nil {
		s.statsSeries = stats.NewSeries("linux_tun")
	}
	return s.statsSeries
}

// statsSubscriberAdded/Removed — учёт подписчиков для жизненного цикла
// сборщика: запуск после первой подписки, остановка после последней.
func (s *Server) statsSubscriberAdded() {
	s.statsMu.Lock()
	s.statsSubs++
	shouldStart := s.statsSubs == 1 && s.statsSource != nil && !s.statsStopping()
	s.statsMu.Unlock()
	if shouldStart {
		s.startStatsCollector()
	}
}

func (s *Server) statsSubscriberRemoved() {
	s.statsMu.Lock()
	s.statsSubs--
	shouldStop := s.statsSubs <= 0
	s.statsMu.Unlock()
	if shouldStop {
		s.stopStatsCollector()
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

func (s *Server) startStatsCollector() {
	s.statsMu.Lock()
	if s.statsDone != nil {
		s.statsMu.Unlock()
		return // сборщик уже работает
	}
	s.statsDone = make(chan struct{})
	s.statsMu.Unlock()
	done := s.statsDone
	go func() {
		ticker := time.NewTicker(statsInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-s.stopCh:
				return
			case <-ticker.C:
				s.collectStats()
			}
		}
	}()
}

func (s *Server) stopStatsCollector() {
	s.statsMu.Lock()
	done := s.statsDone
	s.statsDone = nil
	s.statsMu.Unlock()
	if done != nil {
		close(done)
	}
}

// collectStats — один сбор с источника; публикация stats.updated.
// Недоступный источник — без события (тихого ложного нуля нет).
func (s *Server) collectStats() {
	if s.statsSource == nil {
		return
	}
	m, ok := s.statsSource.ReadStats()
	if !ok {
		return
	}
	point := s.ensureStatsSeries().Add(m)
	s.bus.Publish("stats.updated", map[string]any{
		"source": m.Source, "scope": m.Scope, "generation": m.Generation,
		"seq": m.Seq, "time_ms": m.TimeMS, "duration_ms": m.DurationMS,
		"rx_bytes": m.RX, "tx_bytes": m.TX, "rate_bps": point.RateBPS,
		"delta_rx": point.DeltaRX, "delta_tx": point.DeltaTX, "valid": point.Valid,
	})
}
