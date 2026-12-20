package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// handleRoutingState — снимок желаемого и наблюдаемого состояния
// маршрутизации (P0.2.3). Форма P0: без групп и автоматики (появятся
// в P0.6); наблюдаемые значения — из портов, когда они подключены
// (P0.4+), иначе "unavailable"/"unknown" (unknown != ok).
func (s *Server) handleRoutingState(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	snapshot := s.routingSnapshot(st)
	snapshot["event_seq"] = s.bus.LatestSeq()
	return snapshot, nil
}

// routingSnapshot — форма снимка (P0): mode из настроек, desired по
// vpn из статуса сеанса, system_proxy.desired из xray_system_proxy;
// группы/автоматика — пустые/«unknown» до P0.6.
func (s *Server) routingSnapshot(st *storage.State) map[string]any {
	settings := routing.SettingsFrom(st.Data)
	vpnDesired := "stopped"
	if normalizeSessionState(connStatus(st)) == SessionRunning {
		vpnDesired = "up"
	}
	systemProxy := map[string]any{
		"desired":  settings.SystemProxy,
		"observed": "unknown",
	}
	// Причина подавления повторов (Foreign/Denied, P0.4.3) видна клиенту.
	if reason := s.sysproxyBlockReasonText(); reason != "" {
		systemProxy["reason"] = reason
	}
	return map[string]any{
		"mode": settings.Mode,
		"tun": map[string]any{
			"desired":  false, // TUN до P1.4
			"observed": "unavailable",
		},
		"system_proxy": systemProxy,
		"services": map[string]any{
			"vpn":    map[string]any{"desired": vpnDesired, "observed": "stopped"},
			"zapret": map[string]any{"desired": "off", "observed": "unavailable"},
			"tgws":   map[string]any{"desired": "off", "observed": "unavailable"},
			"droute": map[string]any{"desired": "off", "observed": "unavailable"},
		},
		"groups": map[string]any{
			"youtube":  "unknown",
			"discord":  "unknown",
			"telegram": "unknown",
		},
		"overrides": map[string]any{
			"user":       0,
			"audit":      0,
			"escalation": 0,
			"zapret_off": 0,
		},
		"automation": map[string]any{"state": "idle"},
	}
}
