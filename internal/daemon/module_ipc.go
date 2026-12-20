package daemon

// IPC-обработчики модулей (P2): modules.runtime.*, modules.profiles.*,
// modules.settings.*, modules.credentials.get. Мутации идемпотентны по
// operation_id (журнал операций); глобальная блокировка не удерживается во
// время ожидания процесса (намерение → исполнение → итог).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
)

// moduleOpJournal — обвязка operation_id: намерение до исполнения, итог после.
// Возвращает функцию фиксации итога и, если это повтор завершённой операции,
// прежний результат (функция фиксации — nil).
func (s *Server) moduleOpJournal(opID, method string, params map[string]any) (func(map[string]any, *protocol.Error), map[string]any, *protocol.Error) {
	digest := operations.Fingerprint(params)
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if result, perr := s.checkPriorOperation(opID, method, digest); perr != nil {
		return nil, nil, perr
	} else if result != nil {
		return nil, result, nil
	}
	entry := map[string]any{"operation_id": opID, "method": method, "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, nil, protocol.InternalError("фиксация намерения операции модуля")
	}
	return func(result map[string]any, perr *protocol.Error) {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		if perr != nil {
			entry["status"] = "failed"
			entry["result"] = map[string]any{"reason_code": "MODULE_OP_FAILED", "reason": perr.Message}
		} else {
			entry["status"] = "completed"
			entry["result"] = result
		}
		_ = s.journal.Append(entry)
	}, nil, nil
}

func (s *Server) handleModulesRuntimeStatus(params map[string]any) (map[string]any, *protocol.Error) {
	moduleID, _ := params["module_id"].(string)
	rt := s.moduleRT
	rt.mu.Lock()
	defer rt.mu.Unlock()
	ids := service.KnownIDs
	if moduleID != "" {
		ids = []string{service.CanonicalID(moduleID)}
	}
	items := []any{}
	for _, id := range ids {
		st, ok := rt.states[id]
		if !ok {
			continue
		}
		entry, err := s.moduleStore.Get(id)
		if err != nil {
			continue
		}
		items = append(items, rt.snapshot(st, entry, entry.State == modulestore.StateInstalled))
	}
	return map[string]any{"modules": items, "count": len(items)}, nil
}

func (s *Server) handleModulesRuntimeStart(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	if opID == "" || moduleID == "" {
		return nil, protocol.InvalidParams("нужны operation_id и module_id")
	}
	id := service.CanonicalID(moduleID)
	finish, repeated, perr := s.moduleOpJournal(opID, "modules.runtime.start", params)
	if perr != nil {
		return nil, perr
	}
	if repeated != nil {
		return repeated, nil
	}
	result, perr := s.moduleRuntimeStart(params, opID, id)
	finish(result, perr)
	return result, perr
}

func (s *Server) handleModulesRuntimeStop(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	if opID == "" || moduleID == "" {
		return nil, protocol.InvalidParams("нужны operation_id и module_id")
	}
	id := service.CanonicalID(moduleID)
	finish, repeated, perr := s.moduleOpJournal(opID, "modules.runtime.stop", params)
	if perr != nil {
		return nil, perr
	}
	if repeated != nil {
		return repeated, nil
	}
	result, perr := s.moduleRuntimeStop(params, opID, id)
	finish(result, perr)
	return result, perr
}

func (s *Server) handleModulesRuntimeRestart(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	if opID == "" || moduleID == "" {
		return nil, protocol.InvalidParams("нужны operation_id и module_id")
	}
	id := service.CanonicalID(moduleID)
	finish, repeated, perr := s.moduleOpJournal(opID, "modules.runtime.restart", params)
	if perr != nil {
		return nil, perr
	}
	if repeated != nil {
		return repeated, nil
	}
	stopParams := map[string]any{"module_id": id}
	if _, serr := s.moduleRuntimeStop(stopParams, opID, id); serr != nil {
		finish(nil, serr)
		return nil, serr
	}
	startParams := map[string]any{"module_id": id}
	if profileID, ok := params["profile_id"].(string); ok {
		startParams["profile_id"] = profileID
	}
	result, perr := s.moduleRuntimeStart(startParams, opID, id)
	finish(result, perr)
	return result, perr
}

