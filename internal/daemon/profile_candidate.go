package daemon

import (
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// DS2-02: проверка кандидата профиля до сохранения выбора.
// Обязательные условия: допустимый режим (blocked|all), непустой каталог
// узлов, а если уже выбран active_node — он должен существовать в каталоге
// (исчезновение узла делает кандидат невалидным). Проверка ничего не пишет.
func validateProfileCandidate(st *storage.State, profileID string) []string {
	var issues []string
	if strings.TrimSpace(profileID) == "" {
		issues = append(issues, "profile_id")
	}
	mode, _ := st.Data["mode"].(string)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "blocked", "all":
	default:
		issues = append(issues, "mode")
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	var nodes []any
	if catalog != nil {
		nodes, _ = catalog["nodes"].([]any)
	}
	if len(nodes) == 0 {
		issues = append(issues, "catalog")
	} else if activeNode, _ := st.Data["active_node"].(string); activeNode != "" && !catalogHasNode(nodes, activeNode) {
		issues = append(issues, "active_node")
	}
	return issues
}

func catalogHasNode(nodes []any, nodeID string) bool {
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := obj["id"].(string); id != "" && id == nodeID {
			return true
		}
	}
	return false
}

func profileListed(st *storage.State, profileID string) bool {
	list, _ := st.Data["profiles"].([]any)
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := obj["id"].(string); id != "" && id == profileID {
			return true
		}
	}
	return false
}

// promotePendingProfile применяет отложенный выбор профиля при запуске
// нового поколения сеанса (смена профиля во время активного сеанса видна
// клиенту как pending_profile до перезапуска/старта).
func promotePendingProfile(st *storage.State) {
	pending, _ := st.Data["pending_profile"].(string)
	if pending == "" {
		return
	}
	if !profileListed(st, pending) {
		delete(st.Data, "pending_profile")
		delete(st.Data, "effective_profile")
		return
	}
	st.Data["active_profile"] = pending
	delete(st.Data, "pending_profile")
	delete(st.Data, "effective_profile")
}

// saveSessionStart — переход в starting с применением отложенного профиля.
func (s *Server) saveSessionStart() (*storage.State, error) {
	return s.store.Update(func(st *storage.State) (bool, error) {
		if err := transitionSession(st, SessionStarting, ObsPending); err != nil {
			return false, err
		}
		promotePendingProfile(st)
		promotePendingNode(st)
		return true, nil
	})
}

// Если отложенный узел исчез, сохраняем работающий выбор при наличии его в каталоге.
func restorePendingSelection(data map[string]any, nodes []any) {
	pending, _ := data["pending_node"].(string)
	if pending == "" || catalogHasNode(nodes, pending) {
		return
	}
	applied, _ := data["applied_node"].(string)
	if catalogHasNode(nodes, applied) {
		data["active_node"] = applied
	}
	delete(data, "pending_node")
}

// promotePendingNode применяет выбранный узел к новому поколению сеанса
// (DS2-03): active_node — выбор клиента, applied_node — реально применённый
// сеансом узел. Если отложенный узел исчез из каталога до старта, он не
// применяется: выбор откатывается к applied_node, расхождения не остаётся.
func promotePendingNode(st *storage.State) {
	catalog, _ := st.Data["catalog"].(map[string]any)
	var nodes []any
	if catalog != nil {
		nodes, _ = catalog["nodes"].([]any)
	}
	restorePendingSelection(st.Data, nodes)
	applied, _ := st.Data["applied_node"].(string)
	pending, _ := st.Data["pending_node"].(string)
	if pending != "" {
		st.Data["applied_node"] = pending
		delete(st.Data, "pending_node")
		return
	}
	if applied == "" {
		if active, _ := st.Data["active_node"].(string); active != "" && catalogHasNode(nodes, active) {
			st.Data["applied_node"] = active
		}
	}
}

// missingSessionConfigAfterPending проверяет полноту конфигурации с учётом
// применения отложенного узла при старте/перезапуске (DS2-03): если
// выбранный узел исчез из каталога, кандидат откатывается к applied_node,
// а не блокирует запуск навсегда.
func missingSessionConfigAfterPending(st *storage.State) []string {
	clone := &storage.State{Revision: st.Revision, Data: make(map[string]any, len(st.Data))}
	for k, v := range st.Data {
		clone.Data[k] = v
	}
	promotePendingNode(clone)
	return missingSessionConfig(clone)
}
