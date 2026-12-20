package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// D07: возобновление сеанса после фиксации обновления (commit_update).
// Путь привязан к реальному намерению пользователя: resume_intent
// фиксируется при подготовке транзакции (сеанс работал) и переносится в
// зафиксированную транзакцию. Возобновление выполняется через те же
// операции, что ручной connection.start (поколение, подтверждение
// исполнителя, журнал намерений). Ручные Stop и остановка демона имеют
// приоритет: ранее выключенный сеанс не запускается, panic отменяет
// автоматику. Отказ публикации update.resume_failed не меняет зафиксированную
// версию обновления — она остаётся committed.

// resumeEligible — допустимо ли автоматическое возобновление сеанса после
// commit: panic и ручной Stop приоритетны; возобновляется только сеанс,
// сброшенный startup-сверкой после перезапуска обновления, либо
// незавершённый переход (recovery). Живой сеанс (running/starting/stopping)
// не возобновляется.
func resumeEligible(st *storage.State) bool {
	if disabled, _ := st.Data["panic_disabled"].(bool); disabled {
		return false
	}
	conn, _ := st.Data["connection"].(map[string]any)
	obs, _ := conn["observation"].(string)
	switch normalizeSessionState(connStatus(st)) {
	case SessionStopped:
		return obs == ObsStartupReconcile
	case SessionRecovery:
		return true
	}
	return false
}

// resumeSessionAfterUpdate — координация возобновления после commit_update
// (асинхронно, под operationMu: ручные команды сериализованы с автоматикой).
// Успех не создаёт событий; неудачная попытка публикует update.resume_failed
// с безопасным reason_code. Остановка демона отменяет попытку без события.
func (s *Server) resumeSessionAfterUpdate(txID string) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.stopping() {
		return
	}
	st, err := s.store.Load()
	if err != nil {
		return // состояние недоступно: попытки не было — события нет
	}
	if !resumeEligible(st) {
		return
	}
	opID, perr := s.attemptSessionResume(txID)
	if perr == nil {
		return
	}
	reason := ReasonUnknown
	if d, ok := perr.Data.(map[string]any); ok {
		if code, _ := d["reason_code"].(string); code != "" {
			reason = code
		}
	}
	s.bus.Publish("update.resume_failed", map[string]any{
		"transaction_id": txID, "operation_id": opID,
		"config_rev": st.Revision, "status": "resume_failed",
		"reason_code": reason,
	})
}

// attemptSessionResume — попытка возобновления через путь ручного старта:
// намерение в журнал, поколение попытки, подтверждение worker'а и
// исполнителя, фиксация running. Повтор завершённой операции (тот же
// operation_id) не создаёт второго эффекта. Возвращает operation_id попытки
// и ошибку отказа (nil при успехе или принятой отмене).
func (s *Server) attemptSessionResume(txID string) (string, *protocol.Error) {
	id := "update-resume-" + txID
	digest := operations.Fingerprint(map[string]any{"transaction_id": txID})
	if result, perr := s.checkPriorOperation(id, "connection.start", digest); perr != nil {
		return id, perr
	} else if result != nil {
		return id, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return id, protocol.InternalError("чтение состояния")
	}
	missing := missingSessionConfigAfterPending(st)
	if len(missing) > 0 {
		return id, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.start", "digest": digest, "status": "pending"}
	if err := s.appendJournal(entry); err != nil {
		return id, protocol.InternalError("фиксация намерения возобновления")
	}
	before := s.workerGen.Load()
	ctx, cleanup := s.beginSessionOp()
	defer cleanup()
	if s.sessionCancelled(ctx) {
		// Принятая отмена (Stop/остановка демона) приоритетна: отказ —
		// не сбой возобновления, событие update.resume_failed не нужно.
		_ = s.failCancelledBeforeStart(entry, id, "итог возобновления требует сверки")
		return id, nil
	}
	savedStart, err := s.saveSessionStart()
	if err != nil {
		return id, protocol.InternalError("запись возобновления")
	}
	s.sessionRecordGeneration(connGeneration(savedStart))
	if perr := s.confirmSessionAttempt(ctx, entry, id, before, "итог возобновления требует сверки"); perr != nil {
		return id, perr
	}
	if s.sessionFinalizeOrdered(ctx) {
		return id, s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, "итог возобновления требует сверки")
	}
	saved, err := s.commitReady(connGeneration(savedStart))
	if err != nil {
		return id, protocol.NewError(protocol.KindOutcomeUnknown, "итог возобновления требует сверки")
	}
	entry["status"] = "completed"
	entry["result"] = map[string]any{
		"operation_id": id, "status": SessionRunning, "config_rev": saved.Revision,
		"generation": connGeneration(saved), "observation": ObsSupervisorWorker,
	}
	if err := s.appendJournal(entry); err != nil {
		return id, protocol.NewError(protocol.KindOutcomeUnknown, "итог возобновления требует сверки")
	}
	return id, nil
}