// handleModulesProfilesList — каталог профилей сервиса: ID, версия схемы,
// совместимость, ошибки (без эффектов).
func (s *Server) handleModulesProfilesList(params map[string]any) (map[string]any, *protocol.Error) {
	moduleID, _ := params["module_id"].(string)
	if moduleID == "" {
		return nil, protocol.InvalidParams("нужен module_id")
	}
	id := service.CanonicalID(moduleID)
	ad := s.moduleRT.Adapter(id)
	if ad == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	profiles := ad.Profiles()
	items := []any{}
	for _, p := range profiles {
		compatible := p.OS == runtime.GOOS && p.EngineGen == 2
		item := map[string]any{
			"id": p.ID, "version": p.Version, "engine_gen": p.EngineGen, "os": p.OS,
			"compatible": compatible, "description": p.Description,
		}
		if !compatible {
			item["error"] = fmt.Sprintf("несовместимо: ОС %s, поколение %d", p.OS, p.EngineGen)
		}
		items = append(items, item)
	}
	return map[string]any{"module_id": id, "schema": 1, "profiles": items, "count": len(items)}, nil
}

// handleModulesProfilesValidate — проверка профиля до эффектов.
func (s *Server) handleModulesProfilesValidate(params map[string]any) (map[string]any, *protocol.Error) {
	moduleID, _ := params["module_id"].(string)
	profileID, _ := params["profile_id"].(string)
	if moduleID == "" || profileID == "" {
		return nil, protocol.InvalidParams("нужны module_id и profile_id")
	}
	id := service.CanonicalID(moduleID)
	ad := s.moduleRT.Adapter(id)
	if ad == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	if err := ad.ValidateProfile(context.Background(), profileID); err != nil {
		return map[string]any{"module_id": id, "profile_id": profileID, "valid": false, "error": err.Error()}, nil
	}
	return map[string]any{"module_id": id, "profile_id": profileID, "valid": true}, nil
}

// handleModulesProfilesSelect — выбор профиля (атомарно: проверка + запись
// настроек с ревизией; идемпотентность по operation_id).
func (s *Server) handleModulesProfilesSelect(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	profileID, _ := params["profile_id"].(string)
	if opID == "" || moduleID == "" || profileID == "" {
		return nil, protocol.InvalidParams("нужны operation_id, module_id и profile_id")
	}
	id := service.CanonicalID(moduleID)
	ad := s.moduleRT.Adapter(id)
	if ad == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	if err := ad.ValidateProfile(context.Background(), profileID); err != nil {
		return nil, protocol.InvalidParams("профиль не прошёл проверку: " + err.Error())
	}
	finish, repeated, perr := s.moduleOpJournal(opID, "modules.profiles.select", params)
	if perr != nil {
		return nil, perr
	}
	if repeated != nil {
		return repeated, nil
	}
	// Последняя исправная конфигурация: прежний профиль — для отката.
	prevFields, _ := s.moduleRT.settings.Get(id)
	prevProfile, _ := prevFields["profile_id"].(string)
	rev, perr := s.updateModuleSettings(id, map[string]any{"profile_id": profileID}, params["expected_revision"])
	if perr != nil {
		finish(nil, perr)
		return nil, perr
	}
	result := map[string]any{"module_id": id, "profile_id": profileID, "revision": rev}
	// Живой экземпляр: перезапустить только этот сервис с новым профилем и
	// дождаться готовности; при неудаче — восстановить прежний профиль.
	if s.moduleRT.moduleRunning(id) {
		switchRes := s.moduleProfileSwitch(id, profileID, prevProfile, opID)
		for k, v := range switchRes {
			result[k] = v
		}
	}
	finish(result, nil)
	s.bus.Publish("module.profiles", map[string]any{
		"module_id": id, "profile_id": profileID, "operation_id": opID, "revision": rev,
	})
	return result, nil
}

// moduleProfileSwitch — перезапуск сервиса с новым профилем. При неудаче
// восстановление прежнего профиля (настройки + перезапуск); обе ошибки
// фиксируются явно, если откат тоже не удался.
func (s *Server) moduleProfileSwitch(id, newProfile, prevProfile, opID string) map[string]any {
	out := map[string]any{"restart": "ok"}
	if _, serr := s.moduleRuntimeStop(map[string]any{"module_id": id}, opID, id); serr != nil {
		out["restart"] = "failed"
		out["reason"] = serr.Message
		return out
	}
	if _, kerr := s.moduleRuntimeStart(map[string]any{"module_id": id, "profile_id": newProfile}, opID, id); kerr != nil {
		out["restart"] = "failed"
		out["reason"] = kerr.Message
		// Откат: прежний профиль в настройки, затем перезапуск с ним.
		if _, rerr := s.updateModuleSettings(id, map[string]any{"profile_id": prevProfile}, nil); rerr != nil {
			out["rollback"] = "failed"
			out["rollback_error"] = rerr.Message
			return out
		}
		if _, rerr := s.moduleRuntimeStart(map[string]any{"module_id": id, "profile_id": prevProfile}, opID, id); rerr != nil {
			out["rollback"] = "failed"
			out["rollback_error"] = rerr.Message
			return out
		}
		out["rollback"] = "restored"
	}
	return out
}

