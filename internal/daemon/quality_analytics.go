package daemon

import (
	"net"
	"sort"
	"strconv"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// qualityWindow — окно goodput пассивной сводки (30 секундных ячеек трекера).
const qualityWindow = quality.RingSeconds * time.Second

// qualityTracker возвращает трекер пассивной аналитики сессии (ленивое
// создание; часы — a.now, по умолчанию time.Now).
func (a *AdaptiveSession) qualityTracker() *quality.Tracker {
	a.ensureQuality()
	return a.tracker
}

func (a *AdaptiveSession) networkID() string {
	v := a.network.Load()
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func qualityFamily(f d.Family) string {
	switch f {
	case d.FamilyV4:
		return "ipv4"
	case d.FamilyV6:
		return "ipv6"
	}
	return "name"
}

// qualityKeyFromEndpoint переносит ключ назначения в ключ пассивного
// трекера: scope adaptive, путь и узел — выбранный upstream.
func qualityKeyFromEndpoint(key d.EndpointKey, path string, generation uint64) quality.Key {
	return quality.Key{
		NetworkID:          key.NetworkID,
		PolicyRevision:     key.PolicyID,
		RuleScope:          "adaptive",
		Protocol:           string(key.Transport),
		Family:             qualityFamily(key.Family),
		Host:               key.Host,
		Port:               key.Port,
		Path:               path,
		NodeID:             quality.NodeID(path),
		StrategyGeneration: int64(generation),
	}
}

// qualityKey — ключ наблюдения по target (host:port) с каноническим хостом
// и портом; TCP и UDP, а также пути не смешиваются.
func (a *AdaptiveSession) qualityKey(target, path string, udp bool) (quality.Key, bool) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return quality.Key{}, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return quality.Key{}, false
	}
	transport := d.TransportTCP
	if udp {
		transport = d.TransportUDP
	}
	ek, err := d.NewEndpointKey(a.networkID(), a.policyID, "adaptive", transport, host, port)
	if err != nil {
		return quality.Key{}, false
	}
	return qualityKeyFromEndpoint(ek, path, a.Epoch()), true
}

// qualityLegacyFlowBase отделяет синтетические FlowID ObserveClose от
// реальных идентификаторов flowproxy: каждый такой вызов — отдельный поток,
// поэтому его байты учитываются целиком, как раньше.
const qualityLegacyFlowBase = uint64(1) << 63

// ObserveClose учитывает закрытие потока relay без идентификатора: каждый
// вызов считается отдельным потоком и учитывает rx/tx целиком. В бою
// используется ObserveCloseFlow с FlowID, чтобы не повторить байты,
// уже учтённые посекундным сэмплированием Flows().
func (a *AdaptiveSession) ObserveClose(epoch uint64, target, path string, udp bool, rx, tx int64) {
	if a == nil {
		return
	}
	a.ObserveCloseFlow(qualityLegacyFlowBase|a.closeSeq.Add(1), epoch, target, path, udp, rx, tx)
}

// ObserveCloseFlow учитывает закрытие потока relay flowID: RX/TX — полезные
// байты после успешной записи за вычетом заголовков SOCKS (RX — клиент→цель/
// upload, TX — цель→клиент/download), не расшифрованное содержимое. Учёт
// кумулятивный (OnBytesOnce по FlowID): уже сэмплированные байты не
// повторяются, добавляется только остаток дельты. Нулевые и отрицательные
// значения не создают данных. Guard'ы те же, что у ObserveAt: passive=false,
// смена epoch или сессия больше не активна — наблюдение отбрасывается.
func (a *AdaptiveSession) ObserveCloseFlow(flowID, epoch uint64, target, path string, udp bool, rx, tx int64) {
	if a == nil {
		return
	}
	// Lease потока освобождается независимо от passive/epoch: закрытие
	// потока relay всегда снимает закрепление узла (draining ждёт последнего).
	a.ReleaseFlow(flowID)
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return
	}
	if a.owner == nil || epoch != a.Epoch() || a.owner.liveReach.Load() != a {
		return
	}
	qk, ok := a.qualityKey(target, path, udp)
	if !ok {
		return
	}
	now := a.now()
	tr := a.qualityTracker()
	tr.Tick(now)
	if rx > 0 {
		tr.OnBytesOnce(flowID, qk, quality.DirUpload, rx, now)
	}
	if tx > 0 {
		tr.OnBytesOnce(flowID, qk, quality.DirDownload, tx, now)
	}
}

