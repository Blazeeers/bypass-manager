//go:build lab

package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"os"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// removeLabDir удаляет временный каталог сессии; при ошибке делает одну
// повторную попытку (файлы на Windows иногда отпускаются не сразу) и
// логирует окончательный отказ, не прерывая остановку сессии.
func removeLabDir(dir string) {
	if err := os.RemoveAll(dir); err == nil {
		return
	}
	time.Sleep(75 * time.Millisecond)
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("lab: не удалось удалить временный каталог %s: %v", dir, err)
	}
}

// LabOptions — параметры изолированной AdaptiveSession для нагрузочного
// стенда (только сборка с тегом lab). Профиль качества не задаётся: сравнение
// выходов идёт legacy-веткой (один замер proxy и альтернативы, победа по
// goodput). Ready() вызывает стенд после ConfigureExitsWithUDP.
type LabOptions struct {
	Automation         automation.Settings
	Reachability       map[string]any
	QualityTestTargets []string
	AllowLoopback      bool
	TLSConfig          *tls.Config
	// QualityConfig — единая конфигурация классификатора/бюджета (§4);
	// nil — DefaultClassifierConfig.
	QualityConfig *quality.ClassifierConfig
	// QualityProfile — валидируемый профиль качества (quality_profile).
	QualityProfile map[string]any
	// QualityUDPTarget — доверенная цель UDP-проб host:port (quality_udp_target).
	QualityUDPTarget string
}

// NewLabSession создаёт копию тестовой схемы degradeSession: временный
// каталог, NewServer, сохранение automation/reachability/quality_test_targets,
// buildRoutingInput и newAdaptive. Сессия не Ready — это делает вызывающий.
func NewLabSession(opt LabOptions) (a *AdaptiveSession, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "bm-lab-session-")
	if err != nil {
		return nil, nil, err
	}
	s, err := NewServer(dir)
	if err != nil {
		removeLabDir(dir)
		return nil, nil, err
	}
	var targets []any
	for _, t := range opt.QualityTestTargets {
		targets = append(targets, t)
	}
	st, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = opt.Automation.ToMap()
		st.Data["reachability"] = opt.Reachability
		// Профиль с adaptive-правилом нужен, чтобы сессия создавалась и при
		// mode=profiles; правило без цели/процесса ни одно назначение не
		// матчит, поэтому неизвестные идут по default_path автоматики.
		st.Data["routing_profiles"] = map[string]any{
			"lab": map[string]any{"rules": []any{map[string]any{"path": "auto", "game_port": 10830}}},
		}
		st.Data["routing_active"] = "lab"
		if len(targets) > 0 {
			st.Data["quality_test_targets"] = targets
		}
		if opt.QualityProfile != nil {
			st.Data["quality_profile"] = opt.QualityProfile
		}
		if opt.QualityUDPTarget != "" {
			st.Data["quality_udp_target"] = opt.QualityUDPTarget
		}
	})
	if err != nil {
		s.Stop()
		removeLabDir(dir)
		return nil, nil, err
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		s.Stop()
		removeLabDir(dir)
		return nil, nil, err
	}
	a = s.newAdaptive(st, "bench", in)
	if a == nil {
		s.Stop()
		removeLabDir(dir)
		return nil, nil, errors.New("lab: адаптивная сессия не создана")
	}
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: opt.AllowLoopback, TLSConfig: opt.TLSConfig})
	if opt.QualityConfig != nil {
		a.setQualityConfig(*opt.QualityConfig)
	}
	sess := a
	cleanup = func() {
		sess.Retire()
		s.Stop()
		removeLabDir(dir)
	}
	return a, cleanup, nil
}

// LabCounters — счётчики планировщика проб, сравнений выходов и объёма проб
// для отчёта стенда.
type LabCounters struct {
	ScheduledProbes  int64            `json:"scheduledProbes"`
	ScheduledDropped int64            `json:"scheduledDropped"`
	QualityRequests  int64            `json:"qualityRequests"`
	QualityRuns      int64            `json:"qualityRuns"`
	Attempts         int64            `json:"attempts"`
	OK               int64            `json:"ok"`
	Failed           int64            `json:"failed"`
	Skipped          int64            `json:"skipped"`
	SkipReasons      map[string]int64 `json:"skipReasons,omitempty"`
	TCPBytes         int64            `json:"tcpBytes"`
	UDPBytes         int64            `json:"udpBytes"`
	UDPPackets       int64            `json:"udpPackets"`
}

// LabSubscribe подписывает стенд на шину событий сервера сессии.
func (a *AdaptiveSession) LabSubscribe(buffer int) (*kernel.Subscription, error) {
	if a == nil || a.owner == nil || a.owner.bus == nil {
		return nil, errors.New("lab: шина событий недоступна")
	}
	return a.owner.bus.Subscribe(a.owner.bus.LatestSeq(), buffer)
}

// LabUnsubscribe отписывает стенд от шины событий.
func (a *AdaptiveSession) LabUnsubscribe(sub *kernel.Subscription) {
	if a != nil && a.owner != nil && a.owner.bus != nil && sub != nil {
		a.owner.bus.Unsubscribe(sub)
	}
}

// LabEnsureQuality создаёт трекер/классификатор до первого такта.
func (a *AdaptiveSession) LabEnsureQuality() {
	if a != nil {
		a.ensureQuality()
	}
}

// LabTracker — пассивный трекер качества сессии.
func (a *AdaptiveSession) LabTracker() *quality.Tracker {
	if a == nil {
		return nil
	}
	a.ensureQuality()
	return a.tracker
}

// LabQualityKey — ключ наблюдения трекера для цели/пути.
func (a *AdaptiveSession) LabQualityKey(target, path string, udp bool) (quality.Key, bool) {
	if a == nil {
		return quality.Key{}, false
	}
	return a.qualityKey(target, path, udp)
}

// LabState — состояние классификатора по ключу (download) для стенда.
func (a *AdaptiveSession) LabState(key quality.Key) string {
	if a == nil {
		return ""
	}
	a.ensureQuality()
	return a.classifier.Snapshot(key, quality.DirDownload).State.String()
}

// LabCompareUDP — один полный цикл production UDP-сравнения выходов для
// цели (активные нумерованные пробы через каждый выход, профиль/бюджет как
// в бою). Стенд вызывает его вместо ожидания 30-секундного cooldown.
func (a *AdaptiveSession) LabCompareUDP(target string, degraded bool) (quality.Key, bool) {
	if a == nil {
		return quality.Key{}, false
	}
	k, ok := a.qualityKey(target, "proxy", true)
	if !ok {
		return k, false
	}
	a.ensureQuality()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a.compareUDPExits(ctx, k, degraded)
	return k, true
}

// LabCounters возвращает согласованный снимок счётчиков сессии.
func (a *AdaptiveSession) LabCounters() LabCounters {
	var out LabCounters
	if a == nil {
		return out
	}
	out.ScheduledProbes = a.probes.Load()
	out.ScheduledDropped = a.dropped.Load()
	s := a.qstats.snapshot()
	out.QualityRequests = s.QualityRequests
	out.QualityRuns = s.QualityRuns
	out.Attempts = s.Attempts
	out.OK = s.OK
	out.Failed = s.Failed
	out.Skipped = s.Skipped
	out.SkipReasons = s.SkipReasons
	out.TCPBytes = s.TCPBytes
	out.UDPBytes = s.UDPBytes
	out.UDPPackets = s.UDPPackets
	return out
}
