package daemon

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/update/install"
	"github.com/Blazeeers/bypass-manager/internal/update/policy"
	"github.com/Blazeeers/bypass-manager/internal/update/verify"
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
	caps := CapabilitiesFor("updater")
	required, _ := params["required"].([]any)
	for _, c := range required {
		name, _ := c.(string)
		if !slices.Contains(caps, name) {
			return nil, protocol.NewError(protocol.KindAPIIncompatible, "нет запрошенной возможности updater")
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
		"capabilities": caps,
		"mode":         "ready",
	}, nil
}

func (s *Server) handleUpdaterStatus(params map[string]any) (map[string]any, *protocol.Error) {
	out := map[string]any{
		"journal_empty": true,
		"in_flight":     s.updateScheduler.InFlight(),
		"last_check":    nil,
	}
	if last := s.updateScheduler.LastCheck(); !last.IsZero() {
		out["last_check"] = last.UTC().Format(time.RFC3339Nano)
	}
	state, readErr := s.kitCoordinator().Status()
	if readErr != nil {
		return nil, kitError("журнал комплекта", readErr)
	}
	if state != nil {
		for k, v := range state {
			out[k] = v
		}
		return out, nil
	}
	if s.updateJournal == nil {
		return nil, protocol.InternalError("журнал недоступен")
	}
	records, err := s.updateJournal.Read()
	if err != nil {
		return nil, protocol.InternalError("чтение журнала")
	}
	if len(records) > 0 {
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
	now := s.nowFunc()
	md, err := verify.LocalMetadata(s.profileDir, filepath.Join(s.profileDir, "updates", "metadata.json"), now.Unix(), 64<<20)
	s.updateScheduler.EndCheck(now, err == nil)
	if err != nil {
		return map[string]any{"checked": false, "reason": "локальные метаданные отсутствуют или не прошли проверку"}, nil
	}
	return map[string]any{"checked": true, "version": md.Version, "release_id": md.Nonce}, nil
}

func (s *Server) runSchedule() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if _, e := s.handleUpdaterPolicyGet(nil); e == nil {
			st, err := s.store.Load()
			if err == nil && s.updateScheduler.Due(s.nowFunc(), connStatus(st) == "running") {
				s.handleUpdaterCheck(nil)
			}
		}
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) readPolicy() (policy.Policy, error) {
	saved, err := s.policyStore().Load()
	if err != nil {
		return policy.Policy{}, err
	}
	if saved.Revision == 0 {
		return policy.Policy{Mode: policy.ModeManual}, nil
	}
	mode, _ := saved.Data["mode"].(string)
	hours, _ := saved.Data["interval_hours"].(float64)
	active, ok := saved.Data["active_session_only"].(bool)
	if !ok || (mode != "manual" && mode != "auto") || hours < 1 || hours > float64((1<<63-1)/time.Hour) || hours != float64(int64(hours)) {
		return policy.Policy{}, fmt.Errorf("повреждена политика")
	}
	return policy.Policy{Mode: policy.Mode(mode), Interval: time.Duration(hours) * time.Hour, ActiveSessionOnly: active}, nil
}

