package daemon

import (
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/update/install"
	"github.com/Blazeeers/bypass-manager/internal/update/policy"
)

// API обновления (Q4-U03/U04): жизненный цикл updater не смешивается с
// заменяемым демоном. Политика и расписание — internal/update/policy (шов
// часов nowFunc); транзакции core.prepare/abort/commit_update — состояние
// update_transaction в state.Data; без согласованного разрешения действующий
// сеанс не прерывается, чужая транзакция отклоняется.

func (s *Server) handleUpdaterHello(params map[string]any) (map[string]any, *protocol.Error) {
	if s.token != "" {
		tok, _ := params["token"].(string)
		if tok != s.token {
			return nil, protocol.NewError(protocol.KindPermissionDenied, "неверный токен сеанса")
		}
	}
	versions, _ := params["api_versions"].([]any)
	common := []int{}
	for _, v := range versions {
		n, ok := v.(json.Number)
		if !ok {
			continue
		}
		iv, err := n.Int64()
		if err != nil || iv < 1 || int(iv) > protocol.APIVersion {
			continue
		}
		common = append(common, int(iv))
	}
	if len(common) == 0 {
		return nil, &protocol.Error{
			Kind:    protocol.KindAPIIncompatible,
			Message: "Нет общей версии протокола API.",
			Data:    map[string]any{"supported_versions": []int{protocol.APIVersion}},
		}
	}
	apiVersion := common[0]
	for _, v := range common {
		if v > apiVersion {
			apiVersion = v
		}
	}
	return map[string]any{
		"api_version":  apiVersion,
		"core_version": buildinfo.Version(),
		"profile_id":   s.profileID,
		"instance_id":  s.instanceID,
		"capabilities": []string{},
		"mode":         "ready",
	}, nil
}

func (s *Server) handleUpdaterStatus(params map[string]any) (map[string]any, *protocol.Error) {
	out := map[string]any{
		"journal_empty": true,
		"in_flight":     s.updateScheduler.InFlight(),
		"last_check":    s.updateScheduler.LastCheck().IsZero(),
	}
	if records, err := s.updateJournal.Read(); err == nil && len(records) > 0 {
		last := records[len(records)-1]
		out["journal_empty"] = false
		out["phase"] = last.Phase.String()
		out["install_id"] = last.InstallID
		out["version"] = last.Version
	}
	return out, nil
}

// handleUpdaterCheck — проверка обновления: объединение параллельных
// запросов (BeginCheck), источник — локальный (адаптер источника — фаза H);
// сетевой отказ — перенос без серии догоняющих проверок (EndCheck).
func (s *Server) handleUpdaterCheck(params map[string]any) (map[string]any, *protocol.Error) {
	if !s.updateScheduler.BeginCheck() {
		return map[string]any{"in_progress": true}, nil
	}
	// Локальный источник не подключён (фаза H): проверка не выполняется,
	// время не фиксируется — перенос по расписанию.
	s.updateScheduler.EndCheck(s.nowFunc(), false)
	return map[string]any{"checked": false, "reason": "локальный источник не подключён"}, nil
}

func (s *Server) handleUpdaterPolicyGet(params map[string]any) (map[string]any, *protocol.Error) {
	p := s.updateScheduler.Policy()
	return map[string]any{
		"mode":                string(p.Mode),
		"interval_hours":      int(p.Interval.Hours()),
		"active_session_only": p.ActiveSessionOnly,
	}, nil
}

func (s *Server) handleUpdaterPolicySet(params map[string]any) (map[string]any, *protocol.Error) {
	obj, ok := params["policy"].(map[string]any)
	if !ok {
		return nil, protocol.InvalidParams("policy: объект")
	}
	mode, _ := obj["mode"].(string)
	if mode != string(policy.ModeManual) && mode != string(policy.ModeAuto) {
		return nil, protocol.InvalidParams("policy.mode: manual|auto")
	}
	p := policy.Policy{Mode: policy.Mode(mode)}
	if h, ok := obj["interval_hours"].(json.Number); ok {
		hours, _ := h.Float64()
		if hours > 0 {
			p.Interval = time.Duration(hours * float64(time.Hour))
		}
	}
	if b, ok := obj["active_session_only"].(bool); ok {
		p.ActiveSessionOnly = b
	}
	s.updateScheduler = policy.NewScheduler(p)
	return s.handleUpdaterPolicyGet(nil)
}

