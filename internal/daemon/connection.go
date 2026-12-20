package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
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

// Стабильные безопасные коды причин отказа запуска/перезапуска worker'а —
// единый источник: чистое ядро (internal/kernel/session); алиасы сохранены.
const (
	ReasonWorkerRestartFailed   = session.ReasonWorkerRestartFailed
	ReasonWorkerReadyTimeout    = session.ReasonWorkerReadyTimeout
	ReasonWorkerExitBeforeReady = session.ReasonWorkerExitBeforeReady
	ReasonWorkerStartCancelled  = session.ReasonWorkerStartCancelled
	ReasonPanicDisabled         = session.ReasonPanicDisabled
	ReasonExecutorStartFailed   = session.ReasonExecutorStartFailed
	ReasonExecutorStopFailed    = session.ReasonExecutorStopFailed
	ReasonUnknown               = session.ReasonUnknown
)

// sessionFailureMessage — человекочитаемый безопасный текст причины (без
// сырого текста системной ошибки).
func sessionFailureMessage(code string) string {
	switch code {
	case ReasonWorkerRestartFailed:
		return "не удалось перезапустить worker"
	case ReasonWorkerReadyTimeout:
		return "worker не подтвердил готовность за отведённое время"
	case ReasonWorkerExitBeforeReady:
		return "worker вышел до готовности"
	case ReasonWorkerStartCancelled:
		return "запуск отменён остановкой демона"
	case ReasonExecutorStartFailed:
		return "исполнитель не подтвердил запуск"
	case ReasonExecutorStopFailed:
		return "исполнитель не подтвердил остановку"
	}
	return "сеанс не подтверждён"
}

// sessionFailureCode — единое преобразование отказа start/restart в код
// причины: приоритет принятой отмены, затем типизированная причина надзора.
// Текст системной ошибки не анализируется. Решение — чистая модель
// (session.DecideStart): демон и модель используют один переход Start.
func sessionFailureCode(ctx context.Context, s *Server, err error) string {
	kind := session.ObsSpawnFailed
	if s.sessionCancelled(ctx) {
		kind = session.ObsCancelled
	} else {
		switch {
		case errors.Is(err, supervisor.ErrReadyTimeout):
			kind = session.ObsReadyTimeout
		case errors.Is(err, supervisor.ErrExitedBeforeReady):
			kind = session.ObsWorkerExit
		case errors.Is(err, supervisor.ErrStopOldFailed):
			kind = session.ObsStopOldFailed
		}
	}
	return session.DecideStart(session.Snapshot{}, session.StartCommand{Kind: kind}, time.Time{}).Reason
}

// stopping — демон уже останавливается (stopCh закрыт).
func (s *Server) stopping() bool {
	if s.stopCh == nil {
		return false
	}
	select {
	case <-s.stopCh:
		return true
	default:
		return false
	}
}

// sessionCancelled — операция сеанса отменена (Stop/panic/connection.stop
// или остановка демона).
func (s *Server) sessionCancelled(ctx context.Context) bool {
	if s.stopping() || (ctx != nil && ctx.Err() != nil) {
		return true
	}
	return s.supervisor != nil && s.supervisor.Halted()
}

// sessionFinalizeOrdered — атомарно под sessionMu (ADR-022): проверка
// отмены и, если отмены нет, захват права фиксации результата. Упорядочена
// с preemptSession под той же блокировкой: отмена до захвата видна
// проверке (позднего running нет); после захвата отмена не выполняется —
// Stop ждёт operationMu и фиксируется после результата. Mutex не удерживается
// через медленный диск: запись running выполняется после освобождения.
func (s *Server) sessionFinalizeOrdered(ctx context.Context) bool {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if s.sessionCurrent != nil {
		s.sessionCurrent.finalizing = true
	}
	return false
}

