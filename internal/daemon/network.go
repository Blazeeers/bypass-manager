package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Сеть (P1.2.2): ключ сети из детектора, выученные решения в
// routing-хранилище (Data["networks"], Data["network_key"]); смена сети
// сбрасывает эскалацию и гистерезис, событие networks.changed.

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

// networkTick — смена сети: PrevNetworkKey — старый ключ, сброс
// эскалации и гистерезис, событие networks.changed. Детектор не
// подключён — сеть неизвестна, такт no-op.
func (s *Server) networkTick() {
	detector := s.networkDetectorPort()
	if detector == nil {
		return
	}
	ssid, gateway, mac := detector.Current(context.Background())
	key := routing.NetworkKey(ssid, gateway, mac)
	if key == "" || key == s.currentNetworkKey() {
		return
	}
	prev := s.currentNetworkKey()
	if a := s.liveReach.Load(); a != nil {
		a.mu.Lock()
		a.epoch.Add(1)
		a.network.Store(key)
		for host := range a.targets {
			a.targets[host] = time.Time{}
		}
		a.mu.Unlock()
		a.stopComparison()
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
	s.bus.Publish("networks.changed", map[string]any{"key": key, "prev": prev})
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
