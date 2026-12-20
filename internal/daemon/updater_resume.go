package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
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

// resumeEligible — решение о допустимости автоматического возобновления
// после commit: единый код модели (session.DecideResume) — ручной Stop и
// panic приоритетны; возобновляется только сеанс, сброшенный startup-сверкой
// перезапуска обновления; recovery/degraded требуют явного действия; живой
// сеанс не возобновляется.
func resumeEligible(st *storage.State) session.ResumeDecision {
	disabled, _ := st.Data["panic_disabled"].(bool)
	conn, _ := st.Data["connection"].(map[string]any)
	obs, _ := conn["observation"].(string)
	return session.DecideResume(connStatus(st), obs, disabled)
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
	if decision := resumeEligible(st); !decision.Allow {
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
	plan := session.DecideStart(session.Snapshot{State: normalizeSessionState(connStatus(st)), Generation: connGeneration(st), ConfigMissing: missing}, session.StartCommand{Kind: session.CmdStart}, s.nowFunc())
	_, perr := s.executeSessionPlan(plan, id, digest, "connection.start", "возобновления", true)
	return id, perr
}
