package daemon

// Обработчики updater.modules.* (M06): установка и откат модулей-дополнений
// в роли обновлятора. Идемпотентность по operation_id (журнал операций).
// Ограничение (честно): modulestore не хранит историю версий и не привязан к
// подписанному набору, поэтому откат выполняет повторную установку пакета из
// kit_dir (восстановление), а не транзакционный откат по transaction_id.
// Полная транзакционная связка (подписанный набор, digest плана, история
// версий, transaction_id) — фаза обновления (M08).

import (
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// handleUpdaterModulesApply — установка модуля из пакета kit_dir.
func (s *Server) handleUpdaterModulesApply(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	kitDirRaw, _ := params["kit_dir"].(string)
	if opID == "" || moduleID == "" || kitDirRaw == "" {
		return nil, protocol.InvalidParams("нужны operation_id, module_id, kit_dir")
	}
	kitDir, perr := localDir(kitDirRaw)
	if perr != nil {
		return nil, perr
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(opID, "updater.modules.apply", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": opID, "method": "updater.modules.apply", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения установки модуля")
	}
	e, err := s.moduleStore.Install(kitDir)
	if err != nil {
		return s.failModuleOp(entry, "MODULE_INSTALL_FAILED", "установка модуля: "+err.Error())
	}
	if e.Manifest.ID != moduleID {
		// Пакет не соответствует запрошенному модулю — убираем установку.
		_ = s.moduleStore.Remove(e.Manifest.ID)
		return s.failModuleOp(entry, "MODULE_ID_MISMATCH", "пакет "+e.Manifest.ID+" не соответствует "+moduleID)
	}
	result := map[string]any{
		"operation_id": opID, "module_id": e.Manifest.ID, "version": e.Manifest.Version,
		"transaction_id": "tx-" + opID, "installed": true,
	}
	return s.completeModuleOp(entry, result, "module.changed", e.Manifest.ID, true)
}

// handleUpdaterModulesRollback — откат установки модуля: восстановить пакет
// из kit_dir (ограничение: это повторная установка, не транзакционный откат).
func (s *Server) handleUpdaterModulesRollback(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	kitDirRaw, _ := params["kit_dir"].(string)
	if opID == "" || moduleID == "" || kitDirRaw == "" {
		return nil, protocol.InvalidParams("нужны operation_id, module_id, kit_dir")
	}
	kitDir, perr := localDir(kitDirRaw)
	if perr != nil {
		return nil, perr
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(opID, "updater.modules.rollback", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": opID, "method": "updater.modules.rollback", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения отката модуля")
	}
	// Валидация пакета до удаления — битый пакет не запускает деструктивную
	// операцию (иначе модуль остался бы удалённым без восстановления).
	if err := modulestore.ValidatePackage(kitDir); err != nil {
		return s.failModuleOp(entry, "MODULE_ROLLBACK_INVALID_PACKAGE", "битый пакет отката: "+err.Error())
	}
	_ = s.moduleStore.Remove(moduleID) // отсутствующий модуль — не ошибка отката
	e, err := s.moduleStore.Install(kitDir)
	if err != nil {
		return s.failModuleOp(entry, "MODULE_ROLLBACK_FAILED", "откат модуля: "+err.Error())
	}
	result := map[string]any{
		"operation_id": opID, "module_id": e.Manifest.ID, "version": e.Manifest.Version,
		"rolled_back": true,
	}
	return s.completeModuleOp(entry, result, "module.changed", e.Manifest.ID, true)
}

// failModuleOp — зафиксировать отказ в журнале и вернуть ошибку.
func (s *Server) failModuleOp(entry map[string]any, code, msg string) (map[string]any, *protocol.Error) {
	entry["status"] = "failed"
	entry["result"] = map[string]any{"reason_code": code, "reason": msg}
	_ = s.journal.Append(entry)
	return nil, protocol.NewError(protocol.KindVerifyFailed, msg)
}

// completeModuleOp — зафиксировать итог в журнале, опубликовать событие и
// вернуть результат.
func (s *Server) completeModuleOp(entry map[string]any, result map[string]any, topic, moduleID string, enabled bool) (map[string]any, *protocol.Error) {
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог операции модуля требует сверки")
	}
	s.bus.Publish(topic, map[string]any{"module_id": moduleID, "enabled": enabled})
	return result, nil
}
