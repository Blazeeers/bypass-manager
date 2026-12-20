package daemon

import (
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Optional port. Never route privileged requests through platform shell commands.
type guardPort interface {
	GuardEnabled() bool
	GuardCall(guardipc.Request) (guardipc.Report, error)
}

type series struct {
	mu     sync.Mutex
	last   guardipc.Report
	points []map[string]any
}

func (s *series) record(r guardipc.Report) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{"state": r.State, "scope": r.EffectiveScope(), "can_arm": r.CanArm, "stats_available": r.Counters != nil}
	if r.Instance != "" {
		out["instance_id"] = r.Instance
		out["measured_ms"] = r.Measured
	}
	prev := s.last
	c := r.Counters
	if c == nil {
		s.last = guardipc.Report{}
		s.points = nil
		return out
	}
	delta := r.Measured - prev.Measured
	if prev.Counters == nil || prev.Instance != r.Instance || prev.Handle != r.Handle || prev.Counters.Index != c.Index || prev.Counters.RX > c.RX || prev.Counters.TX > c.TX || delta < 0 || delta > 30000 {
		s.points = nil
		s.last = r
	} else if delta >= 1000 {
		point := map[string]any{"end_ms": r.Measured, "duration_ms": delta, "rx_bytes": c.RX - prev.Counters.RX, "tx_bytes": c.TX - prev.Counters.TX}
		s.points = append(s.points, point)
		if len(s.points) > 60 {
			s.points = s.points[1:]
		}
		s.last = r
	}
	out["traffic"] = map[string]any{"source": "linux_tun", "ifindex": c.Index, "rx_bytes": c.RX, "tx_bytes": c.TX, "intervals": append([]map[string]any{}, s.points...)}
	return out
}

// SetGuardAdapter задаёт адаптер щита отдельно от исполнителя сеанса (M11):
// операции щита не зависят от запуска TUN и исполнителя. Вызывается cmd до
// Start. Пустой адаптер — щит недоступен (явный FEATURE_UNAVAILABLE, тихого
// возврата к режиму только TUN нет).
func (s *Server) SetGuardAdapter(g guardPort) {
	s.guard = g
	// M12: щит — источник статистики интерфейса (когда включён).
	if g != nil && g.GuardEnabled() {
		s.SetStatsSource(&guardStatsSource{g: g})
	} else {
		s.SetStatsSource(nil)
	}
}

func (s *Server) guardPort() guardPort {
	// Отдельный порт щита (приоритет): щит не зависит от исполнителя/TUN.
	if s.guard != nil && s.guard.GuardEnabled() {
		return s.guard
	}
	// Совместимость: щит может быть предоставлен исполнителем сеанса.
	g, ok := s.currentExecutor().(guardPort)
	if !ok || !g.GuardEnabled() {
		return nil
	}
	return g
}
func (s *Server) guardHealth() map[string]any {
	g := s.guardPort()
	if g == nil {
		return nil
	}
	r, err := g.GuardCall(guardipc.Request{Action: "status"})
	if err != nil || !r.Valid(time.Now()) {
		r = guardipc.Report{State: "unknown"}
	}
	return s.guardSeries.record(r)
}
func (s *Server) handleGuardArm(params map[string]any) (map[string]any, *protocol.Error) {
	op, _ := params["operation_id"].(string)
	instance, _ := params["instance_id"].(string)
	if op == "" || !guardipc.ValidID(instance) {
		return nil, protocol.InvalidParams("operation_id and guard instance_id required")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if prior, e := s.checkPriorOperation(op, "guard.arm", digest); e != nil || prior != nil {
		return prior, e
	}
	g := s.guardPort()
	if g == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "guard unavailable")
	}
	r, err := g.GuardCall(guardipc.Request{Action: "status"})
	if err != nil || !r.Valid(time.Now()) || r.State == "unknown" {
		return nil, protocol.NewError(protocol.KindBusy, "guard state unknown")
	}
	scope, _ := params["scope"].(string)
	if scope == "" {
		scope = "ipv4-host"
	}
	if scope != r.EffectiveScope() {
		return nil, protocol.NewError(protocol.KindPermissionDenied, "guard scope must match operator selection")
	}
	if r.Instance != instance {
		return nil, protocol.NewError(protocol.KindStaleRevision, "guard instance changed")
	}
	if !r.CanArm {
		return nil, protocol.NewError(protocol.KindPermissionDenied, "activation not authorized")
	}
	entry := map[string]any{"operation_id": op, "method": "guard.arm", "digest": digest, "status": "pending"}
	if err = s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("guard intent not recorded")
	}
	r, err = g.GuardCall(guardipc.Request{Action: "arm", Instance: instance, Scope: r.Scope})
	if err != nil || !r.Valid(time.Now()) || r.Instance != instance || r.EffectiveScope() != scope || r.State != "armed" {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "check guard state before retry")
	}
	result := map[string]any{"operation_id": op, "instance_id": instance, "state": "armed", "scope": r.EffectiveScope()}
	entry["status"] = "completed"
	entry["result"] = result
	if err = s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "guard result not recorded")
	}
	return result, nil
}

// A narrow single-destination rule is never a namespace kill switch.
func (s *Server) namespaceProof() (guardipc.Report, bool) {
	g := s.guardPort()
	if g == nil {
		return guardipc.Report{}, false
	}
	r, e := g.GuardCall(guardipc.Request{Action: "status"})
	return r, e == nil && r.Valid(time.Now()) && r.State == "armed" && r.EffectiveScope() == "namespace"
}
func (s *Server) sameGuard(previous guardipc.Report) bool {
	r, ok := s.namespaceProof()
	return ok && r.Instance == previous.Instance && r.Handle == previous.Handle
}
