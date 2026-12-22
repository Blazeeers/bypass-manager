package daemon

import (
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

const (
	// sampleBulkTTL — сколько поток может не давать объёмного прироста, прежде
	// чем его признак объёма снимется. Больше qualityDegradeHold (120 с), чтобы
	// уже открытый throttled-поток успел подтвердить спрос тремя окнами.
	sampleBulkTTL = 3 * time.Minute
	// sampleBulkMaxFlows — жёсткий предел таблицы признака объёма (активных
	// потоков relay всё равно меньше; защита от раздувания при аномалии).
	sampleBulkMaxFlows = 4096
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

	a.sampleMu.Lock()
	defer a.sampleMu.Unlock()
	// Спрос подтверждается приростом байт только для объёмного потока:
	// поток должен был показать за такт не ниже минимального уровня класса
	// (general 16 КиБ/с). Чат, голос и малый поток игры ниже этого уровня
	// спрос не подтверждают и degraded по одному числу байт не дают.
	//
	// Признак объёма хранится ПО ПОТОКУ (FlowID), а не по ключу: пока поток
	// открыт и виден в Flows() (в т.ч. уже ограниченный сервером до 1024 Б/с —
	// открытый большой запрос), demand продолжается; когда поток закрылся /
	// исчез из снимка или дольше sampleBulkTTL не давал объёмного прироста,
	// признак снимается и новый малый поток на том же host:port/path/upstream
	// спрос не наследует. Таблица ограничена активными потоками и жёстким cap.
	minLevel := quality.MinProfileGoodput(quality.ClassGeneral)
	if minLevel <= 0 {
		minLevel = 16 * 1024
	}
	if a.sampleBulk == nil {
		a.sampleBulk = map[uint64][2]bool{}
		a.sampleBulkAt = map[uint64][2]time.Time{}
	}
	seenFlows := make(map[uint64]bool, len(flows))
	demandGrowth := make(map[quality.Key][2]bool, len(flows))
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
		seenFlows[f.FlowID] = true
		bulk, existed := a.sampleBulk[f.FlowID]
		at := a.sampleBulkAt[f.FlowID]
		deltas := [2]int64{}
		deltas[quality.DirDownload] = down
		deltas[quality.DirUpload] = up
		for d := 0; d < 2; d++ {
			if deltas[d] >= int64(minLevel) {
				bulk[d] = true
				at[d] = now
				continue
			}
			// TTL больше qualityDegradeHold: уже открытый throttled-поток
			// успевает подтвердить спрос тремя окнами (15–20 с), а затем без
			// объёмного прироста признак объёма снимается.
			if bulk[d] && !at[d].IsZero() && now.Sub(at[d]) > sampleBulkTTL {
				bulk[d] = false
			}
		}
		if (bulk[quality.DirUpload] || bulk[quality.DirDownload]) && (existed || len(a.sampleBulk) < sampleBulkMaxFlows) {
			a.sampleBulk[f.FlowID] = bulk
			a.sampleBulkAt[f.FlowID] = at
			if up > 0 && bulk[quality.DirUpload] || down > 0 && bulk[quality.DirDownload] {
				marks := demandGrowth[qk]
				if up > 0 && bulk[quality.DirUpload] {
					marks[quality.DirUpload] = true
				}
				if down > 0 && bulk[quality.DirDownload] {
					marks[quality.DirDownload] = true
				}
				demandGrowth[qk] = marks
			}
		} else {
			delete(a.sampleBulk, f.FlowID)
			delete(a.sampleBulkAt, f.FlowID)
		}
	}
	// Потоки, исчезнувшие из снимка Flows() (закрытие/ошибка/смена epoch),
	// удаляются: новый поток на том же ключе не наследует bulk закрытого.
	for id := range a.sampleBulk {
		if !seenFlows[id] {
			delete(a.sampleBulk, id)
			delete(a.sampleBulkAt, id)
		}
	}
	prev := a.sampleDemand
	next := make(map[quality.Key][2]bool, len(demandGrowth))
	for k, dirs := range demandGrowth {
		var on [2]bool
		for d := 0; d < 2; d++ {
			if dirs[d] {
				tr.OnDemand(k, quality.Direction(d), true)
				on[d] = true
			}
		}
		next[k] = on
	}
	// Снять спрос там, где прироста/объёма больше нет: пауза, простой или
	// поток закрылся/исчез из снимка.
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
