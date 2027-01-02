package daemon

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Профили и каталог узлов живут в state.Data (запись через Store.Save):
//   - profiles: список {id, name}; active_profile: id выбранного профиля;
//   - catalog: {rev, nodes: [{id, name}]}; active_node: id выбранного узла.
// Мутации идемпотентны по operation_id (журнал) и проверяют ревизии
// (STALE_REVISION).

func intParam(params map[string]any, name string) (int64, bool) {
	if n, ok := params[name].(json.Number); ok {
		v, err := n.Int64()
		return v, err == nil
	}
	return 0, false
}

// intFromValue — целое из значения state.Data: после round-trip через
// state.json числа приходят float64, до него могут быть json.Number/int.
func intFromValue(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case int:
		return n
	}
	return 0
}

// handleProfilesList — список профилей и ревизия настроек (Q4-G03).
func (s *Server) handleProfilesList(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение профилей")
	}
	profiles := []any{}
	if list, ok := st.Data["profiles"].([]any); ok {
		profiles = list
	}
	return map[string]any{"profiles": observability.MaskDTO(profiles), "config_rev": st.Revision, "active_profile": st.Data["active_profile"]}, nil
}

// handleProfilesApply — выбор профиля (Q4-G03, DS2-02): кандидат
// проверяется до сохранения (validateProfileCandidate: допустимый mode,
// непустой каталог, существование active_node). Отказ не меняет ни ревизию,
// ни active_profile. При активном подтверждённом сеансе выбор откладывается:
// active_profile остаётся прежним, pending_profile виден клиенту и в
// состоянии, и в ответе (deferred=true), применяется при следующем
// старте/перезапуске сеанса. При остановленном сеансе выбор применяется
// сразу, pending_profile очищается.
func (s *Server) handleProfilesApply(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	profileID, _ := params["profile_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || profileID == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id, profile_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "profiles.apply", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение профилей")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expected, st.Revision))
	}
	if !profileListed(st, profileID) {
		return nil, protocol.InvalidParams("неизвестный профиль: " + profileID)
	}
	if issues := validateProfileCandidate(st, profileID); len(issues) > 0 {
		return nil, &protocol.Error{
			Kind:    protocol.KindInvalidParams,
			Message: "профиль не прошёл проверку: " + strings.Join(issues, ", "),
			Data:    map[string]any{"issues": issues},
		}
	}
	previous, _ := st.Data["active_profile"].(string)
	deferred := normalizeSessionState(connStatus(st)) == SessionRunning && s.supervisorReady()
	entry := map[string]any{"operation_id": id, "method": "profiles.apply", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения профиля")
	}
	saved, err := s.store.Save(func(st2 *storage.State) {
		if deferred {
			st2.Data["pending_profile"] = profileID
			st2.Data["effective_profile"] = previous
		} else {
			st2.Data["active_profile"] = profileID
			delete(st2.Data, "pending_profile")
			delete(st2.Data, "effective_profile")
		}
	})
	if err != nil {
		return nil, protocol.InternalError("запись профиля")
	}
	result := map[string]any{
		"operation_id": id, "profile_id": profileID, "config_rev": saved.Revision,
		"deferred": deferred, "previous_profile": previous,
	}
	if deferred {
		result["applied_profile"] = previous
		result["pending_profile"] = profileID
	} else {
		result["applied_profile"] = profileID
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог выбора профиля требует сверки")
	}
	return result, nil
}