// failCancelledBeforeStart — отмена принятого Stop до записи намерения
// starting: состояние сеанса не менялось (ложный degraded не создаётся);
// итог фиксируется в журнале как failed с WORKER_START_CANCELLED, ответ —
// BUSY с той же причиной.
func (s *Server) failCancelledBeforeStart(entry map[string]any, id, outcomeMsg string) *protocol.Error {
	reason := sessionFailureMessage(ReasonWorkerStartCancelled)
	status := SessionStopped
	if cur, err := s.store.Load(); err == nil {
		status = normalizeSessionState(connStatus(cur))
	}
	entry["status"] = "failed"
	entry["result"] = map[string]any{
		"operation_id": id, "status": status,
		"reason_code": ReasonWorkerStartCancelled, "reason": reason,
	}
	if err := s.appendJournal(entry); err != nil {
		return &protocol.Error{
			Kind:    protocol.KindOutcomeUnknown,
			Message: outcomeMsg,
			Data: map[string]any{
				"operation_id": id, "reason_code": ReasonWorkerStartCancelled,
				"journal_error": "не удалось записать итог операции",
			},
		}
	}
	return &protocol.Error{
		Kind:    protocol.KindBusy,
		Message: reason,
		Data:    map[string]any{"operation_id": id, "reason_code": ReasonWorkerStartCancelled, "reason": reason},
	}
}

