package main

import (
	"errors"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// executorStageError — ошибка запуска исполнителя с безопасным кодом стадии
// (фиксированный набор daemon.ExecutorStage*). Текст и цепочка Unwrap
// исходной ошибки сохраняются: существующие сообщения не меняются.
type executorStageError struct {
	code string
	err  error
}

func (e *executorStageError) Error() string { return e.err.Error() }
func (e *executorStageError) Unwrap() error { return e.err }

// stageWrap помечает ошибку безопасным кодом стадии; неизвестный код
// заменяется на unknown (в ответ/журнал не попадает произвольный текст).
func stageWrap(code string, err error) error {
	if err == nil {
		return nil
	}
	if !daemon.ValidExecutorStartStage(code) {
		code = daemon.ExecutorStageUnknown
	}
	return &executorStageError{code: code, err: err}
}

// ExecutorStartStageCode — безопасный код стадии по цепочке ошибок запуска
// исполнителя: типизированная обёртка стадии (errors.As, включая
// errors.Join/обёртки), capability_missing остаётся capability_missing,
// неизвестная ошибка — unknown. Сырой текст ошибки в код не попадает.
func ExecutorStartStageCode(err error) string {
	if err == nil {
		return daemon.ExecutorStageUnknown
	}
	if strings.Contains(err.Error(), "capability_missing") {
		return daemon.ExecutorStageCapabilityMissing
	}
	var se *executorStageError
	if errors.As(err, &se) && daemon.ValidExecutorStartStage(se.code) {
		return se.code
	}
	var ee *daemon.ExecutorStartError
	if errors.As(err, &ee) && daemon.ValidExecutorStartStage(ee.Code) {
		return ee.Code
	}
	return daemon.ExecutorStageUnknown
}

// splitBridgeHelperError — перевод фиксированных сообщений helper'а
// (result.Error приходит строкой) в безопасные коды стадии; текст ошибки
// сохраняется без изменений.
func splitBridgeHelperError(msg string) error {
	code := daemon.ExecutorStageUnknown
	switch strings.ToLower(strings.TrimSpace(msg)) {
	case "interface exists":
		code = daemon.ExecutorStageSplitInterfaceExists
	case "tun address unavailable":
		code = daemon.ExecutorStageTunAddrUnavailable
	case "bridge unavailable", "tun bridge unavailable", "invalid or unsupported split bridge":
		code = daemon.ExecutorStageBridgeUnavailable
	case "sing-box did not confirm tun interface":
		code = daemon.ExecutorStageBridgeNotReady
	default:
		low := strings.ToLower(msg)
		if strings.Contains(low, "invalid") || strings.Contains(low, "accepts only") {
			code = daemon.ExecutorStageSplitConfigInvalid
		}
	}
	return stageWrap(code, errors.New(msg))
}
