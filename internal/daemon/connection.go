package daemon

import (
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// Сеанс соединения (Q4-H04, DS4-01): состояние в state.Data["connection"]
// {status, generation, observation}. Статусы: stopped, starting, running,
// stopping, degraded, recovery (см. readiness.go). Готовность исполнителя —
// фактическая: надзор worker'а (supervisor) в состоянии running и наблюдённый
// Ready текущего поколения. Повтор команды не порождает второй сеанс; статус
// подтверждается независимым наблюдением (state.get / core.health).
// Пустой или неполный профиль отказывает в старте (BUSY + missing) и не
// создаёт ложный сеанс.

func connStatus(st *storage.State) string {
	conn, _ := st.Data["connection"].(map[string]any)
	status, _ := conn["status"].(string)
	return status
}

// setConnStatus — низкоуровневая установка статуса (совместимость с тестами
// восстановления); рабочие переходы идут через transitionSession.
func setConnStatus(st *storage.State, status string) {
	conn := connMap(st)
	conn["status"] = status
}

// supervisorReady — фактическая готовность исполнителя (надзор running).
func (s *Server) supervisorReady() bool {
	return s.supervisor != nil && s.supervisor.State() == supervisor.StateRunning
}

// waitWorkerReady ждёт наблюдённой готовности worker'а: надзор running и
// счётчик подтверждённых Ready не ниже minGen. Отмена — остановка сервера.
func (s *Server) waitWorkerReady(minGen int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		gen := s.workerGen.Load()
		if s.supervisorReady() && gen > 0 && gen >= minGen {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-s.stopCh:
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// missingConfigError — отказ до эффекта: профиль не настроен.
func missingConfigError(missing []string) *protocol.Error {
	return &protocol.Error{
		Kind:    protocol.KindBusy,
		Message: "профиль не настроен: " + strings.Join(missing, ", "),
		Data:    map[string]any{"missing": missing},
	}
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
	if normalizeSessionState(connStatus(st)) == SessionRunning {
		return s.recordUnchanged(id, "connection.start", digest, SessionRunning, st.Revision)
	}
	// DS4-01: неполный профиль не создаёт ложный сеанс — отказ до записи.
	if missing := missingSessionConfig(st); len(missing) > 0 {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.start", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения старта")
	}
	before := s.workerGen.Load()
	// Намерение: starting с новым поколением сеанса.
	if _, err := s.saveSessionTransition(SessionStarting, ObsPending); err != nil {
		return nil, protocol.InternalError("запись старта")
	}
	// Подтверждение: worker наблюдаемо готов (Ready после намерения).
	if !s.waitWorkerReady(before, sessionConfirmTimeout) {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": "worker не подтвердил готовность",
		}
		_ = s.journal.Append(entry)
		return nil, protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: worker не готов")
	}
	running, err := s.saveSessionTransition(SessionRunning, ObsSupervisorWorker)
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
	}
	result := map[string]any{
		"operation_id": id, "status": SessionRunning, "config_rev": running.Revision,
		"generation": connGeneration(running), "observation": ObsSupervisorWorker,
	}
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
	current := normalizeSessionState(connStatus(st))
	if current == SessionStopped || current == SessionStopping {
		// Остановка уже выполненная: повтор безопасен, второй остановки нет.
		return s.recordUnchanged(id, "connection.stop", digest, SessionStopped, st.Revision)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.stop", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения остановки")
	}
	// Остановка: running/degraded/starting/recovery -> stopping -> stopped.
	if _, err := s.saveSessionTransition(SessionStopping, ObsClientStop); err != nil {
		return nil, protocol.InternalError("запись остановки")
	}
	saved, err := s.saveSessionTransition(SessionStopped, ObsClientStop)
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог остановки требует сверки")
	}
	result := map[string]any{
		"operation_id": id, "status": SessionStopped, "config_rev": saved.Revision,
		"generation": connGeneration(saved), "observation": ObsClientStop,
	}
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
	if missing := missingSessionConfig(st); len(missing) > 0 {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.restart", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения перезапуска")
	}
	before := s.workerGen.Load()
	if _, err := s.saveSessionTransition(SessionStarting, ObsPending); err != nil {
		return nil, protocol.InternalError("запись перезапуска")
	}
	if err := s.supervisor.Restart(); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нет подтверждения перезапуска worker")
	}
	// Новая генерация: Ready от нового worker'а, не прежнего.
	if !s.waitWorkerReady(before+1, sessionConfirmTimeout) {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": "новая генерация worker не подтверждена",
		}
		_ = s.journal.Append(entry)
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "новая генерация worker не подтверждена")
	}
	saved, err := s.saveSessionTransition(SessionRunning, ObsSupervisorWorker)
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
	}
	result := map[string]any{
		"operation_id": id, "status": SessionRunning, "config_rev": saved.Revision,
		"generation": connGeneration(saved), "observation": ObsSupervisorWorker,
	}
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
		conn := connMap(st2)
		conn["status"] = SessionStopped
		conn["observation"] = ObsPanic
		if _, ok := conn["generation"]; !ok {
			conn["generation"] = 0
		}
		st2.Data["panic_disabled"] = true
	})
	if err != nil {
		return nil, protocol.InternalError("запись аварийной остановки")
	}
	result := map[string]any{
		"operation_id":   id,
		"supervisor":     supervisorState,
		"session":        SessionStopped,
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
