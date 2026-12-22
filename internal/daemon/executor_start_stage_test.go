package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// startStageServer — сервер с fakeExecutor, возвращающим заданную ошибку
// запуска, и observability-логом в буфер.
func startStageServer(t *testing.T, ex *fakeExecutor) (*Server, *bytes.Buffer) {
	t.Helper()
	s, _ := startDaemonWithFakeWorker(t)
	var logBuf bytes.Buffer
	s.SetLogger(observability.New(&logBuf))
	s.SetSessionExecutor(ex)
	return s, &logBuf
}

func startWithOp(t *testing.T, s *Server, op string) *protocol.Error {
	t.Helper()
	rev := seedEndpointProfile(t, s)
	_, e := s.dispatch("connection.start", map[string]any{
		"operation_id": op, "expected_config_rev": json.Number(fmtRev(rev)),
	})
	return e
}

// TestExecutorStartFailureStageInDataJournalLog — при ошибке ex.Start
// безопасный код стадии попадает в Data ошибки (reason_code остаётся
// EXECUTOR_START_FAILED), в журнал операции (operations.get), в
// observability-лог (result_code=stage, без сырого текста ошибки); текст
// сообщения «исполнитель не подтвердил запуск» не меняется.
func TestExecutorStartFailureStageInDataJournalLog(t *testing.T) {
	const rawMarker = "RAWMARKER-stage-9f3a"
	cases := []struct {
		name  string
		fail  error
		stage string
	}{
		{
			name:  "sentinel split_interface_exists",
			fail:  &ExecutorStartError{Code: ExecutorStageSplitInterfaceExists, Err: errors.New("split interface already exists " + rawMarker)},
			stage: ExecutorStageSplitInterfaceExists,
		},
		{
			name:  "wrapped sentinel bridge_exited",
			fail:  fmt.Errorf("launch: %w", &ExecutorStartError{Code: ExecutorStageBridgeExited, Err: errors.New("split bridge exited " + rawMarker)}),
			stage: ExecutorStageBridgeExited,
		},
		{
			name:  "joined sentinel bridge_not_ready",
			fail:  errors.Join(&ExecutorStartError{Code: ExecutorStageBridgeNotReady, Err: errors.New("timeout " + rawMarker)}, errors.New("release")),
			stage: ExecutorStageBridgeNotReady,
		},
		{
			name:  "unknown error",
			fail:  errors.New("unexpected failure " + rawMarker),
			stage: ExecutorStageUnknown,
		},
		{
			name:  "invalid code text is not trusted",
			fail:  &ExecutorStartError{Code: "raw text " + rawMarker, Err: errors.New("x")},
			stage: ExecutorStageUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, logBuf := startStageServer(t, &fakeExecutor{failErr: tc.fail})
			const op = "op-stage-fail"
			e := startWithOp(t, s, op)
			if e == nil || e.Kind != protocol.KindBusy {
				t.Fatalf("ошибка запуска: %+v", e)
			}
			if e.Message != "исполнитель не подтвердил запуск" {
				t.Fatalf("сообщение изменено: %q", e.Message)
			}
			data := failureData(e)
			if data["reason_code"] != ReasonExecutorStartFailed {
				t.Fatalf("reason_code = %v, хотим %s", data["reason_code"], ReasonExecutorStartFailed)
			}
			if data["stage"] != tc.stage {
				t.Fatalf("Data.stage = %v, хотим %s", data["stage"], tc.stage)
			}
			// Журнал операции: operations.get отдаёт result со stage и reason_code.
			rec, perr := s.dispatch("operations.get", map[string]any{"operation_id": op})
			if perr != nil {
				t.Fatalf("operations.get: %v", perr)
			}
			result, _ := rec["result"].(map[string]any)
			if result["reason_code"] != ReasonExecutorStartFailed || result["stage"] != tc.stage {
				t.Fatalf("journal result = %v, хотим reason_code=%s stage=%s", result, ReasonExecutorStartFailed, tc.stage)
			}
			// Observability-лог: событие executor.start_failed с result_code=stage,
			// без сырого текста ошибки.
			logText := logBuf.String()
			if !strings.Contains(logText, `"msg":"executor.start_failed"`) || !strings.Contains(logText, `"result_code":"`+tc.stage+`"`) {
				t.Fatalf("в логе нет события стадии %s: %s", tc.stage, logText)
			}
			if strings.Contains(logText, rawMarker) {
				t.Fatalf("сырой текст ошибки попал в observability-лог: %s", logText)
			}
		})
	}
}

