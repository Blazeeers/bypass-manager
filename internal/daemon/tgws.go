package daemon

import (
	"context"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// handleTgwsRestart — перезапуск tg-ws-proxy (P1.5.1; mutate,
// operation_id). Адаптер TgwsController не подключён — FEATURE_UNAVAILABLE
// (порт из §3.5; реализация — Qwen/платформа).
func (s *Server) handleTgwsRestart(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	tgws := s.tgwsController()
	if tgws == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер tg-ws-proxy не подключён")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "tgws.restart", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if err := tgws.Restart(context.Background()); err != nil {
		return nil, protocol.InternalError("перезапуск tg-ws-proxy: " + err.Error())
	}
	result := map[string]any{"restarted": true}
	entry := map[string]any{"operation_id": id, "method": "tgws.restart", "digest": digest, "status": "completed", "result": result}
	_ = s.journal.Append(entry)
	s.bus.Publish("tgws.changed", map[string]any{"restarted": true})
	return result, nil
}
