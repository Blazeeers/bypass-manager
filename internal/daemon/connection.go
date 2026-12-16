package daemon

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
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
		if ex := s.currentExecutor(); ex != nil {
			status := ex.Status()
			if !status.Running || status.Path == "unavailable" {
				return nil, protocol.NewError(protocol.KindBusy, "сеанс не подтверждён, требуется restart")
			}
		}
		return s.recordUnchanged(id, "connection.start", digest, SessionRunning, st.Revision)
	}
	// DS4-01: неполный профиль не создаёт ложный сеанс — отказ до записи.
	if missing := missingSessionConfigAfterPending(st); len(missing) > 0 {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.start", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения старта")
	}
	before := s.workerGen.Load()
	// Намерение: starting с новым поколением сеанса.
	if _, err := s.saveSessionStart(); err != nil {
		return nil, protocol.InternalError("запись старта")
	}
	// Подтверждение: worker наблюдаемо готов (Ready после намерения).
	if err := s.supervisor.Restart(); err != nil || !s.waitWorkerReady(before+1, sessionConfirmTimeout) {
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
	// QR07: исполнитель сеанса подтверждается до публикации running.
	if perr := s.confirmSessionExecutor(); perr != nil {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": perr.Message,
		}
		_ = s.journal.Append(entry)
		return nil, perr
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
		// Повторная команда не завершает незаконченный переход.
		return s.recordUnchanged(id, "connection.stop", digest, current, st.Revision)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.stop", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения остановки")
	}
	// Остановка: running/degraded/starting/recovery -> stopping -> stopped.
	if _, err := s.saveSessionTransition(SessionStopping, ObsClientStop); err != nil {
		return nil, protocol.InternalError("запись остановки")
	}
	// QR07: остановка ждёт выхода собственного процесса исполнителя.
	// R05: неопределённый итог — stopping -> degraded; stopped и удаление
	// маркера не публикуются, неопределённость передана контрактом.
	if serr := s.stopSessionExecutor(); serr != nil {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог остановки требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": serr.Error(),
		}
		_ = s.journal.Append(entry)
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "остановка: "+serr.Error())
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
	if missing := missingSessionConfigAfterPending(st); len(missing) > 0 {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.restart", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения перезапуска")
	}
	before := s.workerGen.Load()
	// QR07: прежнее поколение исполнителя выходит до запуска нового —
	// два активных поколения не допускаются. R05: при неподтверждённом
	// выходе первого новое поколение не запускается.
	if serr := s.stopSessionExecutor(); serr != nil {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": serr.Error(),
		}
		_ = s.journal.Append(entry)
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "перезапуск: прежний исполнитель не подтвердил выход: "+serr.Error())
	}
	if _, err := s.saveSessionStart(); err != nil {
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
	// QR07: новое поколение исполнителя подтверждается до публикации running.
	if perr := s.confirmSessionExecutor(); perr != nil {
		degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
		if derr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{
			"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
			"generation": connGeneration(degraded), "reason": perr.Message,
		}
		_ = s.journal.Append(entry)
		return nil, perr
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

// handlePanicDisableAll — аварийная остановка (Q4-H05, DS4-04): доступна в
// любом состоянии сеанса и при обслуживании (update_transaction не блокирует).
// Останавливает только собственные объекты ядра: надзор worker'а (ручная
// остановка исключает автоперезапуск), активные задания очереди и сеанс.
// Чужие поля состояния не изменяются. Ответ содержит списки completed,
// skipped, uncertain, failed; при неопределённом итоге worker'а состояние
// сеанса не подменяется, запись журнала остаётся pending — повтор с новым
// operation_id обрабатывает остаток (Halt идемпотентен).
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
	completed := []string{}
	skipped := []string{}
	uncertain := []string{}
	failed := []string{}
	// 1. Собственный надзор worker'а: ручная остановка исключает автоперезапуск.
	supervisorState := "absent"
	if s.supervisor == nil {
		skipped = append(skipped, "worker_supervisor")
	} else {
		s.supervisor.Halt()
		timeout := s.panicTimeout
		if timeout <= 0 {
			timeout = 8 * time.Second
		}
		stopped := false
		select {
		case <-s.supDone:
			stopped = s.supervisor.State() == supervisor.StateStopped
		case <-time.After(timeout):
		}
		if stopped {
			supervisorState = "halted"
			completed = append(completed, "worker_supervisor")
		} else {
			uncertain = append(uncertain, "worker_supervisor")
		}
	}
	// 1a. Собственный исполнитель сеанса: ждёт выхода процесса (QR07).
	// R05: неопределённый исход — uncertain; маркер владельца сохранён.
	if s.currentExecutor() != nil {
		if err := s.stopSessionExecutor(); err != nil || s.currentExecutor().Status().Running {
			uncertain = append(uncertain, "session_executor")
		} else {
			completed = append(completed, "session_executor")
		}
	}
	if s.releaseTUN != nil {
		if err := s.releaseTUN(); err != nil {
			uncertain = append(uncertain, "tun")
		} else {
			completed = append(completed, "tun")
		}
	}
	// 2. Собственные фоновые задания: отменить всё необратимое/активное.
	terminal := map[string]bool{"succeeded": true, "failed": true, "cancelled": true}
	for _, item := range s.jobsQueue.List("", 500) {
		obj, _ := item.(map[string]any)
		jobID, _ := obj["job_id"].(string)
		state, _ := obj["state"].(string)
		if jobID == "" {
			continue
		}
		if terminal[state] {
			skipped = append(skipped, "job:"+jobID)
			continue
		}
		switch err := s.jobsQueue.Cancel(jobID); {
		case err == nil:
			completed = append(completed, "job_cancel:"+jobID)
		case errors.Is(err, jobs.ErrIrreversible):
			uncertain = append(uncertain, "job_cancel:"+jobID)
		default:
			failed = append(failed, "job_cancel:"+jobID)
		}
	}
	if len(uncertain) > 0 {
		// Итог не подтверждён: не пишем stopped/panic_disabled и не завершаем
		// запись журнала; повтор с новым operation_id обработает остаток.
		return nil, &protocol.Error{
			Kind:    protocol.KindOutcomeUnknown,
			Message: "остановка worker не подтверждена",
			Data: map[string]any{
				"completed": completed, "skipped": skipped,
				"uncertain": uncertain, "failed": failed,
			},
		}
	}
	// 3. Сеанс и собственные служебные поля. Чужие ключи state.Data не трогаем.
	sessionAction := "completed"
	saved, err := s.store.Save(func(st2 *storage.State) {
		conn := connMap(st2)
		if conn["status"] == SessionStopped {
			sessionAction = "skipped"
		}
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
	if sessionAction == "skipped" {
		skipped = append(skipped, "session")
	} else {
		completed = append(completed, "session")
	}
	result := map[string]any{
		"operation_id":   id,
		"supervisor":     supervisorState,
		"session":        SessionStopped,
		"panic_disabled": true,
		"config_rev":     saved.Revision,
		"completed":      completed,
		"skipped":        skipped,
		"uncertain":      uncertain,
		"failed":         failed,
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
