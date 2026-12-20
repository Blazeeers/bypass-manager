package daemon

import (
	"context"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// handleDRouteInstall/handleDRouteUninstall — установка/снятие Droute
// (P1.5.2; mutate, operation_id). Адаптер DRouteController Windows-only;
// не подключён (nil) — FEATURE_UNAVAILABLE. Перезапуск Discord — не
// автоматически (открытый вопрос P2: типизированная операция с проверкой
// владельца процесса).
func (s *Server) handleDRouteInstall(params map[string]any) (map[string]any, *protocol.Error) {
	return s.drouteOp(params, "droute.install", func(c DRouteController) error { return c.Install(context.Background()) }, "установка Droute")
}

func (s *Server) handleDRouteUninstall(params map[string]any) (map[string]any, *protocol.Error) {
	return s.drouteOp(params, "droute.uninstall", func(c DRouteController) error { return c.Uninstall(context.Background()) }, "снятие Droute")
}

func (s *Server) drouteOp(params map[string]any, method string, op func(DRouteController) error, what string) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	dr := s.drouteController()
	if dr == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "адаптер Droute не подключён")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, method, digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if err := op(dr); err != nil {
		return nil, protocol.InternalError(what + ": " + err.Error())
	}
	result := map[string]any{"applied": true}
	entry := map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "completed", "result": result}
	_ = s.journal.Append(entry)
	s.bus.Publish("droute.changed", result)
	return result, nil
}
