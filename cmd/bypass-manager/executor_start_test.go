package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// TestExecutorStartStageCode — классификатор безопасных стадий запуска:
// sentinel-обёртки (в т.ч. fmt.Errorf %w и errors.Join), неизвестная ошибка →
// unknown, capability_missing не подменяется, произвольный текст в код не
// попадает, сообщения ошибок не меняются.
func TestExecutorStartStageCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, daemon.ExecutorStageUnknown},
		{"plain unknown", errors.New("boom: secret=abc123"), daemon.ExecutorStageUnknown},
		{"split_interface_missing", stageWrap(daemon.ExecutorStageSplitInterfaceMissing, errors.New("no such interface")), daemon.ExecutorStageSplitInterfaceMissing},
		{"split_interface_exists", stageWrap(daemon.ExecutorStageSplitInterfaceExists, errors.New("split interface already exists")), daemon.ExecutorStageSplitInterfaceExists},
		{"bridge_exited", stageWrap(daemon.ExecutorStageBridgeExited, errors.New("split bridge exited")), daemon.ExecutorStageBridgeExited},
		{"bridge_not_ready", stageWrap(daemon.ExecutorStageBridgeNotReady, context.DeadlineExceeded), daemon.ExecutorStageBridgeNotReady},
		{"tun_addr_unavailable", stageWrap(daemon.ExecutorStageTunAddrUnavailable, errors.New("TUN address unavailable")), daemon.ExecutorStageTunAddrUnavailable},
		{"bridge_unavailable", stageWrap(daemon.ExecutorStageBridgeUnavailable, errors.New("bridge unavailable")), daemon.ExecutorStageBridgeUnavailable},
		{"helper_unavailable", stageWrap(daemon.ExecutorStageHelperUnavailable, errors.New("UAC denied")), daemon.ExecutorStageHelperUnavailable},
		{"engine_start_failed", stageWrap(daemon.ExecutorStageEngineStartFailed, errors.New("sing-box.exe missing")), daemon.ExecutorStageEngineStartFailed},
		{"probe_failed", stageWrap(daemon.ExecutorStageProbeFailed, errors.New("проверка сетевого пути не прошла")), daemon.ExecutorStageProbeFailed},
		{"fmt wrap", fmt.Errorf("launch: %w", stageWrap(daemon.ExecutorStageBridgeExited, errors.New("split bridge exited"))), daemon.ExecutorStageBridgeExited},
		{"errors.Join", errors.Join(stageWrap(daemon.ExecutorStageBridgeNotReady, context.DeadlineExceeded), errors.New("release failed")), daemon.ExecutorStageBridgeNotReady},
		{"capability_missing", errors.New("capability_missing: split requires a common outbound interface"), daemon.ExecutorStageCapabilityMissing},
		{"invalid code text", stageWrap("raw secret text", errors.New("x")), daemon.ExecutorStageUnknown},
		{"typed daemon error valid", &daemon.ExecutorStartError{Code: daemon.ExecutorStageEngineExited, Err: errors.New("x")}, daemon.ExecutorStageEngineExited},
		{"typed daemon error invalid", &daemon.ExecutorStartError{Code: "RAW TEXT", Err: errors.New("x")}, daemon.ExecutorStageUnknown},
	}
	for _, tc := range cases {
		if got := ExecutorStartStageCode(tc.err); got != tc.want {
			t.Errorf("%s: ExecutorStartStageCode = %q, хотим %q", tc.name, got, tc.want)
		}
	}
	// Текст ошибки не меняется обёрткой стадии.
	orig := errors.New("split bridge exited")
	wrapped := stageWrap(daemon.ExecutorStageBridgeExited, orig)
	if wrapped.Error() != orig.Error() {
		t.Fatalf("текст ошибки изменён: %q != %q", wrapped.Error(), orig.Error())
	}
	if !errors.Is(wrapped, orig) {
		t.Fatal("errors.Is не видит исходную ошибку через stageWrap")
	}
	// Код не содержит сырой текст ошибки.
	if code := ExecutorStartStageCode(errors.New("password=abc token=xyz")); code != daemon.ExecutorStageUnknown {
		t.Fatalf("сырой текст попал в код: %q", code)
	}
}

// TestSplitBridgeHelperError — фиксированные сообщения helper'а переводятся
// в безопасные коды стадии, текст сообщения сохраняется.
func TestSplitBridgeHelperError(t *testing.T) {
	cases := []struct {
		msg  string
		want string
	}{
		{"interface exists", daemon.ExecutorStageSplitInterfaceExists},
		{"TUN address unavailable", daemon.ExecutorStageTunAddrUnavailable},
		{"bridge unavailable", daemon.ExecutorStageBridgeUnavailable},
		{"TUN bridge unavailable", daemon.ExecutorStageBridgeUnavailable},
		{"invalid or unsupported split bridge", daemon.ExecutorStageBridgeUnavailable},
		{"sing-box did not confirm TUN interface", daemon.ExecutorStageBridgeNotReady},
		{"invalid split bridge port", daemon.ExecutorStageSplitConfigInvalid},
		{"split accepts only name and port", daemon.ExecutorStageSplitConfigInvalid},
		{"something unexpected", daemon.ExecutorStageUnknown},
	}
	for _, tc := range cases {
		err := splitBridgeHelperError(tc.msg)
		if err == nil || err.Error() != tc.msg {
			t.Errorf("splitBridgeHelperError(%q) текст = %v", tc.msg, err)
		}
		if got := ExecutorStartStageCode(err); got != tc.want {
			t.Errorf("splitBridgeHelperError(%q) код = %q, хотим %q", tc.msg, got, tc.want)
		}
	}
}

// TestOpenSplitTunnelMissingInterfaceStage — отсутствующий физический
// интерфейс split даёт стадию split_interface_missing (до любых изменений
// сети) и сохраняет исходную ошибку.
func TestOpenSplitTunnelMissingInterfaceStage(t *testing.T) {
	p := &splitPlan{name: "bypass-tun-ab12", iface: "no-such-iface-xyz"}
	_, err := openSplitTunnel(context.Background(), 1080, p)
	if err == nil {
		t.Fatal("openSplitTunnel с отсутствующим интерфейсом не отказал")
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageSplitInterfaceMissing {
		t.Fatalf("стадия = %q, хотим %q (err=%v)", got, daemon.ExecutorStageSplitInterfaceMissing, err)
	}
}

// TestWaitBridgeStageCodes — завершение моста и отмена ожидания дают
// безопасные коды bridge_exited / start_cancelled; errors.Is(context.Canceled)
// сохраняется, текст ошибок прежний.
func TestWaitBridgeStageCodes(t *testing.T) {
	err := waitBridge(context.Background(), func() bool { return false }, func() bool { return false }, func() error { return nil }, "split")
	if err == nil || !strings.Contains(err.Error(), "split bridge exited") {
		t.Fatalf("waitBridge exited = %v", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageBridgeExited {
		t.Fatalf("waitBridge exited стадия = %q, хотим bridge_exited", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = waitBridge(ctx, func() bool { return false }, func() bool { return true }, func() error { return nil }, "split")
	if err == nil {
		t.Fatal("waitBridge с отменённым ctx не вернул ошибку")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitBridge потерял context.Canceled: %v", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageStartCancelled {
		t.Fatalf("waitBridge cancel стадия = %q, хотим start_cancelled", got)
	}
}
