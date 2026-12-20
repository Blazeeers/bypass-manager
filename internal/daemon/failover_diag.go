package daemon

import (
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/kernel/failover"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

type failoverAdvisor struct {
	mu         sync.Mutex
	run        sync.Mutex
	lastSample int64
	generation int64
	last       failover.Decision
	// Only a trusted, qualified platform adapter can authorize actions.
	permit func(*storage.State, ExecutorStatus) (bool, map[string]bool)
	budget failover.Budget
	policy failover.Policy
}

// SetFailoverEnabled включает активную ветку политики (только тестовый
// режим: инъекция тестового разрешения; производственного обхода нет).
// По умолчанию выключена — пользователь получает прежнее поведение.
func (s *Server) SetFailoverEnabled(enabled bool) { s.failoverEnabled = enabled }

// failoverDiagnostics — блок диагностики политики для core.health.
func (s *Server) failoverDiagnostics(st *storage.State) map[string]any {
	s.failover.mu.Lock()
	defer s.failover.mu.Unlock()
	decision := s.failover.last
	if decision.Reason == "" {
		decision = failover.Decision{State: failover.StateIdle, Reason: "not_observed"}
	}
	executor := "off"
	if s.failoverEnabled && s.failover.permit != nil {
		executor = "guarded"
	}
	mode := "passive"
	if s.failoverEnabled {
		mode = "active"
	}
	return map[string]any{
		"mode":   mode,
		"state":  decision.State,
		"reason": decision.Reason,
		"action": decision.Action,
		"node":   decision.Node,
		"budget": map[string]any{
			"failures":     s.failover.budget.Failures,
			"alternatives": s.failover.budget.Alternatives,
			"current":      s.failover.budget.CurrentTried,
			"exhausted":    s.failover.budget.Exhausted,
		},
		"next_allowed_ms": decision.NextAllowedMS,
		"executor":        executor, "last_action_ms": s.failover.budget.LastActionMS,
	}
}

func activeNodeOf(st *storage.State) string {
	node, _ := st.Data["active_node"].(string)
	return node
}

func allowedNodesOf(st *storage.State) []string {
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	ids := make([]string, 0, len(nodes))
	for _, item := range nodes {
		obj, _ := item.(map[string]any)
		if id, _ := obj["id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
