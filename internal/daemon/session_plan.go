package daemon

import (
	"context"
	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Caller owns operationMu. Only the model selects the sequence. Worker
// readiness and durable generation ownership are separate commit barriers.
func (s *Server) executeSessionPlan(d session.Decision, id, digest, method, label string, resume bool) (map[string]any, *protocol.Error) {
	if d.State != session.Starting || d.Journal != "pending" {
		return nil, protocol.NewError(protocol.KindBusy, "запуск отклонён моделью")
	}
	entry := map[string]any{"operation_id": id, "method": method, "digest": digest, "status": d.Journal}
	unknown := "итог " + label + " требует сверки"
	var before int64
	var ctx context.Context
	var result map[string]any
	var generation int
	for _, intent := range d.Intents {
		switch intent {
		case session.IntentSaveIntent:
			if err := s.appendJournal(entry); err != nil {
				return nil, protocol.InternalError("фиксация намерения " + label)
			}
			before = s.workerGen.Load()
		case session.IntentStopExecutor:
			if err := s.stopSessionExecutor(); err != nil {
				return nil, s.recordSessionFailure(entry, id, ReasonExecutorStopFailed, unknown, protocol.KindOutcomeUnknown)
			}
		case session.IntentSpawnWorker:
			var cleanup func()
			ctx, cleanup = s.beginSessionOp()
			defer cleanup()
			if s.sessionCancelled(ctx) {
				failure := s.failCancelledBeforeStart(entry, id, unknown)
				if resume {
					return nil, nil
				}
				return nil, failure
			}
			saved, err := s.saveSessionStart()
			if err != nil {
				return nil, protocol.InternalError("запись " + label)
			}
			generation = connGeneration(saved)
			s.sessionRecordGeneration(generation)
			if err := s.restartWorker(ctx); err != nil {
				return nil, s.failSessionAttempt(ctx, entry, id, sessionFailureCode(ctx, s, err), unknown)
			}
		case session.IntentConfirmReady:
			if e := s.confirmSessionAttempt(ctx, entry, id, before, unknown); e != nil {
				return nil, e
			}
		case session.IntentSaveRunning:
			if s.runningBarrier != nil {
				s.runningBarrier(ctx, "pre-claim")
			}
			if s.sessionFinalizeOrdered(ctx) {
				return nil, s.failSessionAttempt(ctx, entry, id, ReasonWorkerStartCancelled, unknown)
			}
			if s.runningBarrier != nil {
				s.runningBarrier(ctx, "post-claim")
			}
			saved, err := s.commitReady(generation)
			if err != nil {
				return nil, protocol.NewError(protocol.KindOutcomeUnknown, unknown)
			}
			result = map[string]any{"operation_id": id, "status": SessionRunning, "config_rev": saved.Revision, "generation": connGeneration(saved), "observation": ObsSupervisorWorker}
		case session.IntentJournalDone:
			if result == nil {
				return nil, protocol.InternalError("нет подтверждения сеанса")
			}
			entry["status"] = "completed"
			entry["result"] = result
			if err := s.appendJournal(entry); err != nil {
				return nil, protocol.NewError(protocol.KindOutcomeUnknown, unknown)
			}
			return result, nil
		default:
			return nil, protocol.InternalError("неизвестный шаг модели")
		}
	}
	return nil, protocol.InternalError("неполное решение модели")
}
