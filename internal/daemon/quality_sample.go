package daemon

import (
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// sampleQualityFlows — посекундный снимок живых потоков relay в пассивный
// трекер: кумулятивные RX/TX из Flows() (успешно записанные полезные байты
// без заголовков SOCKS) передаются в OnBytesOnce по FlowID, поэтому двойной
// проход и последующее закрытие потока не учитывают одни и те же байты
// повторно. Ключ наблюдения строится тем же qualityKey, что и в
// ObserveCloseFlow/ObserveAt: host/port, путь и узел — upstream потока,
// поколение — epoch сессии.
//
// Спрос (OnDemand) выставляется только по приросту кумулятивного счётчика
// направления (download = TX от цели, upload = RX к цели) и только для TCP.
// Нет прироста — спрос снимается: пауза/простой/backpressure не являются
// подтверждённой загрузкой. UDP-ассоциация может менять цель, а спрос в ней
// не подтверждён встречной стороной, поэтому UDP не сэмплируется (для него
// остаётся только учёт по закрытию).
func (a *AdaptiveSession) sampleQualityFlows(now time.Time) {
	if a == nil || a.owner == nil || a.Flows == nil {
		return
	}
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return
	}
	if a.owner.liveReach.Load() != a {
		return
	}
	epoch := a.Epoch()
	flows := a.Flows()
	tr := a.qualityTracker()

	// Прирост направления по ключу за этот такт (объединение по потокам:
	// у нескольких потоков может быть один ключ host:port/upstream).
	growth := make(map[quality.Key][2]bool, len(flows))
	for _, f := range flows {
		if f.UDP || f.Epoch != epoch || f.Upstream == "" || f.Target == "" {
			continue
		}
		qk, ok := a.qualityKey(f.Target, f.Upstream, false)
		if !ok {
			continue
		}
		// RX — клиент→цель (upload), TX — цель→клиент (download) — те же
		// направления, что и в ObserveCloseFlow.
		up := tr.OnBytesOnce(f.FlowID, qk, quality.DirUpload, f.RX, now)
		down := tr.OnBytesOnce(f.FlowID, qk, quality.DirDownload, f.TX, now)
		marks := growth[qk]
		if up > 0 {
			marks[quality.DirUpload] = true
		}
		if down > 0 {
			marks[quality.DirDownload] = true
		}
		growth[qk] = marks
	}

	a.sampleMu.Lock()
	defer a.sampleMu.Unlock()
	prev := a.sampleDemand
	next := make(map[quality.Key][2]bool, len(growth))
	for k, dirs := range growth {
		var on [2]bool
		for d := 0; d < 2; d++ {
			if dirs[d] {
				tr.OnDemand(k, quality.Direction(d), true)
				on[d] = true
			}
		}
		next[k] = on
	}
	// Снять спрос там, где прироста больше нет: пауза, простой или поток
	// закрылся/исчез из снимка.
	for k, dirs := range prev {
		for d := 0; d < 2; d++ {
			if dirs[d] && !next[k][d] {
				tr.OnDemand(k, quality.Direction(d), false)
			}
		}
	}
	a.sampleDemand = next

	// UDP: если задана доверенная цель и узел поддерживает UDP, наблюдения
	// снимаются активной пробой через выход (compareUDPExits); пассивные
	// байты UDP-ассоциации в goodput не идут. Вызов троттлится общим
	// расписанием сравнения (не чаще цикла).
	if _, ok := a.qualityUDPTarget(); ok {
		for _, f := range flows {
			if !f.UDP || f.Epoch != epoch || f.Target == "" || f.Upstream == "" || f.Upstream == "direct" {
				continue
			}
			if k, ok := a.qualityKey(f.Target, "proxy", true); ok {
				a.compareVPNMode(k, false)
			}
			break
		}
	}
}
