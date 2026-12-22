package daemon

import (
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// TestNetworkChangeLegacyDetectorResetsEstimates — воспроизведение пробела
// §5 на прежнем (простом) детекторе: до исправления networkTick не
// сбрасывал оценки прежней сети — пассивный трекер сохранял ключи, а
// nodeRouter — гистерезис путей и выбранный путь. Тест не использует новый
// API снимка и падал на HEAD d2f7677.
func TestNetworkChangeLegacyDetectorResetsEstimates(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	det := &fakeNetDetector{ssid: "home", gateway: "10.0.0.1"}
	s.SetNetworkDetector(det)
	s.networkTick()
	if s.currentNetworkKey() == "" {
		t.Fatal("ключ сети не зафиксирован")
	}
	tr := a.qualityTracker()
	k, ok := a.qualityKey("old.example:443", "direct", false)
	if !ok {
		t.Fatal("нет ключа качества")
	}
	now := clk.now()
	tr.OnDemand(k, quality.DirDownload, true)
	tr.OnBytes(k, quality.DirDownload, 64<<10, now)
	tr.OnOpenError(k)
	if keys := tr.Keys(); len(keys) != 1 {
		t.Fatalf("подготовка: ключей трекера %d, хотим 1", len(keys))
	}
	a.nr.mu.Lock()
	a.nr.endpoints = map[quality.Key]*endpointRank{k: {path: "proxy", rank: quality.NewRankState(), seen: now}}
	a.nr.path = "proxy"
	a.nr.mu.Unlock()

	det.ssid = "work"
	det.gateway = "10.1.0.1"
	s.networkTick()

	if keys := tr.Keys(); len(keys) != 0 {
		t.Fatalf("трекер сохранил оценки прежней сети: %v", keys)
	}
	a.nr.mu.Lock()
	eps, path := len(a.nr.endpoints), a.nr.path
	a.nr.mu.Unlock()
	if eps != 0 || path != "" {
		t.Fatalf("ранжирование сохранило прежнюю сеть: endpoints=%d path=%q", eps, path)
	}
}
