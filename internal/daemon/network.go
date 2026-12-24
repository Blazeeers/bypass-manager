package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Сеть (P1.2.2, P1 §5): ключ сети из детектора, выученные решения в
// routing-хранилище (Data["networks"], Data["network_key"]); смена сети
// отменяет устаревшие проверки, увеличивает поколение, сбрасывает оценки
// прежней сети, эскалацию и гистерезис, событие networks.changed.

// Периоды наблюдения за сетью (§5): события ОС объединяются в один пересмотр
// (тихое окно и верхняя граница ожидания), а резервный опрос — редкий (30 с)
// и включается только у детекторов с событиями; простые детекторы (тесты,
// платформы без событий) опрашиваются на каждом такте, как раньше.
const (
	networkDebounceQuiet = 400 * time.Millisecond
	networkDebounceMax   = 2 * time.Second
	networkFallbackEvery = 30 * time.Second
)

// SetNetworkDetector задаёт детектор сети (nil — сеть неизвестна).
func (s *Server) SetNetworkDetector(d NetworkDetector) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.networkDetector = d
}

func (s *Server) networkDetectorPort() NetworkDetector {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return s.networkDetector
}

// networkEventCoalescer — объединение серии уведомлений: пересмотр один раз
// после тихого окна quiet от последнего события, но не позже max от первого.
type networkEventCoalescer struct {
	quiet, max  time.Duration
	first, last time.Time
	armed       bool
}

func (c *networkEventCoalescer) notify(now time.Time) time.Time {
	if !c.armed {
		c.first, c.armed = now, true
	}
	c.last = now
	return c.deadline()
}

func (c *networkEventCoalescer) deadline() time.Time {
	d := c.last.Add(c.quiet)
	if m := c.first.Add(c.max); m.Before(d) {
		d = m
	}
	return d
}

func (c *networkEventCoalescer) due(now time.Time) bool {
	return c.armed && !now.Before(c.deadline())
}

func (c *networkEventCoalescer) reset() { c.armed = false }

// networkEventLoop слушает события ОС и пересматривает сеть один раз на
// серию. Без источника событий (детектор не реализует NetworkEventSource)
// цикл не запускает горутину; остаётся редкий резервный опрос из routingLoop.
func (s *Server) networkEventLoop() {
	det := s.networkDetectorPort()
	src, ok := det.(NetworkEventSource)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := src.Watch(ctx)
	if events == nil {
		return
	}
	quiet, maxWait := s.networkDebounceQuiet, s.networkDebounceMax
	if quiet <= 0 {
		quiet = networkDebounceQuiet
	}
	if maxWait <= 0 {
		maxWait = networkDebounceMax
	}
	c := &networkEventCoalescer{quiet: quiet, max: maxWait}
	var timer *time.Timer
	var timerC <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
			timer, timerC = nil, nil
		}
	}
	defer stopTimer()
	arm := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if timer == nil {
			timer = time.NewTimer(d)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		}
		timerC = timer.C
	}
	for {
		select {
		case <-s.stopCh:
			return
		case _, ok := <-events:
			if !ok {
				// Канал событий закрыт раньше ctx (API ОС недоступен —
				// штатный переход на резервный опрос): снимаем его из
				// select, иначе закрытый канал даёт busy-loop с вечно
				// перевзводимым debounce. Уже взведённый таймер доработает;
				// дальше — только stopCh и резервный опрос из routingLoop.
				events = nil
				continue
			}
			arm(time.Until(c.notify(time.Now())))
		case <-timerC:
			now := time.Now()
			if !c.due(now) {
				arm(time.Until(c.deadline()))
				continue
			}
			c.reset()
			stopTimer()
			s.networkTick()
		}
	}
}

// handleNetworksList — {networks: {key: Remembered}, current: key}.
func (s *Server) handleNetworksList(params map[string]any) (map[string]any, *protocol.Error) {
	networks := s.loadNetworks()
	current := s.currentNetworkKey()
	outNetworks := map[string]any{}
	for key, r := range networks {
		outNetworks[key] = r
	}
	return map[string]any{"networks": outNetworks, "current": current}, nil
}

// rememberNetwork — запомнить решение для ключа сети (применение
// стратегии — P1.2.3).
func (s *Server) rememberNetwork(key string, r routing.Remembered) {
	if key == "" {
		return
	}
	networks := s.loadNetworks()
	if networks == nil {
		networks = map[string]routing.Remembered{}
	}
	networks[key] = r
	raw, err := json.Marshal(networks)
	if err != nil {
		return
	}
	_, _ = s.routingStore().Save(func(st *storage.State) { st.Data["networks"] = string(raw) })
}

func (s *Server) loadNetworks() map[string]routing.Remembered {
	saved, err := s.routingStore().Load()
	if err != nil {
		return nil
	}
	raw, ok := saved.Data["networks"].(string)
	if !ok || raw == "" {
		return nil
	}
	var networks map[string]routing.Remembered
	if json.Unmarshal([]byte(raw), &networks) != nil {
		return nil
	}
	return networks
}

func (s *Server) currentNetworkKey() string {
	saved, err := s.routingStore().Load()
	if err != nil {
		return ""
	}
	key, _ := saved.Data["network_key"].(string)
	return key
}

// networkSampleKey — ключ текущей сети от детектора. Снимок (Snapshot)
// даёт расширенный ключ: маршрут по умолчанию, индекс интерфейса, адреса
// v4/v6, DNS, без собственного TUN; пустой снимок = OfflineNetworkKey.
// Простой детектор (Current) — прежний ключ; пустой ключ = сеть неизвестна.
func (s *Server) networkSampleKey(ctx context.Context, detector NetworkDetector) string {
	if snap, ok := detector.(NetworkSnapshotDetector); ok {
		return snap.Snapshot(ctx).StableKey()
	}
	ssid, gateway, mac := detector.Current(ctx)
	return routing.NetworkKey(ssid, gateway, mac)
}

