package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// TestWaitBridgeDelayedAppearance — адаптер появляется не на первом тике:
// grace позволяет дождаться его, затем ready=true → успех.
func TestWaitBridgeDelayedAppearance(t *testing.T) {
	var readyCalls, aliveCalls atomic.Int32
	ready := func() bool {
		readyCalls.Add(1)
		return aliveCalls.Load() >= 4
	}
	alive := func() bool {
		aliveCalls.Add(1)
		return aliveCalls.Load() >= 4
	}
	released := 0
	err := waitBridgeWith(context.Background(), ready, alive, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: time.Second, tick: 2 * time.Millisecond, grace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("waitBridgeWith с отложенным появлением: %v", err)
	}
	if released != 0 {
		t.Fatalf("release вызван при успехе: %d", released)
	}
	if aliveCalls.Load() < 4 || readyCalls.Load() < 5 {
		t.Fatalf("вызовов ready/alive = %d/%d, хотим ≥5/≥4", readyCalls.Load(), aliveCalls.Load())
	}
}

// TestWaitBridgeDeathAfterAlive — адаптер был жив и исчез: немедленная
// ошибка bridge_exited (без ожидания grace/таймаута), release вызван.
func TestWaitBridgeDeathAfterAlive(t *testing.T) {
	var aliveCalls atomic.Int32
	alive := func() bool { return aliveCalls.Add(1) <= 2 }
	released := 0
	t0 := time.Now()
	err := waitBridgeWith(context.Background(), func() bool { return false }, alive, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: 5 * time.Second, tick: 3 * time.Millisecond, grace: 5 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "split bridge exited") {
		t.Fatalf("ошибка смерти после жизни: %v", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageBridgeExited {
		t.Fatalf("стадия = %q, хотим bridge_exited", got)
	}
	if released != 1 {
		t.Fatalf("release вызван %d раз, хотим 1", released)
	}
	if elapsed := time.Since(t0); elapsed > time.Second {
		t.Fatalf("смерть после жизни ждала %s вместо немедленной ошибки", elapsed)
	}
}

// TestWaitBridgeNeverAppearedGrace — адаптер не появился ни разу: waitBridge
// не падает на первом тике, ждёт grace, затем возвращает прежний код
// bridge_exited с release (не bridge_not_ready).
func TestWaitBridgeNeverAppearedGrace(t *testing.T) {
	var aliveCalls atomic.Int32
	alive := func() bool { aliveCalls.Add(1); return false }
	released := 0
	t0 := time.Now()
	err := waitBridgeWith(context.Background(), func() bool { return false }, alive, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: time.Second, tick: 2 * time.Millisecond, grace: 40 * time.Millisecond,
	})
	elapsed := time.Since(t0)
	if err == nil || !strings.Contains(err.Error(), "split bridge exited") {
		t.Fatalf("ошибка непоявившегося адаптера: %v", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageBridgeExited {
		t.Fatalf("стадия = %q, хотим bridge_exited", got)
	}
	if released != 1 {
		t.Fatalf("release вызван %d раз, хотим 1", released)
	}
	if elapsed < 25*time.Millisecond {
		t.Fatalf("ошибка на первом тике без grace: %s", elapsed)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("grace не ограничил ожидание: %s", elapsed)
	}
	if n := aliveCalls.Load(); n < 5 {
		t.Fatalf("alive вызван %d раз — grace не опрашивал адаптер", n)
	}
}

// TestWaitBridgeReadyDespiteAliveFalse — ready=true при alive=false на
// первом тике — успех (ready проверяется раньше alive).
func TestWaitBridgeReadyDespiteAliveFalse(t *testing.T) {
	released := 0
	err := waitBridgeWith(context.Background(), func() bool { return true }, func() bool { return false }, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: time.Second, tick: 5 * time.Millisecond, grace: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ready=true при alive=false: %v", err)
	}
	if released != 0 {
		t.Fatalf("release при успехе: %d", released)
	}
}

// TestWaitBridgeCancelAndTimeout — отмена ctx → start_cancelled
// (errors.Is(context.Canceled) сохранён), таймаут при живом, но не готовом
// мосте → bridge_not_ready; release вызывается в обоих случаях.
func TestWaitBridgeCancelAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	released := 0
	err := waitBridgeWith(ctx, func() bool { return false }, func() bool { return true }, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: time.Second, tick: 5 * time.Millisecond, grace: time.Second,
	})
	if err == nil {
		t.Fatal("отмена ctx не дала ошибку")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("потерян context.Canceled: %v", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageStartCancelled {
		t.Fatalf("стадия отмены = %q, хотим start_cancelled", got)
	}
	if released != 1 {
		t.Fatalf("release при отмене = %d, хотим 1", released)
	}

	released = 0
	err = waitBridgeWith(context.Background(), func() bool { return false }, func() bool { return true }, func() error { released++; return nil }, "split", bridgeWaitOpts{
		timeout: 30 * time.Millisecond, tick: 2 * time.Millisecond, grace: time.Second,
	})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("таймаут: %v, хотим context.DeadlineExceeded", err)
	}
	if got := ExecutorStartStageCode(err); got != daemon.ExecutorStageBridgeNotReady {
		t.Fatalf("стадия таймаута = %q, хотим bridge_not_ready", got)
	}
	if released != 1 {
		t.Fatalf("release при таймауте = %d, хотим 1", released)
	}
}

// TestWaitBridgeLogBudgetAndDiag — лог ожидания: короткие однострочные
// записи с тиком/состоянием/диагностикой, не больше лимита строк на вызов
// (даже когда тиков много).
func TestWaitBridgeLogBudgetAndDiag(t *testing.T) {
	var lines []string
	const diagText = "diag=found up=true addrs=[198.18.0.1/30,fdfe:dcba:9876::1/128] bypass_tun=[bypass-tun-ab12] nets_err=<nil>"
	err := waitBridgeWith(context.Background(), func() bool { return false }, func() bool { return true }, func() error { return nil }, "split", bridgeWaitOpts{
		timeout: 80 * time.Millisecond, tick: 2 * time.Millisecond, grace: time.Second,
		logf: func(format string, args ...any) {
			lines = append(lines, strings.TrimSpace(fmt.Sprintf(format, args...)))
		},
		diag: func() string { return diagText },
	})
	if err == nil || ExecutorStartStageCode(err) != daemon.ExecutorStageBridgeNotReady {
		t.Fatalf("ожидался bridge_not_ready: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("лог пуст")
	}
	if len(lines) > bridgeWaitLogBudget {
		t.Fatalf("строк лога %d > лимита %d", len(lines), bridgeWaitLogBudget)
	}
	for _, l := range lines {
		if strings.Contains(l, "\n") || l == "" {
			t.Fatalf("строка лога не однострочная/пустая: %q", l)
		}
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{"bridge[split]: wait start", "tick=", "alive=true", "ready=false", diagText, "wait done"} {
		if !strings.Contains(all, want) {
			t.Fatalf("в логе нет %q:\n%s", want, all)
		}
	}
}

// TestSplitBridgeDiagNotFound — диагностика отсутствующего адаптера даёт
// короткую безопасную строку с текстом ошибки InterfaceByName.
func TestSplitBridgeDiagNotFound(t *testing.T) {
	diag := splitBridgeDiag("bypass-tun-zzzz-absent")
	if !strings.Contains(diag, "diag=not_found") || !strings.Contains(diag, "iface_err=") {
		t.Fatalf("splitBridgeDiag = %q", diag)
	}
	if strings.Contains(diag, "\n") {
		t.Fatalf("диагностика не однострочная: %q", diag)
	}
}

// TestBridgeWaitDefaults — продакшн-тайминги: grace меньше общего таймаута,
// тик положительный, бюджет лога ограничен.
func TestBridgeWaitDefaults(t *testing.T) {
	if bridgeWaitGrace <= 0 || bridgeWaitGrace >= bridgeWaitTimeout {
		t.Fatalf("grace=%s timeout=%s", bridgeWaitGrace, bridgeWaitTimeout)
	}
	if bridgeWaitTick <= 0 || bridgeWaitTick > bridgeWaitGrace {
		t.Fatalf("tick=%s grace=%s", bridgeWaitTick, bridgeWaitGrace)
	}
	if bridgeWaitLogBudget <= 0 || bridgeWaitLogBudget > 15 {
		t.Fatalf("log budget=%d", bridgeWaitLogBudget)
	}
}