// handleConnectionNodes — узлы каталога и его ревизия (Q4-G04).
func (s *Server) handleConnectionNodes(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение каталога")
	}
	nodes := []any{}
	rev := 0
	if catalog, ok := st.Data["catalog"].(map[string]any); ok {
		if list, ok := catalog["nodes"].([]any); ok {
			nodes = list
		}
		rev = intFromValue(catalog["rev"])
	}
	// QR06/QR07: публичная сводка — id/name; приватный адрес подключения
	// узла в сводку не входит.
	public := make([]any, 0, len(nodes))
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		public = append(public, map[string]any{"id": obj["id"], "name": obj["name"]})
	}
	// Проверки узлов (§3.4): последние успешные/неуспешные tcp/request
	// по каждому узлу; пустой объект, если проверок не было. Имена узлов
	// публичны, адреса — никогда.
	checks := map[string]any{}
	if raw, ok := st.Data["node_checks"].(map[string]any); ok {
		checks = raw
	}
	result := map[string]any{"nodes": observability.MaskDTO(public), "catalog_rev": rev, "config_rev": st.Revision, "active_node": st.Data["active_node"], "checks": checks}
	if advisor, ok := s.currentExecutor().(interface{ Recommendation(int) string }); ok {
		if id := advisor.Recommendation(rev); id != "" {
			for _, item := range public {
				if item.(map[string]any)["id"] == id {
					result["recommended_node"] = observability.MaskDTO(id)
					break
				}
			}
		}
	}
	return result, nil
}

// handleConnectionSelect — выбор узла (Q4-G04, DS2-03): проверяются три
// условия одновременно (node_id существует, catalog_rev, expected_config_rev).
// Rename узла с тем же id — не переключение. Различаются active_node (выбор
// клиента), applied_node (применённый сеансом узел) и pending_node
// (отложенный выбор при активном сеансе, виден в state.get; применяется при
// старте/перезапуске нового поколения; исчезнувший узел не применяется и
// откатывает выбор к applied_node).
func (s *Server) handleConnectionSelect(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	nodeID, _ := params["node_id"].(string)
	expectedConfig, okConfig := intParam(params, "expected_config_rev")
	expectedCatalog, okCatalog := intParam(params, "catalog_rev")
	if id == "" || nodeID == "" || !okConfig || !okCatalog {
		return nil, protocol.InvalidParams("нужны operation_id, node_id, expected_config_rev и catalog_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "connection.select", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение каталога")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expectedConfig {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expectedConfig, st.Revision))
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	catalogRev := 0
	nodes := []any{}
	if catalog != nil {
		catalogRev = intFromValue(catalog["rev"])
		if list, ok := catalog["nodes"].([]any); ok {
			nodes = list
		}
	}
	if int64(catalogRev) != expectedCatalog {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия каталога: ожидается %d, фактическая %d", expectedCatalog, catalogRev))
	}
	if !catalogHasNode(nodes, nodeID) {
		return nil, protocol.NewError(protocol.KindInvalidRequest, "неизвестный узел: "+nodeID)
	}
	previous, _ := st.Data["active_node"].(string)
	appliedBefore, _ := st.Data["applied_node"].(string)
	if appliedBefore == "" {
		appliedBefore = previous
	}
	deferred := normalizeSessionState(connStatus(st)) == SessionRunning && s.supervisorReady()
	entry := map[string]any{"operation_id": id, "method": "connection.select", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения выбора узла")
	}
	saved, err := s.store.Save(func(st2 *storage.State) {
		st2.Data["active_node"] = nodeID
		if mode, ok := params["mode"].(string); ok {
			st2.Data["selection_mode"] = mode
		} else if st2.Data["selection_mode"] == "auto" {
			st2.Data["selection_mode"] = "manual"
		}
		if deferred {
			st2.Data["pending_node"] = nodeID
			st2.Data["applied_node"] = appliedBefore
		} else {
			st2.Data["applied_node"] = nodeID
			delete(st2.Data, "pending_node")
		}
	})
	if err != nil {
		return nil, protocol.InternalError("запись выбора узла")
	}
	result := map[string]any{
		"operation_id": id, "node_id": nodeID, "config_rev": saved.Revision, "catalog_rev": catalogRev,
		"deferred": deferred, "previous_node": previous, "applied_node": appliedBefore,
	}
	if deferred {
		result["pending_node"] = nodeID
	} else {
		result["applied_node"] = nodeID
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог выбора узла требует сверки")
	}
	return result, nil
}