// waitWorkerReady ждёт наблюдённой готовности worker'а: надзор running и
// счётчик подтверждённых Ready не ниже minGen. Отмена — ctx операции или
// остановка сервера; при одновременном истечении тайм-аута и отмене
// побеждает отмена. Второй результат — код причины отказа (пусто при
// готовности).
func (s *Server) waitWorkerReady(ctx context.Context, minGen int64, timeout time.Duration) (bool, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(timeout)
	for {
		if s.stopping() || ctx.Err() != nil {
			return false, ReasonWorkerStartCancelled
		}
		gen := s.workerGen.Load()
		if s.supervisorReady() && gen > 0 && gen >= minGen {
			return true, ""
		}
		if time.Now().After(deadline) {
			return false, ReasonWorkerReadyTimeout
		}
		select {
		case <-s.stopCh:
			return false, ReasonWorkerStartCancelled
		case <-ctx.Done():
			return false, ReasonWorkerStartCancelled
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// restartWorker — перезапуск worker'а через надзор (шов для тестов).
func (s *Server) restartWorker(ctx context.Context) error {
	if s.restartWorkerFn != nil {
		return s.restartWorkerFn(ctx)
	}
	if s.supervisor == nil {
		return errors.New("supervisor: worker не запущен")
	}
	return s.supervisor.RestartContext(ctx)
}

// waitWorker — ожидание готовности worker'а (шов для тестов).
func (s *Server) waitWorker(ctx context.Context, minGen int64, timeout time.Duration) (bool, string) {
	if s.waitWorkerFn != nil {
		return s.waitWorkerFn(ctx, minGen, timeout)
	}
	return s.waitWorkerReady(ctx, minGen, timeout)
}

// recordSessionFailure — общий отказ операции сеанса: degraded, итог failed
// с безопасной причиной. При сбое сохранения состояния или журнала возвращает
// OUTCOME_UNKNOWN с обеими причинами (исходная и сбой записи).
func (s *Server) recordSessionFailure(entry map[string]any, id, reasonCode, outcomeMsg string, finalKind protocol.ErrorKind) *protocol.Error {
	reason := sessionFailureMessage(reasonCode)
	data := map[string]any{"operation_id": id, "reason_code": reasonCode, "reason": reason}
	degraded, derr := s.saveSessionTransition(SessionDegraded, ObsWorkerUnavailable)
	if derr != nil {
		data["state_error"] = "не удалось сохранить итог состояния"
		return &protocol.Error{Kind: protocol.KindOutcomeUnknown, Message: outcomeMsg, Data: data}
	}
	entry["status"] = "failed"
	entry["result"] = map[string]any{
		"operation_id": id, "status": SessionDegraded, "config_rev": degraded.Revision,
		"generation": connGeneration(degraded), "reason_code": reasonCode, "reason": reason,
	}
	if err := s.appendJournal(entry); err != nil {
		data["journal_error"] = "не удалось записать итог операции"
		data["status"] = "pending"
		return &protocol.Error{Kind: protocol.KindOutcomeUnknown, Message: outcomeMsg, Data: data}
	}
	return &protocol.Error{Kind: finalKind, Message: reason, Data: data}
}

// failSessionAttempt — общий отказ start/restart: BUSY с безопасной причиной.
func (s *Server) failSessionAttempt(ctx context.Context, entry map[string]any, id, reasonCode, outcomeMsg string) *protocol.Error {
	// Остановка демона или отмена операции сильнее любой ошибки
	// рестарта/ожидания: код нормализуется здесь, чтобы ответ и журнал совпадали.
	if s.sessionCancelled(ctx) {
		reasonCode = ReasonWorkerStartCancelled
	}
	return s.recordSessionFailure(entry, id, reasonCode, outcomeMsg, protocol.KindBusy)
}

// confirmSessionAttempt — единое подтверждение start/restart: перезапуск
// worker'а, ожидание Ready нового поколения, подтверждение исполнителя и
// отмена. Успех — nil; иначе отказ зафиксирован через failSessionAttempt
// (BUSY для старого клиента, reason_code и безопасный reason для нового).
func (s *Server) confirmSessionAttempt(ctx context.Context, entry map[string]any, id string, beforeGen int64, outcomeMsg string) *protocol.Error {
	if err := s.restartWorker(ctx); err != nil {
		return s.failSessionAttempt(ctx, entry, id, sessionFailureCode(ctx, s, err), outcomeMsg)
	}
	if ready, code := s.waitWorker(ctx, beforeGen+1, sessionConfirmTimeout); !ready {
		if code == "" {
			code = ReasonWorkerReadyTimeout
		}
		return s.failSessionAttempt(ctx, entry, id, code, outcomeMsg)
	}
	// QR07: исполнитель сеанса подтверждается до публикации running.
	if perr := s.confirmSessionExecutor(ctx); perr != nil {
		if s.sessionCancelled(ctx) {
			return s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, outcomeMsg)
		}
		if perr.Kind == protocol.KindOutcomeUnknown {
			if d, ok := perr.Data.(map[string]any); ok {
				d["operation_id"] = id
			} else {
				perr.Data = map[string]any{"operation_id": id}
			}
			return perr
		}
		code := ReasonExecutorStartFailed
		if d, ok := perr.Data.(map[string]any); ok {
			if c, _ := d["reason_code"].(string); c != "" {
				code = c
			}
		}
		return s.failSessionAttempt(ctx, entry, id, code, outcomeMsg)
	}
	if s.sessionCancelled(ctx) {
		return s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, outcomeMsg)
	}
	return nil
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
	if disabled, _ := st.Data["panic_disabled"].(bool); disabled {
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "аварийная остановка активна; требуется panic.resume",
			Data:    map[string]any{"reason_code": ReasonPanicDisabled, "operation_id": id},
		}
	}
	// Переходный сеанс отклоняется до записи журнала/состояния и без эффектов.
	switch current := normalizeSessionState(connStatus(st)); current {
	case SessionStarting:
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "сеанс уже выполняется",
			Data:    map[string]any{"operation_id": id, "status": SessionStarting},
		}
	case SessionStopping:
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "остановка уже выполняется",
			Data:    map[string]any{"operation_id": id, "status": SessionStopping},
		}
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
	missing := missingSessionConfigAfterPending(st)
	decision := session.DecideStart(session.Snapshot{State: normalizeSessionState(connStatus(st)), Generation: connGeneration(st), ConfigMissing: missing}, session.StartCommand{Kind: session.CmdStart}, s.nowFunc())
	if decision.State != SessionStarting {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.start", "digest": digest, "status": "pending"}
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения старта")
	}
	before := s.workerGen.Load()
	// Попытка регистрируется до видимого starting: принятый Stop может
	// отменить попытку с момента регистрации (ADR-022).
	ctx, cleanup := s.beginSessionOp()
	defer cleanup()
	if s.sessionCancelled(ctx) {
		return nil, s.failCancelledBeforeStart(entry, id, "итог старта требует сверки")
	}
	// Намерение: starting с новым поколением сеанса. Поколение записывается
	// в попытку: разрешённый дрейф ревизии Stop привязан к нему.
	savedStart, err := s.saveSessionStart()
	if err != nil {
		return nil, protocol.InternalError("запись старта")
	}
	s.sessionRecordGeneration(connGeneration(savedStart))
	// Подтверждение: единое преобразование start/restart; ошибка рестарта,
	// тайм-аут Ready, отказ остановки старого процесса и отмена различаются
	// кодами причины; сырой текст ошибки не попадает ни в ответ, ни в журнал.
	if perr := s.confirmSessionAttempt(ctx, entry, id, before, "итог старта требует сверки"); perr != nil {
		return nil, perr
	}
	// Публикация running упорядочена с отменой владельцем состояния (ADR-022):
	// атомарная проверка отмены и захват права фиксации под sessionMu.
	if s.runningBarrier != nil {
		s.runningBarrier(ctx, "pre-claim")
	}
	if s.sessionFinalizeOrdered(ctx) {
		return nil, s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, "итог старта требует сверки")
	}
	if s.runningBarrier != nil {
		s.runningBarrier(ctx, "post-claim")
	}
	running, err := s.commitReady(connGeneration(savedStart))
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
	}
	result := map[string]any{
		"operation_id": id, "status": SessionRunning, "config_rev": running.Revision,
		"generation": connGeneration(running), "observation": ObsSupervisorWorker,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.appendJournal(entry); err != nil {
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
	digest := operations.Fingerprint(params)
	// Идемпотентный повтор завершённой операции не отменяет чужой старт.
	if result, perr := s.checkPriorOperation(id, "connection.stop", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	// Заведомо невалидный запрос не должен отменять чужой старт.
	before, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(before) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(before.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, before.Revision))
	}
	beforeRev := int64(before.Revision)
	// Приоритет stop: отменить активный start/restart до ожидания operationMu.
	// Если Start уже захватил право фиксации, отмена не выполняется — Stop
	// ждёт operationMu и завершается после результата (ADR-022).
	preempted, preGen := s.preemptSession()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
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
		// Только дрейф от отменённой нами попытки того же поколения
		// (starting -> degraded): привязка к ID попытки через поколение.
		drift := preempted && int64(st.Revision) == beforeRev+1 &&
			int64(expected) == beforeRev && int64(connGeneration(st)) == preGen
		if !drift {
			return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
		}
	}
	current := normalizeSessionState(connStatus(st))
	// Ветка решения — чистая модель (M02): stopping → OUTCOME_UNKNOWN
	// (незавершённая остановка не завершённый результат, в журнал не пишем);
	// stopped → already; прочие состояния — остановка продолжается.
	switch session.DecideStop(current).Branch {
	case session.StopUnknown:
		return nil, &protocol.Error{
			Kind:    protocol.KindOutcomeUnknown,
			Message: "остановка ещё выполняется",
			Data:    map[string]any{"operation_id": id, "status": SessionStopping},
		}
	case session.StopAlready:
		// Повторная команда не завершает незаконченный переход.
		return s.recordUnchanged(id, "connection.stop", digest, current, st.Revision)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.stop", "digest": digest, "status": "pending"}
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения остановки")
	}
	// Остановка: running/degraded/starting/recovery -> stopping -> stopped.
	if _, err := s.saveSessionTransition(SessionStopping, ObsClientStop); err != nil {
		return nil, protocol.InternalError("запись остановки")
	}
	// QR07: остановка ждёт выхода собственного процесса исполнителя.
	// R05: неопределённый итог — stopping -> degraded; stopped и удаление
	// маркера не публикуются, неопределённость передана контрактом.
	if err := s.stopSessionExecutor(); err != nil {
		return nil, s.recordSessionFailure(entry, id, ReasonExecutorStopFailed, "итог остановки требует сверки", protocol.KindOutcomeUnknown)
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
	if err := s.appendJournal(entry); err != nil {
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
	if disabled, _ := st.Data["panic_disabled"].(bool); disabled {
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "аварийная остановка активна; требуется panic.resume",
			Data:    map[string]any{"reason_code": ReasonPanicDisabled, "operation_id": id},
		}
	}
	// Переходный сеанс отклоняется до записи журнала/состояния и без эффектов.
	switch current := normalizeSessionState(connStatus(st)); current {
	case SessionStarting:
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "сеанс уже выполняется",
			Data:    map[string]any{"operation_id": id, "status": SessionStarting},
		}
	case SessionStopping:
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "остановка уже выполняется",
			Data:    map[string]any{"operation_id": id, "status": SessionStopping},
		}
	}
	if !s.supervisorReady() {
		return nil, protocol.NewError(protocol.KindBusy, "исполнитель не готов")
	}
	missing := missingSessionConfigAfterPending(st)
	decision := session.DecideStart(session.Snapshot{State: normalizeSessionState(connStatus(st)), Generation: connGeneration(st), ConfigMissing: missing}, session.StartCommand{Kind: session.CmdRestart}, s.nowFunc())
	if decision.State != SessionStarting {
		return nil, missingConfigError(missing)
	}
	entry := map[string]any{"operation_id": id, "method": "connection.restart", "digest": digest, "status": "pending"}
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения перезапуска")
	}
	before := s.workerGen.Load()
	// QR07: прежнее поколение исполнителя выходит до запуска нового —
	// два активных поколения не допускаются. R05: при неподтверждённом
	// выходе первого новое поколение не запускается.
	if err := s.stopSessionExecutor(); err != nil {
		return nil, s.recordSessionFailure(entry, id, ReasonExecutorStopFailed, "итог перезапуска требует сверки", protocol.KindOutcomeUnknown)
	}
	// Попытка регистрируется до видимого starting (ADR-022).
	ctx, cleanup := s.beginSessionOp()
	defer cleanup()
	if s.sessionCancelled(ctx) {
		return nil, s.failCancelledBeforeStart(entry, id, "итог перезапуска требует сверки")
	}
	savedStart, err := s.saveSessionStart()
	if err != nil {
		return nil, protocol.InternalError("запись перезапуска")
	}
	s.sessionRecordGeneration(connGeneration(savedStart))
	// Новая генерация: единое преобразование start/restart; ошибка рестарта,
	// тайм-аут Ready, отказ остановки старого процесса и отмена различаются
	// кодами причины; сырой текст ошибки не попадает ни в ответ, ни в журнал.
	if perr := s.confirmSessionAttempt(ctx, entry, id, before, "итог перезапуска требует сверки"); perr != nil {
		return nil, perr
	}
	// Публикация running упорядочена с отменой владельцем состояния (ADR-022):
	// атомарная проверка отмены и захват права фиксации под sessionMu.
	if s.runningBarrier != nil {
		s.runningBarrier(ctx, "pre-claim")
	}
	if s.sessionFinalizeOrdered(ctx) {
		return nil, s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, "итог перезапуска требует сверки")
	}
	if s.runningBarrier != nil {
		s.runningBarrier(ctx, "post-claim")
	}
	saved, err := s.commitReady(connGeneration(savedStart))
	if err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
	}
	result := map[string]any{
		"operation_id": id, "status": SessionRunning, "config_rev": saved.Revision,
		"generation": connGeneration(saved), "observation": ObsSupervisorWorker,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог перезапуска требует сверки")
	}
	return result, nil
}

