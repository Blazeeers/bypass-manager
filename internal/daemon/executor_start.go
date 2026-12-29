package daemon

import (
	"errors"
	"strings"
)

// Безопасные коды стадии отказа запуска исполнителя (не сырой текст
// ошибки): попадают в Data ошибки connection.start (поле stage), журнал
// операции, observability-событие и лог. Набор фиксирован.
const (
	ExecutorStageSplitInterfaceMissing = "split_interface_missing"
	ExecutorStageSplitInterfaceExists  = "split_interface_exists"
	ExecutorStageSplitConfigInvalid    = "split_config_invalid"
	ExecutorStageBridgeExited          = "bridge_exited"
	ExecutorStageBridgeNotReady        = "bridge_not_ready"
	ExecutorStageBridgeUnavailable     = "bridge_unavailable"
	ExecutorStageBridgeConfigInvalid   = "bridge_config_invalid"
	ExecutorStageTunAddrUnavailable    = "tun_addr_unavailable"
	ExecutorStageHelperUnavailable     = "helper_unavailable"
	ExecutorStageEngineStartFailed     = "engine_start_failed"
	ExecutorStageEngineExited          = "engine_exited"
	ExecutorStageProbeFailed           = "probe_failed"
	ExecutorStageNodesMissing          = "nodes_json_missing"
	ExecutorStageNodeConfigInvalid     = "node_config_invalid"
	ExecutorStageStartCancelled        = "start_cancelled"
	ExecutorStageObserverStopped       = "observer_stopped"
	ExecutorStageGenerationMismatch    = "generation_mismatch"
	ExecutorStageCapabilityMissing     = "capability_missing"
	ExecutorStageUnknown               = "unknown"
)

// ExecutorStartError — ошибка запуска исполнителя с безопасным кодом
// стадии. Текст и цепочка Unwrap исходной ошибки сохраняются (сообщения
// не меняются), код — из фиксированного набора выше.
type ExecutorStartError struct {
	Code string
	Err  error
}

func (e *ExecutorStartError) Error() string {
	if e != nil && e.Err != nil {
		return e.Err.Error()
	}
	if e != nil {
		return e.Code
	}
	return ""
}

func (e *ExecutorStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ValidExecutorStartStage — код стадии из фиксированного набора.
func ValidExecutorStartStage(code string) bool {
	switch code {
	case ExecutorStageSplitInterfaceMissing, ExecutorStageSplitInterfaceExists,
		ExecutorStageSplitConfigInvalid, ExecutorStageBridgeExited,
		ExecutorStageBridgeNotReady, ExecutorStageBridgeUnavailable,
		ExecutorStageBridgeConfigInvalid, ExecutorStageTunAddrUnavailable,
		ExecutorStageHelperUnavailable, ExecutorStageEngineStartFailed,
		ExecutorStageEngineExited, ExecutorStageProbeFailed,
		ExecutorStageNodesMissing, ExecutorStageNodeConfigInvalid, ExecutorStageStartCancelled,
		ExecutorStageObserverStopped, ExecutorStageGenerationMismatch,
		ExecutorStageCapabilityMissing, ExecutorStageUnknown:
		return true
	}
	return false
}

// executorStartStage — безопасный код стадии из ошибки ex.Start. Текст
// ошибки в код не попадает: берётся типизированный ExecutorStartError из
// cmd/bypass-manager (если код в allowlist), capability_missing остаётся
// capability_missing, остальное — unknown.
func executorStartStage(err error) string {
	if err == nil {
		return ExecutorStageUnknown
	}
	var ee *ExecutorStartError
	if errors.As(err, &ee) && ValidExecutorStartStage(ee.Code) && ee.Code != ExecutorStageCapabilityMissing {
		return ee.Code
	}
	if strings.Contains(err.Error(), "capability_missing") {
		return ExecutorStageCapabilityMissing
	}
	return ExecutorStageUnknown
}