func (s *Server) handleUpdaterPolicyGet(params map[string]any) (map[string]any, *protocol.Error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	saved, err := s.readPolicy()
	if err != nil {
		return nil, protocol.InternalError("чтение политики")
	}
	s.updateScheduler.SetPolicy(saved)
	return policyResult(s.updateScheduler.Policy()), nil
}
func policyResult(p policy.Policy) map[string]any {
	return map[string]any{
		"mode":                string(p.Mode),
		"interval_hours":      int(p.Interval.Hours()),
		"active_session_only": p.ActiveSessionOnly,
	}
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
	p := policy.Policy{Mode: policy.Mode(mode), Interval: 24 * time.Hour}
	if value, present := obj["interval_hours"]; present {
		n, ok := value.(json.Number)
		hours, err := n.Int64()
		if !ok || err != nil || hours < 1 || hours > int64((1<<63-1)/time.Hour) {
			return nil, protocol.InvalidParams("interval_hours: положительное целое")
		}
		p.Interval = time.Duration(hours) * time.Hour
	}
	if value, present := obj["active_session_only"]; present {
		flag, ok := value.(bool)
		if !ok {
			return nil, protocol.InvalidParams("active_session_only: bool")
		}
		p.ActiveSessionOnly = flag
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if _, err := s.policyStore().Save(func(st *storage.State) {
		st.Data = policyResult(p)
	}); err != nil {
		return nil, protocol.InternalError("запись политики обновлений")
	}
	s.updateScheduler.SetPolicy(p)
	return policyResult(p), nil
}

func (s *Server) policyStore() *storage.Store {
	return storage.NewStore(filepath.Join(s.profileDir, "updater", "policy"))
}

func activeUpdateTransaction(st *storage.State) map[string]any {
	tx, _ := st.Data["update_transaction"].(map[string]any)
	if tx["status"] == "pending" {
		return tx
	}
	return nil
}

// Keep terminal results separate from the exclusive pending transaction.
// Old builds left their last committed transaction in the active slot.
func updateHistory(st *storage.State) []any {
	history, _ := st.Data["update_history"].([]any)
	if tx, ok := st.Data["update_transaction"].(map[string]any); ok && tx["status"] == "committed" {
		history = append(history, tx)
	}
	return history
}

func (s *Server) handlePrepareUpdate(p map[string]any) (map[string]any, *protocol.Error) {
	return s.transitionUpdate(p, "pending")
}
func (s *Server) handleAbortUpdate(p map[string]any) (map[string]any, *protocol.Error) {
	return s.transitionUpdate(p, "aborted")
}
func (s *Server) handleCommitUpdate(p map[string]any) (map[string]any, *protocol.Error) {
	return s.transitionUpdate(p, "committed")
}

func (s *Server) transitionUpdate(p map[string]any, status string) (map[string]any, *protocol.Error) {
	id, _ := p["transaction_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен transaction_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	result := map[string]any{"transaction_id": id, "status": status}
	history := updateHistory(st)
	for _, raw := range history {
		tx, _ := raw.(map[string]any)
		if tx["transaction_id"] != id {
			continue
		}
		if tx["status"] != status {
			return nil, protocol.NewError(protocol.KindOperationConflict, "транзакция уже завершена")
		}
		result["already"] = true
		return result, nil
	}
	active := activeUpdateTransaction(st)
	allow, _ := p["allow_interrupt"].(bool)
	// D07: намерение пользователя — работал ли сеанс до обновления.
	// Фиксируется при подготовке и переносится в зафиксированную
	// транзакцию; возобновление после commit строится только по нему.
	resumeIntent := false
	if active != nil {
		if active["transaction_id"] != id {
			return nil, protocol.NewError(protocol.KindUpdateInProgress, "активна другая транзакция")
		}
		if status == "pending" {
			if active["allow_interrupt"] != allow {
				return nil, protocol.NewError(protocol.KindOperationConflict, "изменены параметры транзакции")
			}
			result["already"] = true
			return result, nil
		}
		resumeIntent, _ = active["resume_intent"].(bool)
	} else if status != "pending" {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "нет подготовленной транзакции")
	}
	saved, err := s.store.Save(func(next *storage.State) {
		if status == "pending" {
			next.Data["update_transaction"] = map[string]any{
				"transaction_id": id, "status": status, "allow_interrupt": allow,
				"resume_intent": normalizeSessionState(connStatus(st)) == SessionRunning,
			}
		} else {
			delete(next.Data, "update_transaction")
			history = append(history, result)
		}
		if len(history) > 128 {
			history = history[len(history)-128:]
		}
		next.Data["update_history"] = history
	})
	if err != nil {
		return nil, protocol.InternalError("сохранение транзакции")
	}
	// D07: события финальных переходов публикуются только после успешного
	// сохранения (pending, конфликт, already и сбой записи событий не дают).
	// Номер и время назначает шина; payload — идентификатор, публичная
	// ревизия и статус без путей и сырых ошибок.
	switch status {
	case "committed":
		s.bus.Publish("update.committed", map[string]any{
			"transaction_id": id, "config_rev": saved.Revision, "status": "committed",
		})
		if resumeIntent {
			go s.resumeSessionAfterUpdate(id)
		}
	case "aborted":
		s.bus.Publish("update.aborted", map[string]any{
			"transaction_id": id, "config_rev": saved.Revision, "status": "aborted",
		})
	}
	return result, nil
}

func newUpdateJournal(dataDir string) *install.Journal {
	j, err := install.NewJournal(filepath.Join(dataDir, "updates"))
	if err != nil {
		return nil
	}
	return j
}
