package daemon

import (
	"encoding/json"
	"fmt"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// maskedSettings — значение скрытого ключа настроек (маскирование контракта).
const maskedSettings = "[скрыто]"

// handleSettingsGet — настройки профиля (state.Data): все ключи или
// выбранные (keys); чувствительные ключи маскируются (masking: secret).
func (s *Server) handleSettingsGet(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	wanted := []string{}
	if keys, ok := params["keys"].([]any); ok {
		for _, k := range keys {
			if name, ok := k.(string); ok {
				wanted = append(wanted, name)
			}
		}
	} else {
		for name := range st.Data {
			wanted = append(wanted, name)
		}
		// F02: секреты видны как ключи настроек (маскируются) по ссылкам.
		for _, ref := range secretRefs(st) {
			wanted = append(wanted, ref)
		}
	}
	out := map[string]any{}
	for _, name := range wanted {
		if !settingKey(name) {
			continue
		}
		if observability.MaskKey(name) {
			// F02: значение живёт в хранилище секретов; наличие ключа
			// видно по ссылке (secret_refs) — открытое поле в состояние
			// не возвращается.
			if _, ok := st.Data[name]; ok || hasSecretRef(st, name) {
				out[name] = maskedSettings
			}
			continue
		}
		value, ok := st.Data[name]
		if !ok {
			continue
		}
		out[name] = observability.MaskDTO(value)
	}
	return map[string]any{"settings": out, "config_rev": st.Revision}, nil
}

// handleSettingsPatch — точечное изменение настроек (Q4-G02):
// идемпотентность по operation_id (журнал), проверка expected_config_rev
// (STALE_REVISION), запись через Store.Save (новая ревизия). Тело патча
// не логируется (masking: patch).
func (s *Server) handleSettingsPatch(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	patch, _ := params["patch"].(map[string]any)
	revNumber, _ := params["expected_config_rev"].(json.Number)
	expected, convErr := revNumber.Int64()
	if !validPatch(patch) {
		return nil, protocol.InvalidParams("недопустимые поля или типы настроек")
	}
	if id == "" || convErr != nil {
		return nil, protocol.InvalidParams("нужны operation_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "settings.patch", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expected, st.Revision))
	}
	candidate := make(map[string]any, len(st.Data)+len(patch))
	for k, v := range st.Data {
		candidate[k] = v
	}
	for k, v := range patch {
		candidate[k] = v
	}
	if _, err := routing.ResolveProfiles(candidate); err != nil {
		return nil, protocol.InvalidParams(err.Error())
	}
	entry := map[string]any{"operation_id": id, "method": "settings.patch", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения патча")
	}
	// F02: чувствительные ключи патча — в хранилище секретов (значение
	// разрешается в момент использования); в состояние попадает только
	// ссылка. Открытое поле старого формата не сохраняется.
	secretPatch := map[string]string{}
	data := make(map[string]any, len(st.Data)+len(patch))
	for k, v := range st.Data {
		data[k] = v
	}
	for k, v := range patch {
		if isSecretKey(k) {
			text, _ := v.(string)
			secretPatch[k] = text
			continue
		}
		data[k] = v
	}
	if catalog, ok := patch["catalog"].(map[string]any); ok {
		nodes, _ := catalog["nodes"].([]any)
		restorePendingSelection(data, nodes)
	}
	prior := map[string]string{}
	for id := range secretPatch {
		if hasSecretRef(st, id) {
			old, err := s.resolveSecret(id)
			if err != nil {
				return nil, protocol.InternalError("чтение секрета настроек")
			}
			prior[id] = old
		}
	}
	for id, value := range secretPatch {
		if err := s.secrets.Set(id, value); err != nil {
			return nil, protocol.InternalError("запись секрета настроек")
		}
	}
	saved, err := s.store.Save(func(st2 *storage.State) {
		st2.Data = data
		for id := range secretPatch {
			delete(st2.Data, id)
			setSecretRef(st2, id)
		}
	})
	if err != nil {
		for id := range secretPatch {
			var restore error
			if old, ok := prior[id]; ok {
				restore = s.secrets.Set(id, old)
			} else {
				restore = s.secrets.Delete(id)
			}
			if restore != nil {
				return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка настроек")
			}
		}
		return nil, protocol.InternalError("запись настроек")
	}
	// Мутация настроек будит оркестратор маршрутизации (P0.2.2).
	for key := range patch {
		if routing.IsSettingsKey(key) {
			s.wakeRouting()
			break
		}
	}
	// persist=false: прежний кеш reachability удаляется после успешного
	// применения настройки (план §6).
	if _, ok := data["reachability"]; ok {
		rc := routing.SettingsFrom(saved.Data).Reachability
		s.reachCoord.Configure(rc.MaxEntries, rc.Persist)
		if !rc.Persist && s.reachCache != nil {
			_ = s.reachCache.Delete()
		}
	}
	result := map[string]any{"operation_id": id, "config_rev": saved.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог патча требует сверки")
	}
	return result, nil
}

func settingKey(k string) bool {
	switch k {
	case "mode", "api_key", "profiles", "catalog":
		return true
	}
	// Ключи маршрутизации (P0.2.2): справочник — internal/domain/routing.
	// Ключ "mode" профиля не трогать (режим профиля, не routing_mode).
	return routing.IsSettingsKey(k)
}

func validItems(raw any) bool {
	items, ok := raw.([]any)
	if !ok {
		return false
	}
	seen := map[string]bool{}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		id, _ := obj["id"].(string)
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		for k, v := range obj {
			if k != "id" && k != "name" {
				return false
			}
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	return true
}

func validPatch(p map[string]any) bool {
	for k, v := range p {
		switch k {
		case "mode", "api_key":
			if _, ok := v.(string); !ok {
				return false
			}
		case "profiles":
			if !validItems(v) {
				return false
			}
		case "catalog":
			obj, _ := v.(map[string]any)
			rev, ok := intParam(obj, "rev")
			if len(obj) != 2 || !ok || rev < 0 || rev > 1<<53-1 || !validItems(obj["nodes"]) {
				return false
			}
		default:
			// Ключи маршрутизации: тип и значение — справочник routing
			// (routing_mode/discord_via — строки, флаги — bool, порты —
			// целое 1..65535, xray_routes — объект домен→direct|proxy).
			if routing.IsSettingsKey(k) {
				if routing.ValidateKey(k, v) != nil {
					return false
				}
				continue
			}
			return false
		}
	}
	return len(p) > 0
}

func publicSnapshot(data map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range data {
		switch k {
		case "profile", "active_profile", "active_node", "selection_mode", "connection", "panic_disabled", "update_transaction", "update_history", "pending_profile", "effective_profile", "applied_node", "pending_node", "sensitive_refs":
		default:
			if !settingKey(k) {
				continue
			}
		}
		out[k] = v
	}
	return observability.MaskDTO(out).(map[string]any)
}
