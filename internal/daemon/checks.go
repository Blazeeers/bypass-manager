package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/worker"
)

// checksTimeoutMs — предел одной proбы в задании checks.run (лимит
// типизированного задания диагностики, Q4-R02).
const checksTimeoutMs = 5000

// checksRunFunc — исполнитель одной пробы: задание worker-протокола →
// отчёт. По умолчанию — worker-роль этого же бинарника (одноразовый
// Runner, ADR-017); тесты инъектируют фиктивный исполнитель.
type checksRunFunc func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error)

// SetChecksRun инъектирует исполнитель проверок (до Submit).
func (s *Server) SetChecksRun(fn checksRunFunc) { s.checksRun = fn }

func (s *Server) defaultChecksRun(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("worker: бинарник: %w", err)
	}
	runner := worker.NewRunner(worker.Options{
		BinPath: exe, BinArgs: []string{"worker"}, Generation: 1,
	})
	rep, err := runner.Run(ctx, launchID, task)
	if err != nil {
		return nil, err
	}
	return rep.Data, nil
}

// handleChecksRun — сквозной запуск (Q4-R03): намерение фиксируется в
// журнале до Submit, задание принимается реальной очередью (та же, что
// jobs.list/get/cancel), исполнитель — worker-процесс с типизированной
// диагностикой. Повтор с тем же operation_id и тем же отпечатком не
// создаёт вторую работу; иной отпечаток — OPERATION_CONFLICT.
func (s *Server) handleChecksRun(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	targets, perr := validateCheckTargets(params["targets"])
	if perr != nil {
		return nil, perr
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	prior, err := s.journal.FindOperation(id)
	if err != nil {
		return nil, protocol.InternalError("чтение журнала операций")
	}
	if prior != nil {
		if prior["method"] != "checks.run" || prior["digest"] != digest {
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		if result, ok := prior["result"].(map[string]any); ok && prior["status"] == "completed" {
			return result, nil
		}
		// Намерение зафиксировано, итог неизвестен (авария между записями).
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	if s.checksRun == nil {
		s.checksRun = s.defaultChecksRun
	}
	run := s.checksRun
	entry := map[string]any{"operation_id": id, "method": "checks.run", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения задания")
	}
	jobID, serr := s.jobsQueue.Submit("checks", func(ctx context.Context, j *jobs.Job) error {
		results := make([]any, 0, len(targets))
		for i, target := range targets {
			task := map[string]any{"v": 1, "kind": "probe", "target": target, "timeout_ms": checksTimeoutMs}
			data, err := run(ctx, j.ID+":"+target, task)
			if err != nil {
				return err
			}
			results = append(results, data)
			j.ReportProgress(i+1, len(targets))
		}
		j.SetResult(map[string]any{"results": results})
		return nil
	})
	if serr != nil {
		if errors.Is(serr, jobs.ErrBusy) {
			return nil, protocol.NewError(protocol.KindBusy, "очередь заданий переполнена")
		}
		return nil, protocol.InternalError("приём задания")
	}
	result := map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		// Задание принято, но итог не записан: повтор не вслепую.
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	return result, nil
}

// validateCheckTargets — допустимые цели: непустой массив строк, каждая —
// URL http/https с хостом. Прочее — INVALID_PARAMS.
func validateCheckTargets(raw any) ([]string, *protocol.Error) {
	if raw == nil {
		return nil, protocol.InvalidParams("нужен список targets")
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, protocol.InvalidParams("targets: массив строк")
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		t, ok := item.(string)
		if !ok {
			return nil, protocol.InvalidParams("targets: элемент неверного типа")
		}
		u, err := url.Parse(t)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, protocol.InvalidParams("targets: разрешены только URL http/https с хостом")
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, protocol.InvalidParams("targets: пустой список")
	}
	return out, nil
}
