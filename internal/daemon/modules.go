package daemon

// Обработчики modules.* (M06): каталог модулей демона через локальный реестр
// (internal/modulestore). Чтение (list/get/plan) — без запуска процесса;
// мутации (enable/disable) — идемпотентны по operation_id (журнал операций),
// публикуют module.changed/module.failed. Статус каталога: absent (нет в
// реестре), disabled (отключён), incompatible (платформа не совпадает),
// ready (установлен и совместим).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// moduleSummary — публичная сводка модуля: версия, платформа, возможности,
// зависимости, включение, фактическое состояние и причина.
func moduleSummary(e modulestore.Entry) map[string]any {
	m := e.Manifest
	enabled := e.State == modulestore.StateInstalled
	out := map[string]any{
		"id":       m.ID,
		"version":  m.Version,
		"kind":     m.Kind,
		"os":       m.OS,
		"arch":     m.Arch,
		"provides": m.Provides,
		"requires": m.Requires,
		"enabled":  enabled,
		"source":   e.Source,
		"revision": e.Revision,
	}
	out["process_status"] = "unobserved"
	status := "ready"
	switch {
	case m.ModuleAPI != 1 || m.HostAPI.Min > protocol.APIVersion || m.HostAPI.Max < protocol.APIVersion:
		status = "incompatible"
		out["reason"] = "версия API модуля несовместима"
	case m.OS != runtime.GOOS || m.Arch != runtime.GOARCH:
		status = "incompatible"
		out["reason"] = fmt.Sprintf("платформа %s/%s не совпадает с хостом %s/%s",
			m.OS, m.Arch, runtime.GOOS, runtime.GOARCH)
	case !enabled:
		status = "disabled"
	}
	out["status"] = status
	out["restart_required"] = false // каталог: чтение без запуска
	return out
}

// handleModulesList — каталог установленных модулей (чтение без запуска).
func (s *Server) handleModulesList(params map[string]any) (map[string]any, *protocol.Error) {
	entries, err := s.moduleStore.List()
	if err != nil {
		return nil, protocol.InternalError("реестр модулей: " + err.Error())
	}
	items := make([]any, 0, len(entries))
	for _, e := range entries {
		items = append(items, s.observedModule(e))
	}
	return map[string]any{"modules": items, "count": len(items)}, nil
}

// handleModulesGet — один модуль по ID; отсутствующий модуль — INVALID_PARAMS
// (статус absent).
func (s *Server) handleModulesGet(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["module_id"].(string)
	e, err := s.moduleStore.Get(id)
	if err != nil {
		return nil, protocol.InvalidParams("модуль не установлен: " + id)
	}
	return s.observedModule(e), nil
}

// handleModulesPlan — предпросмотр изменения без эффектов: состояние модулей и
// доступные действия; контрольная сумма плана детерминирована (сортировка ID).
func (s *Server) handleModulesPlan(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["module_id"].(string)
	entries, err := s.moduleStore.List()
	if err != nil {
		return nil, protocol.InternalError("реестр модулей: " + err.Error())
	}
	// Версия набора — детерминированный отпечаток всех установленных модулей
	// (id:version, сортировка по ID из List).
	var setSb strings.Builder
	for _, e := range entries {
		raw, _ := e.Manifest.Canonical()
		fmt.Fprintf(&setSb, "%x:%d:%s;", sha256.Sum256(raw), e.Revision, e.State)
	}
	setSum := sha256.Sum256([]byte(setSb.String()))
	var planned []any
	var sb strings.Builder
	for _, e := range entries {
		if id != "" && e.Manifest.ID != id {
			continue
		}
		sum := moduleSummary(e)
		action := "none"
		if status, _ := sum["status"].(string); status == "disabled" {
			action = "enable"
		}
		var size int64
		for _, f := range e.Manifest.Files {
			size += f.Size
		}
		resolved, resolveErr := modulestore.CheckSet(entries, e.Manifest, true)
		order := []string{}
		for _, m := range resolved.StartOrder {
			order = append(order, m.ID)
		}
		planned = append(planned, map[string]any{"can_enable": resolveErr == nil, "start_order": order,
			"id": e.Manifest.ID, "action": action, "status": sum["status"],
			"revision": e.Revision, "requires": e.Manifest.Requires, "size": size, "conflicts": e.Manifest.Conflicts, "permissions": e.Manifest.Permissions,
		})
		fmt.Fprintf(&sb, "%s:%s;", e.Manifest.ID, action)
	}
	digest := sha256.Sum256(append(setSum[:], []byte(sb.String())...))
	return map[string]any{
		"plan": planned, "checksum": hex.EncodeToString(digest[:]),
		"effects": false, "set_version": hex.EncodeToString(setSum[:]),
	}, nil
}