// TestExecutorStartFailureStageRepeat — идемпотентный повтор того же
// operation_id (failed) сохраняет безопасный stage в Data и журнале.
func TestExecutorStartFailureStageRepeat(t *testing.T) {
	s, _ := startStageServer(t, &fakeExecutor{failErr: &ExecutorStartError{Code: ExecutorStageSplitInterfaceExists, Err: errors.New("split interface already exists")}})
	const op = "op-stage-repeat"
	rev := seedEndpointProfile(t, s)
	params := map[string]any{"operation_id": op, "expected_config_rev": json.Number(fmtRev(rev))}
	if _, e := s.dispatch("connection.start", params); e == nil {
		t.Fatal("первый старт не отказал")
	}
	_, e2 := s.dispatch("connection.start", params)
	data := failureData(e2)
	if data["reason_code"] != ReasonExecutorStartFailed || data["stage"] != ExecutorStageSplitInterfaceExists {
		t.Fatalf("повтор: Data = %v, хотим reason_code=%s stage=%s", data, ReasonExecutorStartFailed, ExecutorStageSplitInterfaceExists)
	}
}

// TestExecutorStartNotConfirmedStages — запуск без ошибки, но не Running /
// чужое поколение: стадии observer_stopped и generation_mismatch в Data.
func TestExecutorStartNotConfirmedStages(t *testing.T) {
	s1, _ := startStageServer(t, &fakeExecutor{failStart: true})
	e1 := startWithOp(t, s1, "op-not-running")
	d1 := failureData(e1)
	if e1 == nil || d1["reason_code"] != ReasonExecutorStartFailed || d1["stage"] != ExecutorStageObserverStopped {
		t.Fatalf("not running: err=%+v data=%v, хотим stage=%s", e1, d1, ExecutorStageObserverStopped)
	}
	s2, _ := startStageServer(t, &fakeExecutor{confirmGeneration: 99})
	e2 := startWithOp(t, s2, "op-gen-mismatch")
	d2 := failureData(e2)
	if e2 == nil || d2["reason_code"] != ReasonExecutorStartFailed || d2["stage"] != ExecutorStageGenerationMismatch {
		t.Fatalf("gen mismatch: err=%+v data=%v, хотим stage=%s", e2, d2, ExecutorStageGenerationMismatch)
	}
}

// TestExecutorStartCapabilityMissingNotSubstituted — capability_missing не
// классифицируется и не подменяется: reason_code остаётся capability_missing,
// stage не выставляется, событие журнала — capability_missing.
func TestExecutorStartCapabilityMissingNotSubstituted(t *testing.T) {
	s, logBuf := startStageServer(t, &fakeExecutor{failErr: errors.New("capability_missing: split requires pinned engine exits")})
	e := startWithOp(t, s, "op-cap-missing")
	data := failureData(e)
	if data["reason_code"] != "capability_missing" {
		t.Fatalf("reason_code = %v, хотим capability_missing", data["reason_code"])
	}
	if _, ok := data["stage"]; ok {
		t.Fatalf("capability_missing не должен получать stage: %v", data)
	}
	if !strings.Contains(logBuf.String(), `"result_code":"capability_missing"`) {
		t.Fatalf("в логе нет capability_missing: %s", logBuf.String())
	}
}

// TestExecutorStartStageFromError — классификатор daemon: ExecutorStartError
// (в т.ч. в обёртке/Join), allowlist кодов, unknown и capability_missing.
func TestExecutorStartStageFromError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ExecutorStageUnknown},
		{"plain", errors.New("boom"), ExecutorStageUnknown},
		{"typed", &ExecutorStartError{Code: ExecutorStageBridgeExited, Err: errors.New("split bridge exited")}, ExecutorStageBridgeExited},
		{"wrapped typed", fmt.Errorf("launch: %w", &ExecutorStartError{Code: ExecutorStageProbeFailed, Err: errors.New("probe")}), ExecutorStageProbeFailed},
		{"joined typed", errors.Join(&ExecutorStartError{Code: ExecutorStageEngineStartFailed, Err: errors.New("engine")}, errors.New("release")), ExecutorStageEngineStartFailed},
		{"invalid code", &ExecutorStartError{Code: "raw text", Err: errors.New("x")}, ExecutorStageUnknown},
		{"capability", errors.New("capability_missing: no usable default interface"), ExecutorStageCapabilityMissing},
		{"typed capability without text not trusted", &ExecutorStartError{Code: ExecutorStageCapabilityMissing, Err: errors.New("x")}, ExecutorStageUnknown},
	}
	for _, tc := range cases {
		if got := executorStartStage(tc.err); got != tc.want {
			t.Errorf("%s: executorStartStage = %q, хотим %q", tc.name, got, tc.want)
		}
	}
}