// recordQuality — пассивные открытия и RTT из наблюдений ObserveAt/Probe.
// RTT пишется только при измеренном значении (>0), а не при заглушке -1.
func (a *AdaptiveSession) recordQuality(key d.EndpointKey, path string, ok bool, rtt float64) {
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return
	}
	qk := qualityKeyFromEndpoint(key, path, a.Epoch())
	now := a.now()
	tr := a.qualityTracker()
	tr.Tick(now)
	if ok {
		tr.OnOpenOK(qk)
	} else {
		tr.OnOpenError(qk)
	}
	if rtt > 0 {
		tr.OnRTT(qk, rtt)
	}
}

// QualityNode — пассивная сводка по одному ключу наблюдения. Host маскирован
// (суффикс домена или частичный IP); RX/TX — goodput за 30-секундное окно в
// байтах/с, nil — данных направления нет; Coverage — доля покрытых секунд
// окна 0..1, nil — данных нет.
type QualityNode struct {
	Node       string
	Path       string
	Host       string
	Port       int
	Protocol   string
	RXBps      *float64
	TXBps      *float64
	Coverage   *float64
	LastSeenMS int64
	Source     string
	// State — состояние классификатора по download (idle/healthy/degraded/...).
	State string
}

// QualitySnapshot возвращает пассивную сводку по ключам трекера.
func (a *AdaptiveSession) QualitySnapshot() []QualityNode {
	if a == nil {
		return nil
	}
	tr := a.qualityTracker()
	now := a.now()
	tr.Tick(now)
	keys := tr.Keys()
	out := make([]QualityNode, 0, len(keys))
	for _, k := range keys {
		n := QualityNode{
			Node:     string(k.NodeID),
			Path:     k.Path,
			Host:     maskHost(k.Host),
			Port:     k.Port,
			Protocol: k.Protocol,
			Source:   "passive",
		}
		if a.classifier != nil {
			n.State = a.classifier.Snapshot(k, quality.DirDownload).State.String()
		}
		if v, ok := tr.Goodput(k, quality.DirUpload, qualityWindow, now); ok {
			n.RXBps = &v
		}
		if v, ok := tr.Goodput(k, quality.DirDownload, qualityWindow, now); ok {
			n.TXBps = &v
		}
		if cov, ok := tr.Coverage(k, now); ok {
			f := float64(cov) / float64(quality.RingSeconds)
			n.Coverage = &f
		}
		if ts, ok := tr.LastSeen(k, now); ok {
			n.LastSeenMS = ts.UnixMilli()
		}
		out = append(out, n)
	}
	return out
}

// QualitySample — десятисекундный агрегат истории ключа. Rates — байт/с за
// покрытые секунды агрегата; окна — unix ms; Coverage — доля покрытых секунд
// агрегата 0..1.
type QualitySample struct {
	Node          string
	Host          string
	Port          int
	Protocol      string
	Path          string
	WindowStartMS int64
	WindowEndMS   int64
	RXBytes       int64
	TXBytes       int64
	RXBps         float64
	TXBps         float64
	Coverage      float64
	Source        string
}

// QualityHistory возвращает агрегаты истории трекера newest first; nodeFilter
// (пусто — все) отбирает по пути/узлу, limit ограничивает число отсчётов.
func (a *AdaptiveSession) QualityHistory(nodeFilter string, limit int) []QualitySample {
	if a == nil {
		return nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	tr := a.qualityTracker()
	now := a.now()
	tr.Tick(now)
	var out []QualitySample
	for _, k := range tr.Keys() {
		if nodeFilter != "" && string(k.NodeID) != nodeFilter && k.Path != nodeFilter {
			continue
		}
		for _, b := range tr.Buckets(k, now) {
			if b.Covered == 0 {
				continue
			}
			rx := b.Bytes[quality.DirUpload]
			tx := b.Bytes[quality.DirDownload]
			if rx == 0 && tx == 0 {
				continue
			}
			sec := float64(b.Covered)
			out = append(out, QualitySample{
				Node:          string(k.NodeID),
				Host:          maskHost(k.Host),
				Port:          k.Port,
				Protocol:      k.Protocol,
				Path:          k.Path,
				WindowStartMS: b.Start.UnixMilli(),
				WindowEndMS:   b.End.UnixMilli(),
				RXBytes:       rx,
				TXBytes:       tx,
				RXBps:         float64(rx) / sec,
				TXBps:         float64(tx) / sec,
				Coverage:      float64(b.Covered) / float64(quality.BucketSeconds),
				Source:        "passive",
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WindowStartMS != out[j].WindowStartMS {
			return out[i].WindowStartMS > out[j].WindowStartMS
		}
		if out[i].Node != out[j].Node {
			return out[i].Node < out[j].Node
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Protocol != out[j].Protocol {
			return out[i].Protocol < out[j].Protocol
		}
		return out[i].Port < out[j].Port
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
