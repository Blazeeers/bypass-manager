//go:build lab

package daemon

import (
	"crypto/tls"
	"errors"
	"log"
	"os"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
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
