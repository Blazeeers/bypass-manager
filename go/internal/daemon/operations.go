package daemon

import (
	"errors"

	"github.com/Blazeeers/bypass-manager/go/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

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
	prior, err := s.journal.FindOperation(id)
	if err != nil {
		return nil, protocol.InternalError("чтение журнала операций")
	}
	if prior != nil {
		if prior["method"] != "jobs.cancel" || prior["digest"] != digest {
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		if result, ok := prior["result"].(map[string]any); ok && prior["status"] == "completed" {
			return result, nil
		}
		if prior["status"] == "conflict" {
			return nil, protocol.NewError(protocol.KindOperationConflict, "задание нельзя отменить")
		}
		// После перезапуска номер задания может быть выдан повторно.
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог отмены требует сверки")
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