// networkTick — пересмотр сети по детектору: при смене ключа применяет
// переход (сброс, поколение, событие). Вызовы сериализуются
// networkReviewMu, чтобы событие ОС и резервный опрос не применили
// переход дважды.
func (s *Server) networkTick() {
	detector := s.networkDetectorPort()
	if detector == nil {
		return
	}
	s.networkReviewMu.Lock()
	defer s.networkReviewMu.Unlock()
	if s.stopping() {
		return
	}
	s.networkLastSample.Store(time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	key := s.networkSampleKey(ctx, detector)
	cancel()
	if key == "" {
		return
	}
	s.applyNetworkKeyLocked(key)
}

// networkTickFallback — вызов из периодического такта: у детектора с
// событиями ОС — редкий резервный опрос (networkFallbackEvery), у простого
// детектора — как раньше. Событийный детектор в тестах без событий не
// реализует NetworkEventSource и опрашивается всегда.
func (s *Server) networkTickFallback() {
	detector := s.networkDetectorPort()
	if detector == nil {
		return
	}
	if _, events := detector.(NetworkEventSource); events {
		if s.stopping() {
			return
		}
		now := time.Now().UnixNano()
		last := s.networkLastSample.Load()
		if last != 0 && time.Since(time.Unix(0, last)) < networkFallbackEvery {
			return
		}
		// Резервный опрос у событийного детектора идёт вне такта
		// оркестратора: снимок на Windows запускает PowerShell (секунды) и
		// не должен задерживать планировщик/системный прокси.
		if !s.networkLastSample.CompareAndSwap(last, now) {
			return
		}
		// В routingWG: Server.Stop дождётся завершения резервного опроса
		// (networkTick проверяет stopCh после захвата networkReviewMu).
		s.routingWG.Go(s.networkTick)
		return
	}
	s.networkTick()
}

// applyNetworkKeyLocked — переход на новый ключ сети (под networkReviewMu).
// PrevNetworkKey — старый ключ, сброс эскалации и гистерезис, событие
// networks.changed с поколением.
func (s *Server) applyNetworkKeyLocked(key string) {
	prev := s.currentNetworkKey()
	if key == prev {
		return
	}
	var gen uint64
	if a := s.liveReach.Load(); a != nil {
		a.mu.Lock()
		gen = a.epoch.Add(1)
		a.network.Store(key)
		for host := range a.targets {
			a.targets[host] = time.Time{}
		}
		a.mu.Unlock()
		// §5: отменить устаревшие проверки (сравнения выходов отменяются и
		// ожидаются), сбросить оценки прежней сети (quality.Tracker,
		// классификатор, гистерезис путей/узлов), запреты политики не трогать.
		a.resetNetworkEstimates()
		a.invalidateActions("network_changed")
	}
	_, _ = s.routingStore().Save(func(st *storage.State) { st.Data["network_key"] = key })
	b := s.loadPlanBudget()
	b.PrevNetworkKey = prev
	b.EscalationAttempts = 0
	b.EscalationFailed = nil
	b.MismatchSinceMS = 0
	// Смена сети сбрасывает и гистерезис по группам (таймеры расхождения).
	for id, gs := range b.Groups {
		if gs.MismatchMS != 0 {
			gs.MismatchMS = 0
			b.Groups[id] = gs
		}
	}
	s.savePlanBudget(b)
	s.applyRememberedStrategy(key)
	s.bus.Publish("networks.changed", map[string]any{"key": key, "prev": prev, "generation": gen})
}

// applyRememberedStrategy — сеть знакома и стратегия отличается от
// запомненной: применить через DPI (P1.3, пункт 4). Запись стратегии
// для ключа — rememberNetwork (zapret.sweep/set_strategy); zapret_bat —
// P1.6 (миграция). Узел при смене сети выбирает только failover.
func (s *Server) applyRememberedStrategy(key string) {
	r, ok := s.loadNetworks()[key]
	if !ok || r.Strategy == "" {
		return
	}
	dpi := s.dpiController()
	if dpi == nil {
		return
	}
	ctx := context.Background()
	if dpi.Status(ctx).Strategy == r.Strategy {
		return
	}
	if err := dpi.SetStrategy(ctx, r.Strategy); err != nil {
		return
	}
	s.bus.Publish("zapret.changed", map[string]any{"strategy": r.Strategy, "network": true})
}

// --- сброс оценок прежней сети (§5) ---

// resetNetworkEstimates сбрасывает всё, что привязано к прежней сети:
// отменяет активные сравнения выходов и ждёт их выхода (устаревший ответ
// отбрасывается по поколению alt.gen/epoch), очищает пассивный трекер и
// классификатор, деградации, сэмплы спроса и гистерезис ранжирования.
// Профиль, политика (VPN-only/proxy_forbidden), закреплённый узел и
// активный подтверждённый узел сохраняются.
func (a *AdaptiveSession) resetNetworkEstimates() {
	if a == nil {
		return
	}
	a.stopComparison()
	a.qualityMu.Lock()
	tr, cl := a.tracker, a.classifier
	a.degradations = nil
	a.lastEvents = nil
	a.qualityMu.Unlock()
	if tr != nil {
		tr.ClearAll()
	}
	if cl != nil {
		cl.ClearStates()
	}
	a.sampleMu.Lock()
	a.sampleDemand = nil
	a.sampleBulk = nil
	a.sampleBulkAt = nil
	a.sampleMu.Unlock()
	a.resetPolicyState()
	if a.nr != nil {
		a.nr.resetNetworkEstimates(a.qualityConfig())
	}
}
