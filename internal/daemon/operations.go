package daemon

import (
	"errors"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// checkPriorOperation — проверка журнала по operation_id (Q4-D03):
// nil — записи нет (можно выполнять); result — повтор завершённой
// операции (тот же результат); иначе ошибка: иной отпечаток —
// OPERATION_CONFLICT, намерение без итога — OUTCOME_UNKNOWN.
// Вызывается под operationMu.
func (s *Server) checkPriorOperation(id, method, digest string) (map[string]any, *protocol.Error) {
	prior, err := s.journal.FindOperation(id)
	if err != nil {
		return nil, protocol.InternalError("чтение журнала операций")
	}
	if prior == nil {
		return nil, nil
	}
	if prior["method"] != method || prior["digest"] != digest {
		return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
	}
	if result, ok := prior["result"].(map[string]any); ok && prior["status"] == "completed" {
		return result, nil
	}
	if prior["status"] == "conflict" {
		return nil, protocol.NewError(protocol.KindOperationConflict, "операция завершилась конфликтом")
	}
	if prior["status"] == "failed" {
		// Детерминированный отказ с записанным итогом (DS4-01): повтор того же
		// operation_id не переигрывает операцию и не выглядит неизвестным итогом.
		// Безопасная причина отказа (reason_code/reason) сохраняется в повторе.
		if result, ok := prior["result"].(map[string]any); ok {
			if code, _ := result["reason_code"].(string); code != "" {
				data := map[string]any{"reason_code": code, "operation_id": id}
				msg := "операция завершилась неуспешно; нужен новый operation_id"
				if reason, _ := result["reason"].(string); reason != "" {
					data["reason"] = reason
					msg = reason
				}
				// Безопасная стадия отказа (например, EXECUTOR_START_FAILED)
				// переживает идемпотентный повтор операции.
				if stage, _ := result["stage"].(string); ValidExecutorStartStage(stage) && stage != ExecutorStageCapabilityMissing {
					data["stage"] = stage
				}
				return nil, &protocol.Error{Kind: protocol.KindBusy, Message: msg, Data: data}
			}
		}
		return nil, protocol.NewError(protocol.KindBusy, "операция завершилась неуспешно; нужен новый operation_id")
	}
	// Намерение зафиксировано, итог неизвестен (авария между записями):
	// отсутствующие сведения не выдумываем — причина UNKNOWN.
	return nil, &protocol.Error{
		Kind:    protocol.KindOutcomeUnknown,
		Message: "итог операции требует сверки",
		Data:    map[string]any{"operation_id": id, "status": "pending", "reason_code": ReasonUnknown},
	}
}

// Операция отмены и её результат принадлежат профилю. Удерживаем блокировку
// от проверки ключа до фиксации результата, включая одновременные повторы.
func (s *Server) handleJobsCancel(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	jobID, _ := params["job_id"].(string)
	if id == "" || jobID == "" {
		return nil, protocol.InvalidParams("нужны operation_id и job_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "jobs.cancel", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if _, _, _, ok := s.jobsQueue.Get(jobID); !ok {
		return nil, protocol.InvalidParams("неизвестное задание")
	}
	entry := map[string]any{"operation_id": id, "method": "jobs.cancel", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения отмены")
	}
	cancelErr := s.jobsQueue.Cancel(jobID)
	result := map[string]any{"job_id": jobID, "cancel_requested": true}
	switch {
	case cancelErr == nil:
		entry["status"] = "completed"
		entry["result"] = result
	case errors.Is(cancelErr, jobs.ErrIrreversible):
		entry["status"] = "conflict"
	default:
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "состояние задания изменилось")
	}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "не удалось записать результат отмены")
	}
	if cancelErr != nil {
		return nil, protocol.NewError(protocol.KindOperationConflict, "задание нельзя отменить")
	}
	return result, nil
}

func (s *Server) handleOperationsGet(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	rec, err := s.journal.FindOperation(id)
	if err != nil {
		return nil, protocol.InternalError("чтение журнала операций")
	}
	if rec == nil {
		return map[string]any{"operation_id": id, "status": "unknown", "result": nil}, nil
	}
	return map[string]any{"operation_id": id, "method": rec["method"], "status": rec["status"], "result": rec["result"]}, nil
}