// handleModulesEnable — включить модуль (идемпотентно по operation_id).
func (s *Server) handleModulesEnable(params map[string]any) (map[string]any, *protocol.Error) {
	return s.moduleSetState(params, "modules.enable", true)
}

// handleModulesDisable — отключить модуль (идемпотентно по operation_id).
func (s *Server) handleModulesDisable(params map[string]any) (map[string]any, *protocol.Error) {
	return s.moduleSetState(params, "modules.disable", false)
}

// moduleSetState — общее ядро enable/disable: проверка журнала, существование
// модуля (до записи намерения — отсутствующий модуль не создаёт побочных
// эффектов), запись намерения/итога, публикация события.
func (s *Server) moduleSetState(params map[string]any, method string, enable bool) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	moduleID, _ := params["module_id"].(string)
	if id == "" || moduleID == "" {
		return nil, protocol.InvalidParams("нужны operation_id и module_id")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, method, digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	e, err := s.moduleStore.Get(moduleID)
	if err != nil {
		return nil, protocol.InvalidParams("модуль не установлен: " + moduleID)
	}
	// Ожидаемая ревизия: расхождение с текущей — STALE_REVISION до записи
	// намерения (устаревший план не создаёт побочных эффектов).
	if raw, present := params["expected_revision"]; present {
		num, ok := raw.(json.Number)
		if !ok {
			return nil, protocol.InvalidParams("expected_revision: требуется integer")
		}
		exp, parseErr := num.Int64()
		if parseErr != nil || exp < 0 {
			return nil, protocol.InvalidParams("expected_revision: требуется неотрицательное целое")
		}
		if exp != int64(e.Revision) {
			return nil, protocol.NewError(protocol.KindStaleRevision,
				fmt.Sprintf("ревизия модуля %s: текущая %d, запрошена %d", moduleID, e.Revision, exp))
		}
	}
	if !enable && s.moduleInUse(moduleID) {
		return nil, protocol.NewError(protocol.KindBusy, "остановите активный сеанс перед отключением движка")
	}
	entries, err := s.moduleStore.List()
	if err != nil {
		return nil, protocol.InternalError("чтение реестра")
	}
	if _, err = modulestore.CheckSet(entries, e.Manifest, enable); err != nil {
		return nil, protocol.NewError(protocol.KindBusy, "несовместимые зависимости или платформа")
	}
	entry := map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения операции модуля")
	}
	err = s.moduleStore.SetEnabledAt(moduleID, enable, e.Revision)
	if errors.Is(err, modulestore.ErrPublished) {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка состояния модуля")
	}
	if err != nil {
		kind := protocol.KindBusy
		if errors.Is(err, modulestore.ErrRevision) {
			kind = protocol.KindStaleRevision
		}
		entry["status"] = "failed"
		entry["result"] = map[string]any{"reason_code": "MODULE_OP_FAILED", "reason": "изменение состояния отклонено"}
		if err := s.journal.Append(entry); err != nil {
			return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка журнала")
		}
		s.bus.Publish("module.failed", map[string]any{"module_id": moduleID, "reason": "изменение состояния отклонено"})
		return nil, protocol.NewError(kind, "изменение состояния отклонено")
	}
	e.Revision++
	e.State = modulestore.StateDisabled
	if enable {
		e.State = modulestore.StateInstalled
	}
	result := map[string]any{"operation_id": id, "module_id": moduleID, "module": s.observedModule(e)}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог операции модуля требует сверки")
	}
	s.bus.Publish("module.changed", map[string]any{"module_id": moduleID, "enabled": enable})
	return result, nil
}

func (s *Server) moduleInUse(id string) bool {
	if id != "xray" && id != "sing-box" {
		return false
	}
	if ex := s.currentExecutor(); ex != nil {
		st := ex.Status()
		return st.Running && st.Engine == id
	}
	return false
}

func (s *Server) observedModule(e modulestore.Entry) map[string]any {
	out := moduleSummary(e)
	if e.Manifest.ID == "xray" || e.Manifest.ID == "sing-box" {
		out["process_status"] = "idle"
		if s.moduleInUse(e.Manifest.ID) {
			out["process_status"] = "running"
		}
	}
	return out
}
