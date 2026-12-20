package daemon

import (
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/kernel/failover"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// M13: диагностика политики восстановления. Активный исполнитель
// по умолчанию выключен: диагностика отражает состояние политики
// (режим, причину решения, последнюю попытку, бюджет и время следующего
// разрешённого действия), автоматическая смена узла не выполняется.
// Пассивные рекомендации (advisor) отделены от разрешения действовать.

// failoverAdvisor — состояние политики восстановления демона (бюджет в
// памяти процесса; persistence бюджета — отдельная задача).
type failoverAdvisor struct {
	mu     sync.Mutex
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
	obs := failover.Observation{
		NowMS:    s.nowFunc().UnixMilli(),
		Fresh:    true,
		Degraded: normalizeSessionState(connStatus(st)) == SessionDegraded,
		GuardOK:  true,
		Current:  activeNodeOf(st),
		Allowed:  allowedNodesOf(st),
	}
	decision := failover.Decide(s.failover.policy, obs, s.failover.budget)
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
		"executor":        "off", // активный исполнитель по умолчанию выключен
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