// updateModuleSettings — запись настроек с проверкой ревизии (общее ядро
// profiles.select и settings.update).
func (s *Server) updateModuleSettings(id string, fields map[string]any, expected any) (int, *protocol.Error) {
	cur, curRev := s.moduleRT.settings.Get(id)
	merged := map[string]any{}
	for k, v := range cur {
		merged[k] = v
	}
	for k, v := range fields {
		merged[k] = v
	}
	// Валидация типизированных полей адаптером сервиса (запрет секретов и
	// произвольных ключей — на уровне схемы).
	if ad := s.moduleRT.Adapter(id); ad != nil && ad.ID() == tgwsproxy.ID {
		if err := tgwsproxy.ValidateSettings(merged); err != nil {
			return 0, protocol.InvalidParams(err.Error())
		}
	}
	expRev := curRev
	if expected != nil {
		switch n := expected.(type) {
		case json.Number: // путь IPC: числа приходят как json.Number (UseNumber)
			iv, err := n.Int64()
			if err != nil || iv < 0 {
				return 0, protocol.InvalidParams("expected_revision: требуется неотрицательное целое")
			}
			expRev = int(iv)
		case int: // прямой вызов (тесты)
			if n < 0 {
				return 0, protocol.InvalidParams("expected_revision: требуется неотрицательное целое")
			}
			expRev = n
		default:
			return 0, protocol.InvalidParams("expected_revision: требуется integer")
		}
	}
	rev, err := s.moduleRT.settings.Update(id, merged, expRev)
	if errors.Is(err, ErrSettingsRevision) {
		return 0, protocol.NewError(protocol.KindStaleRevision, err.Error())
	}
	if err != nil {
		return 0, protocol.InternalError("запись настроек модуля")
	}
	return rev, nil
}

func (s *Server) handleModulesSettingsGet(params map[string]any) (map[string]any, *protocol.Error) {
	moduleID, _ := params["module_id"].(string)
	if moduleID == "" {
		return nil, protocol.InvalidParams("нужен module_id")
	}
	id := service.CanonicalID(moduleID)
	fields, rev := s.moduleRT.settings.Get(id)
	settings := map[string]any{}
	for k, v := range fields {
		// Секретные значения не возвращаются (схема полей это запрещает,
		// но защита многослойная).
		if k == "secret" || k == "secret_hex" {
			continue
		}
		settings[k] = v
	}
	return map[string]any{"module_id": id, "revision": rev, "settings": settings}, nil
}

func (s *Server) handleModulesSettingsUpdate(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	patch, _ := params["patch"].(map[string]any)
	if opID == "" || moduleID == "" || patch == nil {
		return nil, protocol.InvalidParams("нужны operation_id, module_id и patch")
	}
	id := service.CanonicalID(moduleID)
	if s.moduleRT.Adapter(id) == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	finish, repeated, perr := s.moduleOpJournal(opID, "modules.settings.update", params)
	if perr != nil {
		return nil, perr
	}
	if repeated != nil {
		return repeated, nil
	}
	rev, perr := s.updateModuleSettings(id, patch, params["expected_revision"])
	if perr != nil {
		finish(nil, perr)
		return nil, perr
	}
	result := map[string]any{"module_id": id, "revision": rev}
	finish(result, nil)
	s.bus.Publish("module.settings", map[string]any{"module_id": id, "revision": rev, "operation_id": opID})
	return result, nil
}

// handleModulesCredentialsGet — защищённая выдача параметров подключения
// владельцу по явному запросу (P4.5): проверка токена сеанса; ответ не
// попадает в журнал операций, события, кеш и диагностику.
func (s *Server) handleModulesCredentialsGet(params map[string]any) (map[string]any, *protocol.Error) {
	moduleID, _ := params["module_id"].(string)
	if moduleID == "" {
		return nil, protocol.InvalidParams("нужен module_id")
	}
	id := service.CanonicalID(moduleID)
	if s.token != "" {
		token, _ := params["token"].(string)
		if token != s.token {
			return nil, protocol.NewError(protocol.KindPermissionDenied, "неверный токен локального сеанса")
		}
	}
	ad := s.moduleRT.Adapter(id)
	tg, ok := ad.(*tgwsproxy.Adapter)
	if !ok {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "выдача параметров не поддерживается: "+moduleID)
	}
	s.moduleRT.mu.Lock()
	defer s.moduleRT.mu.Unlock()
	creds, err := tg.ConnectionParams(context.Background())
	if err != nil {
		return nil, protocol.NewError(protocol.KindPermissionDenied, err.Error())
	}
	return map[string]any{"module_id": id, "connection": creds}, nil
}
