package daemon

import (
	"encoding/json"
	"fmt"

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
	}
	out := map[string]any{}
	for _, name := range wanted {
		value, ok := st.Data[name]
		if !ok {
			continue
		}
		if observability.MaskKey(name) {
			out[name] = maskedSettings
			continue
		}
		out[name] = value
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
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expected, st.Revision))
	}
	entry := map[string]any{"operation_id": id, "method": "settings.patch", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения патча")
	}
	data := make(map[string]any, len(st.Data)+len(patch))
	for k, v := range st.Data {
		data[k] = v
	}
	for k, v := range patch {
		data[k] = v
	}
	saved, err := s.store.Save(func(st2 *storage.State) { st2.Data = data })
	if err != nil {
		return nil, protocol.InternalError("запись настроек")
	}
	result := map[string]any{"operation_id": id, "config_rev": saved.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог патча требует сверки")
	}
	return result, nil
}