// activeUpdateTransaction — активная транзакция обновления из состояния.
func activeUpdateTransaction(st *storage.State) map[string]any {
	tx, _ := st.Data["update_transaction"].(map[string]any)
	return tx
}

func (s *Server) handlePrepareUpdate(params map[string]any) (map[string]any, *protocol.Error) {
	txID, _ := params["transaction_id"].(string)
	if txID == "" {
		return nil, protocol.InvalidParams("нужен transaction_id")
	}
	allowInterrupt, _ := params["allow_interrupt"].(bool)
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if active := activeUpdateTransaction(st); active != nil {
		activeID, _ := active["transaction_id"].(string)
		if activeID != txID {
			// Чужая транзакция отклоняется.
			return nil, protocol.NewError(protocol.KindUpdateInProgress, "чужая транзакция обновления активна")
		}
		return map[string]any{"transaction_id": txID, "status": active["status"], "already": true}, nil
	}
	// Действующий сеанс не прерывается: prepare не трогает сеанс.
	if _, err := s.store.Save(func(st2 *storage.State) {
		st2.Data["update_transaction"] = map[string]any{
			"transaction_id": txID, "status": "pending", "allow_interrupt": allowInterrupt,
		}
	}); err != nil {
		return nil, protocol.InternalError("запись транзакции")
	}
	return map[string]any{"transaction_id": txID, "status": "pending"}, nil
}

func (s *Server) handleAbortUpdate(params map[string]any) (map[string]any, *protocol.Error) {
	txID, _ := params["transaction_id"].(string)
	if txID == "" {
		return nil, protocol.InvalidParams("нужен transaction_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	active := activeUpdateTransaction(st)
	if active == nil {
		// Отмена без активной транзакции: повтор безопасен.
		return map[string]any{"transaction_id": txID, "status": "aborted", "already": true}, nil
	}
	activeID, _ := active["transaction_id"].(string)
	if activeID != txID {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "чужая транзакция обновления активна")
	}
	// Отмена восстанавливает рабочий режим: транзакция снимается
	// (включая зафиксированную — цикл обновления завершается отменой).
	if _, err := s.store.Save(func(st2 *storage.State) {
		delete(st2.Data, "update_transaction")
	}); err != nil {
		return nil, protocol.InternalError("запись отмены")
	}
	return map[string]any{"transaction_id": txID, "status": "aborted"}, nil
}

func (s *Server) handleCommitUpdate(params map[string]any) (map[string]any, *protocol.Error) {
	txID, _ := params["transaction_id"].(string)
	if txID == "" {
		return nil, protocol.InvalidParams("нужен transaction_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	active := activeUpdateTransaction(st)
	if active == nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "нет подготовленной транзакции")
	}
	activeID, _ := active["transaction_id"].(string)
	if activeID != txID {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "чужая транзакция обновления активна")
	}
	// Фиксация: статус committed; сеанс не прерывается (переключение —
	// адаптер фазы H).
	if _, err := s.store.Save(func(st2 *storage.State) {
		st2.Data["update_transaction"] = map[string]any{"transaction_id": txID, "status": "committed"}
	}); err != nil {
		return nil, protocol.InternalError("запись фиксации")
	}
	return map[string]any{"transaction_id": txID, "status": "committed"}, nil
}

// newUpdateJournal — журнал установок профиля (каталог updates).
func newUpdateJournal(dataDir string) *install.Journal {
	j, err := install.NewJournal(filepath.Join(dataDir, "updates"))
	if err != nil {
		return nil
	}
	return j
}
