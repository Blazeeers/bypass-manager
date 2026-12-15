package daemon

import (
	"strconv"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// Сеанс соединения (Q4-H04): состояние в state.Data["connection"]
// {status: running|stopped}. Готовность исполнителя — фактическая: надзор
// worker'а (supervisor) в состоянии running. Повтор команды не порождает
// второй сеанс; статус подтверждается независимым наблюдением (state.get).

func connStatus(st *storage.State) string {
	conn, _ := st.Data["connection"].(map[string]any)
	status, _ := conn["status"].(string)
	return status
}

func setConnStatus(st *storage.State, status string) {
	conn, ok := st.Data["connection"].(map[string]any)
	if !ok {
		conn = map[string]any{}
		st.Data["connection"] = conn
	}
	conn["status"] = status
}

// supervisorReady — фактическая готовность исполнителя (надзор running).
func (s *Server) supervisorReady() bool {
	return s.supervisor != nil && s.supervisor.State() == supervisor.StateRunning
}

func (s *Server) handleConnectionStart(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "connection.start", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			staleRevisionMsg(expected, st.Revision))
	}
	// Фактическая готовность исполнителя: надзор running.
	if !s.supervisorReady() {
		return nil, protocol.NewError(protocol.KindBusy, "исполнитель не готов")
	}
	// Двойной старт: сеанс уже запущен — второй сеанс не создаётся.
	if connStatus(st) == "running" {
		return s.recordUnchanged(id, "connection.start", digest, "running", st.Revision)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.start", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения старта")
	}
	saved, err := s.store.Save(func(st2 *storage.State) { setConnStatus(st2, "running") })
	if err != nil {
		return nil, protocol.InternalError("запись старта")
	}
	result := map[string]any{"operation_id": id, "status": "running", "config_rev": saved.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
	}
	return result, nil
}

func (s *Server) handleConnectionStop(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "connection.stop", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	if connStatus(st) != "running" {
		// Остановка уже выполненная: повтор безопасен, второй остановки нет.
		return s.recordUnchanged(id, "connection.stop", digest, "stopped", st.Revision)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.stop", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения остановки")
	}
	saved, err := s.store.Save(func(st2 *storage.State) { setConnStatus(st2, "stopped") })
	if err != nil {
		return nil, protocol.InternalError("запись остановки")
	}
	result := map[string]any{"operation_id": id, "status": "stopped", "config_rev": saved.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог остановки требует сверки")
	}
	return result, nil
}

func (s *Server) handleConnectionRestart(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "connection.restart", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	if !s.supervisorReady() {
		return nil, protocol.NewError(protocol.KindBusy, "исполнитель не готов")
	}
	entry := map[string]any{"operation_id": id, "method": "connection.restart", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения перезапуска")
	}
	if err := s.supervisor.Restart(); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нет подтверждения перезапуска worker")
	}
	saved, err := s.store.Save(func(st2 *storage.State) { setConnStatus(st2, "running") })
	if err != nil {
		return nil, protocol.InternalError("запись перезапуска")
	}
	result := map[string]any{"operation_id": id, "status": "running", "config_rev": saved.Revision}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
	}
	return result, nil
}

// handlePanicDisableAll — аварийная остановка (Q4-H05): собственные
// действия остановлены (надзор: ручная остановка исключает автоперезапуск),
// сеанс остановлен, изменения принадлежат только ядру. Повтор безопасен
// (журнал); частичный отказ отражён по ресурсам в ответе.
func (s *Server) handlePanicDisableAll(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "panic.disable_all", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "panic.disable_all", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения аварийной остановки")
	}
	// Собственные действия: ручная остановка надзора (автоперезапуск исключён).
	supervisorState := "absent"
	if s.supervisor != nil {
		s.supervisor.Halt()
		select {
		case <-s.supDone:
		case <-time.After(8 * time.Second):
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "остановка worker не подтверждена")
		}
		if s.supervisor.State() != supervisor.StateStopped {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "остановка worker не подтверждена")
		}
		supervisorState = "halted"
	}
	saved, err := s.store.Save(func(st2 *storage.State) {
		setConnStatus(st2, "stopped")
		st2.Data["panic_disabled"] = true
	})
	if err != nil {
		return nil, protocol.InternalError("запись аварийной остановки")
	}
	result := map[string]any{
		"operation_id":   id,
		"supervisor":     supervisorState,
		"session":        "stopped",
		"panic_disabled": true,
		"config_rev":     saved.Revision,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог аварийной остановки требует сверки")
	}
	return result, nil
}

func staleRevisionMsg(expected int64, actual int) string {
	return "ревизия настроек: ожидается " + strconv.FormatInt(expected, 10) +
		", фактическая " + strconv.Itoa(actual)
}

func (s *Server) recordUnchanged(id, method, digest, status string, rev int) (map[string]any, *protocol.Error) {
	result := map[string]any{"operation_id": id, "status": status, "already": true, "config_rev": rev}
	if err := s.journal.Append(map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "completed", "result": result}); err != nil {
		return nil, protocol.InternalError("запись результата операции")
	}
	return result, nil
}