// handlePanicDisableAll — аварийная остановка (Q4-H05, DS4-04): доступна в
// любом состоянии сеанса и при обслуживании (update_transaction не блокирует).
// Останавливает только собственные объекты ядра: надзор worker'а (ручная
// остановка исключает автоперезапуск), активные задания очереди и сеанс.
// Чужие поля состояния не изменяются. Немедленное прекращение работы
// отделено от долговременной фиксации: отказ журнала не отменяет очистку,
// защитный флаг panic_disabled пишется независимо, если хранилище доступно.
// Ответ содержит operation_id и списки completed, skipped, uncertain,
// failed; при неопределённом итоге worker'а состояние сеанса не
// подменяется, запись журнала остаётся pending — повтор с новым
// operation_id обрабатывает остаток (Halt идемпотентен). Неопределённый
// итог сообщается OUTCOME_UNKNOWN с ошибкой журнала/состояния и признаком
// сохранения блокировки; при невозможности записи гарантия после
// перезапуска отсутствует. Фиктивный completed не добавляется.
func (s *Server) handlePanicDisableAll(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	digest := operations.Fingerprint(params)
	// Идемпотентный повтор завершённой операции не трогает надзор/сеанс.
	if result, perr := s.checkPriorOperation(id, "panic.disable_all", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	// Приоритет panic: отменить активный start/restart и остановить надзор до
	// ожидания operationMu, чтобы RestartContext вернулся сразу.
	s.preemptSession()
	if s.supervisor != nil {
		s.supervisor.Halt()
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if result, perr := s.checkPriorOperation(id, "panic.disable_all", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "panic.disable_all", "digest": digest, "status": "pending"}
	// Отказ фиксации намерения не отменяет немедленное прекращение работы:
	// очистка и фиксация выполняются, итог сообщается через OUTCOME_UNKNOWN.
	journalIntentFailed := false
	if err := s.appendJournal(entry); err != nil {
		journalIntentFailed = true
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
		if !s.supervisorLoopActive() {
			// Цикла нет (например, старт с сохранённым panic_disabled):
			// надзор уже halted/stopped — nil-канал не ждём.
			if s.supervisor.State() == supervisor.StateStopped {
				supervisorState = "halted"
				completed = append(completed, "worker_supervisor")
			} else {
				uncertain = append(uncertain, "worker_supervisor")
			}
		} else if s.supDone != nil {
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
	// 3. Долговременная фиксация: защитный флаг пишется независимо от итога
	// очистки и журнала, если хранилище доступно; состояние сеанса
	// подтверждается только без uncertain — без фиктивного stopped.
	// Чужие ключи state.Data не трогаем.
	flagPersisted := false
	stateErr := false
	sessionAction := "completed"
	saved, err := s.store.Save(func(st2 *storage.State) {
		st2.Data["panic_disabled"] = true
		if len(uncertain) == 0 {
			conn := connMap(st2)
			if conn["status"] == SessionStopped {
				sessionAction = "skipped"
			}
			conn["status"], conn["observation"] = session.DecidePanic(connStatus(st2))
			if _, ok := conn["generation"]; !ok {
				conn["generation"] = 0
			}
		}
	})
	if err != nil {
		stateErr = true
	} else {
		flagPersisted = true
		if sessionAction == "skipped" {
			skipped = append(skipped, "session")
		} else {
			completed = append(completed, "session")
		}
	}
	// 4. Отчёт: OUTCOME_UNKNOWN с operation_id, подтверждёнными действиями,
	// ошибкой журнала и признаком сохранения блокировки; при невозможности
	// записи гарантия после перезапуска отсутствует.
	if len(uncertain) > 0 || journalIntentFailed || stateErr {
		data := map[string]any{
			"operation_id":             id,
			"completed":                completed,
			"skipped":                  skipped,
			"uncertain":                uncertain,
			"failed":                   failed,
			"panic_disabled_persisted": flagPersisted,
		}
		if journalIntentFailed {
			data["journal_error"] = "не удалось записать намерение операции"
		}
		if stateErr {
			data["state_error"] = "не удалось сохранить итог состояния"
		}
		msg := "итог аварийной остановки требует сверки"
		if len(uncertain) > 0 {
			msg = "остановка worker не подтверждена"
		}
		if !flagPersisted {
			msg = "аварийная остановка не сохранена; после перезапуска гарантия отсутствует"
		}
		return nil, &protocol.Error{Kind: protocol.KindOutcomeUnknown, Message: msg, Data: data}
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
	if err := s.appendJournal(entry); err != nil {
		return nil, &protocol.Error{
			Kind:    protocol.KindOutcomeUnknown,
			Message: "итог аварийной остановки требует сверки",
			Data: map[string]any{
				"operation_id":             id,
				"completed":                completed,
				"skipped":                  skipped,
				"uncertain":                uncertain,
				"failed":                   failed,
				"journal_error":            "не удалось записать итог операции",
				"panic_disabled_persisted": flagPersisted,
			},
		}
	}
	return result, nil
}

// handlePanicResume — явное идемпотентное возобновление после аварийной
// остановки: снимает сохранённый panic_disabled и возобновляет надзор
// worker'а. Повтор того же operation_id возвращает сохранённый результат.
func (s *Server) handlePanicResume(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "panic.resume", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "panic.resume", "digest": digest, "status": "pending"}
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения возобновления")
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	panicDisabled, _ := st.Data["panic_disabled"].(bool)
	sup := s.supervisor
	// Уже активный надзор без флага аварийной остановки: идемпотентный ответ
	// без перезапуска и без лишней записи состояния.
	if !panicDisabled && sup != nil && !sup.Halted() && sup.State() == supervisor.StateRunning {
		result := map[string]any{
			"operation_id": id, "panic_disabled": false, "resumed": false,
			"already": true, "supervisor": "running", "config_rev": st.Revision,
		}
		entry["status"] = "completed"
		entry["result"] = result
		if err := s.appendJournal(entry); err != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог panic.resume требует сверки")
		}
		return result, nil
	}
	// Прежний halted-цикл надзора должен завершиться до Resume/нового Run.
	if sup != nil && sup.Halted() && s.supervisorLoopActive() {
		if s.supCancel != nil {
			s.supCancel()
		}
		select {
		case <-s.supDone:
		case <-time.After(sessionConfirmTimeout):
			return nil, &protocol.Error{
				Kind:    protocol.KindOutcomeUnknown,
				Message: "надзор worker не подтвердил остановку; требуется сверка",
				Data:    map[string]any{"operation_id": id, "supervisor": "stopping", "panic_disabled": panicDisabled},
			}
		}
	}
	configRev := st.Revision
	if panicDisabled {
		saved, uerr := s.store.Update(func(st2 *storage.State) (bool, error) {
			if st2.Data["panic_disabled"] == true {
				st2.Data["panic_disabled"] = false
				return true, nil
			}
			return false, nil
		})
		if uerr != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "снятие аварийной остановки требует сверки")
		}
		configRev = saved.Revision
	}
	if err := s.ensureSupervisor(); err != nil {
		return nil, &protocol.Error{
			Kind:    protocol.KindOutcomeUnknown,
			Message: "надзор worker не подготовлен; требуется сверка",
			Data:    map[string]any{"operation_id": id, "panic_disabled": false, "config_rev": configRev},
		}
	}
	sup = s.supervisor
	if sup.Halted() {
		sup.Resume()
	}
	if !s.supervisorLoopActive() {
		s.runSupervisor()
	}
	deadline := time.Now().Add(sessionConfirmTimeout)
	for !s.supervisorReady() {
		if s.stopping() {
			return nil, &protocol.Error{
				Kind:    protocol.KindOutcomeUnknown,
				Message: "возобновление worker отменено остановкой демона",
				Data: map[string]any{
					"operation_id": id, "panic_disabled": false,
					"supervisor": "starting", "config_rev": configRev,
				},
			}
		}
		if time.Now().After(deadline) {
			return nil, &protocol.Error{
				Kind:    protocol.KindOutcomeUnknown,
				Message: "надзор worker не подтвердил готовность; требуется сверка",
				Data: map[string]any{
					"operation_id": id, "panic_disabled": false,
					"supervisor": "starting", "config_rev": configRev,
					"reason_code": ReasonWorkerReadyTimeout,
				},
			}
		}
		select {
		case <-s.stopCh:
		case <-time.After(10 * time.Millisecond):
		}
	}
	result := map[string]any{
		"operation_id": id, "panic_disabled": false, "resumed": true,
		"supervisor": "running", "config_rev": configRev,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.appendJournal(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог panic.resume требует сверки")
	}
	return result, nil
}

func staleRevisionMsg(expected int64, actual int) string {
	return "ревизия настроек: ожидается " + strconv.FormatInt(expected, 10) +
		", фактическая " + strconv.Itoa(actual)
}

func (s *Server) recordUnchanged(id, method, digest, status string, rev int) (map[string]any, *protocol.Error) {
	result := map[string]any{"operation_id": id, "status": status, "already": true, "config_rev": rev}
	if err := s.appendJournal(map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "completed", "result": result}); err != nil {
		return nil, protocol.InternalError("запись результата операции")
	}
	return result, nil
}

// commitReady checks the attempt against the durable generation inside the
// same storage transaction that publishes running.
func (s *Server) commitReady(generation int) (*storage.State, error) {
	return s.store.Update(func(st *storage.State) (bool, error) {
		snap := session.Snapshot{State: normalizeSessionState(connStatus(st)), Generation: connGeneration(st)}
		d := session.DecideStart(snap, session.StartCommand{Kind: session.ObsWorkerReady, ObsGen: generation}, s.nowFunc())
		if d.State != SessionRunning {
			return false, errors.New("stale session confirmation")
		}
		err := transitionSession(st, d.State, ObsSupervisorWorker)
		return err == nil, err
	})
}
