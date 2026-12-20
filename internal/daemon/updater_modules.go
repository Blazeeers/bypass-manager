package daemon

// Обработчики updater.modules.* (M06): установка и откат модулей-дополнений
// в роли обновлятора. Идемпотентность по operation_id (журнал операций).
// Откат по transaction_id использует локальную предыдущую версию.

import (
	"errors"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/transport"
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
	if s.updaterOnly {
		lock := transport.NewProfileLock(s.profileDir)
		if err := lock.Acquire(); err != nil {
			return nil, protocol.NewError(protocol.KindBusy, "профиль занят, остановите демон")
		}
		defer lock.Release()
	}
	if s.moduleInUse(moduleID) {
		return nil, protocol.NewError(protocol.KindBusy, "остановите активный сеанс перед заменой движка")
	}
	entry := map[string]any{"operation_id": opID, "method": "updater.modules.apply", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения установки модуля")
	}
	e, err := s.moduleStore.PutSigned(kitDir, moduleID, "tx-"+opID, false)
	if err != nil {
		if errors.Is(err, modulestore.ErrPublished) {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка состояния модуля")
		}
		return s.failModuleOp(entry, "MODULE_INSTALL_FAILED", "установка модуля отклонена")
	}
	result := map[string]any{
		"operation_id": opID, "module_id": e.Manifest.ID, "version": e.Manifest.Version,
		"transaction_id": "tx-" + opID, "installed": true,
	}
	return s.completeModuleOp(entry, result, "module.changed", e.Manifest.ID, e.State == modulestore.StateInstalled)
}

func (s *Server) handleUpdaterModulesRollback(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	kitDir, _ := params["kit_dir"].(string)
	tx, _ := params["transaction_id"].(string)
	if opID == "" || moduleID == "" || (kitDir == "") == (tx == "") {
		return nil, protocol.InvalidParams("нужны operation_id, module_id и либо transaction_id, либо kit_dir")
	}
	if kitDir != "" {
		var pe *protocol.Error
		kitDir, pe = localDir(kitDir)
		if pe != nil {
			return nil, pe
		}
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(opID, "updater.modules.rollback", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if s.updaterOnly {
		lock := transport.NewProfileLock(s.profileDir)
		if err := lock.Acquire(); err != nil {
			return nil, protocol.NewError(protocol.KindBusy, "профиль занят, остановите демон")
		}
		defer lock.Release()
	}
	if s.moduleInUse(moduleID) {
		return nil, protocol.NewError(protocol.KindBusy, "остановите активный сеанс перед заменой движка")
	}
	entry := map[string]any{"operation_id": opID, "method": "updater.modules.rollback", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения отката модуля")
	}
	var e modulestore.Entry
	var err error
	if tx != "" {
		e, err = s.moduleStore.RestorePrevious(moduleID, tx)
	} else {
		e, err = s.moduleStore.PutSigned(kitDir, moduleID, "tx-"+opID, true)
	}
	if err != nil {
		if errors.Is(err, modulestore.ErrPublished) {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка состояния модуля")
		}
		return s.failModuleOp(entry, "MODULE_ROLLBACK_FAILED", "откат модуля отклонён")
	}
	result := map[string]any{
		"operation_id": opID, "module_id": e.Manifest.ID, "version": e.Manifest.Version,
		"rolled_back": true,
	}
	return s.completeModuleOp(entry, result, "module.changed", e.Manifest.ID, e.State == modulestore.StateInstalled)
}

// failModuleOp — зафиксировать отказ в журнале и вернуть ошибку.
func (s *Server) failModuleOp(entry map[string]any, code, msg string) (map[string]any, *protocol.Error) {
	entry["status"] = "failed"
	entry["result"] = map[string]any{"reason_code": code, "reason": msg}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "отказ модуля требует сверки")
	}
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
