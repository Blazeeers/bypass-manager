//go:build windows

package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// TestWindowsSnapshotLive — фактический снимок сети этой машины (без прав
// администратора): PowerShell-скрипт должен вернуть разбираемый JSON и
// ненулевой ключ. Не меняет сеть; при отсутствии PowerShell тест честно
// пропускается (остаётся резерв route print + net.Interfaces).
func TestWindowsSnapshotLive(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var info windowsNetInfo
	snap := info.Snapshot(ctx)
	t.Logf("snapshot: iface=%q ifIndex=%d gw=%q routes=%d addrs=%v dns=%v key=%q", snap.Interface, snap.InterfaceIndex, snap.Gateway, len(snap.DefaultRoutes), snap.Addresses, snap.DNS, snap.StableKey())
	if snap.Key() == "" {
		t.Skip("детектор вернул пустой снимок (нет сети/PowerShell); резерв проверен фикстурами")
	}
	for _, r := range snap.DefaultRoutes {
		if len(r.Interface) >= len("bypass-tun-") && r.Interface[:len("bypass-tun-")] == "bypass-tun-" {
			t.Errorf("TUN-маршрут в снимке: %+v", r)
		}
	}
}

// fixtureFallbackSnapshot — резервный снимок того же Ethernet-подключения
// (без IPv6/DNS, MAC в формате Go, метрика 0) для проверок деградации
// источника PowerShell.
func fixtureFallbackSnapshot(gateway string, ifIndex int, cidr string) routing.NetworkSnapshot {
	return buildNetworkSnapshot(
		[]routing.DefaultRoute{{Family: "4", Gateway: gateway, Interface: "Ethernet", IfIndex: ifIndex}},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: ifIndex, CIDR: cidr}},
		nil,
		[]ifaceMAC{{Iface: "Ethernet", IfIndex: ifIndex, MAC: "aa:bb:cc:dd:ee:02"}},
		"home", "")
}

// TestWindowsNetInfoFallbackKeepsKey — деградация источника (PowerShell
// упал/таймаут) на том же физическом подключении не меняет ключ сети:
// возвращается последний удачный PowerShell-снимок. Изменённое подключение в
// резерве и резерв до первого PowerShell-снимка возвращаются как есть.
func TestWindowsNetInfoFallbackKeepsKey(t *testing.T) {
	type source struct {
		mu      sync.Mutex
		psOK    bool
		psCalls int
		fb      routing.NetworkSnapshot
	}
	src := &source{psOK: true, fb: fixtureFallbackSnapshot("192.168.1.1", 7, "192.168.1.60/24")}
	w := &windowsNetInfo{
		runPS: func(context.Context) ([]byte, error) {
			src.mu.Lock()
			defer src.mu.Unlock()
			src.psCalls++
			if !src.psOK {
				return nil, context.DeadlineExceeded
			}
			return []byte(psNetInfoFixtureBoth), nil
		},
		ssidFn: func(context.Context) string { return "home" },
		fallback: func(context.Context, string) routing.NetworkSnapshot {
			src.mu.Lock()
			defer src.mu.Unlock()
			return src.fb
		},
	}
	// (c) резерв до первого удачного PowerShell-снимка работает как есть.
	fbOnly := &windowsNetInfo{
		runPS:  func(context.Context) ([]byte, error) { return nil, context.DeadlineExceeded },
		ssidFn: func(context.Context) string { return "home" },
		fallback: func(context.Context, string) routing.NetworkSnapshot {
			return fixtureFallbackSnapshot("192.168.1.1", 7, "192.168.1.60/24")
		},
	}
	primed := fbOnly.Snapshot(context.Background())
	if primed.Key() == "" || primed.Gateway != "192.168.1.1" || len(primed.DNS) != 0 || len(primed.DefaultRoutes) != 1 {
		t.Fatalf("резерв до PS-снимка: %+v", primed)
	}
	if fbOnly.lastPS != nil {
		t.Fatal("неудачный PS-снимок не должен запоминаться")
	}

	// (a) PS OK → тот же ключ и полный PS-снимок при деградации источника.
	first := w.Snapshot(context.Background())
	if first.Key() == "" || first.Interface != "Ethernet" || first.InterfaceIndex != 7 || len(first.DNS) != 2 || len(first.DefaultRoutes) != 3 {
		t.Fatalf("первый PS-снимок: %+v", first)
	}
	src.mu.Lock()
	src.psOK = false
	src.mu.Unlock()
	degraded := w.Snapshot(context.Background())
	if degraded.Key() != first.Key() {
		t.Fatalf("деградация источника сменила ключ: %q != %q", degraded.Key(), first.Key())
	}
	if degraded.Gateway != first.Gateway || degraded.Interface != first.Interface || degraded.InterfaceIndex != first.InterfaceIndex || len(degraded.DNS) != 2 || len(degraded.DefaultRoutes) != 3 {
		t.Fatalf("при деградации возвращён не последний PS-снимок: %+v", degraded)
	}

	// (b) резерв показывает другое подключение — возвращается он, ключ меняется.
	src.mu.Lock()
	src.fb = fixtureFallbackSnapshot("192.168.1.254", 7, "192.168.1.60/24")
	src.mu.Unlock()
	changedGW := w.Snapshot(context.Background())
	if changedGW.Key() == first.Key() || changedGW.Gateway != "192.168.1.254" || len(changedGW.DNS) != 0 {
		t.Fatalf("смена шлюза в резерве: %+v (key %q vs %q)", changedGW, changedGW.Key(), first.Key())
	}
	src.mu.Lock()
	src.fb = fixtureFallbackSnapshot("192.168.1.1", 8, "192.168.1.60/24")
	src.mu.Unlock()
	changedIdx := w.Snapshot(context.Background())
	if changedIdx.Key() == first.Key() || changedIdx.InterfaceIndex != 8 {
		t.Fatalf("смена индекса в резерве: %+v (key %q vs %q)", changedIdx, changedIdx.Key(), first.Key())
	}
}

// TestWindowsNetInfoFallbackExternalNoRebuild — на уровне внешнего
// наблюдателя: деградация PowerShell на том же подключении не меняет ключ →
// нет пересборки/поколения; резерв с другим шлюзом → восстановление.
func TestWindowsNetInfoFallbackExternalNoRebuild(t *testing.T) {
	var mu sync.Mutex
	psOK := true
	fb := fixtureFallbackSnapshot("192.168.1.1", 7, "192.168.1.60/24")
	w := &windowsNetInfo{
		runPS: func(context.Context) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if psOK {
				return []byte(psNetInfoFixtureBoth), nil
			}
			return nil, context.DeadlineExceeded
		},
		ssidFn: func(context.Context) string { return "home" },
		fallback: func(context.Context, string) routing.NetworkSnapshot {
			mu.Lock()
			defer mu.Unlock()
			return fb
		},
	}
	if w.Snapshot(context.Background()).Key() == "" {
		t.Fatal("нет начального PS-снимка")
	}
	var attempts atomic.Int32
	h := newRecoveryHarnessWithKey(t, time.Hour, func(ctx context.Context) string { return w.Snapshot(ctx).StableKey() }, func(ctx context.Context, h *recoveryHarness) (*externalRun, error) {
		attempts.Add(1)
		run, _ := newFakeExternalRun(200, false)
		return run, nil
	})
	// PowerShell деградировал, физическое подключение то же.
	mu.Lock()
	psOK = false
	mu.Unlock()
	h.events <- struct{}{}
	waitFor(t, "пересмотр после деградации источника", 2*time.Second, func() bool { return h.keyReads.Load() >= 2 })
	time.Sleep(120 * time.Millisecond)
	if attempts.Load() != 0 || h.s.netGen.Load() != 0 {
		t.Fatalf("деградация источника запустила пересборку: attempts=%d gen=%d", attempts.Load(), h.s.netGen.Load())
	}
	if st := h.s.health(); !st.Running || st.Path != "verified" || st.PID != 100 {
		t.Fatalf("состояние после деградации источника: %+v", st)
	}
	// Реальная смена (другой шлюз в резерве) — восстановление.
	mu.Lock()
	fb = fixtureFallbackSnapshot("192.168.1.254", 7, "192.168.1.60/24")
	mu.Unlock()
	h.events <- struct{}{}
	waitFor(t, "пересборка после реальной смены", 2*time.Second, func() bool {
		st := h.s.health()
		return h.s.netGen.Load() >= 1 && st.Running && st.PID == 200
	})
	if attempts.Load() != 1 {
		t.Fatalf("пересборок = %d, хотим 1", attempts.Load())
	}
}

// TestWindowsNetworkWatchCancel — подписка на события ОС (iphlpapi) не
// зависает при отмене контекста и закрывает канал.
func TestWindowsNetworkWatchCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := windowsNetworkEvents(ctx)
	select {
	case <-ch:
		t.Log("событие ОС получено сразу")
	case <-time.After(150 * time.Millisecond):
	}
	cancel()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return // канал закрыт — горутины вышли
			}
		case <-deadline:
			t.Fatal("канал событий не закрылся после отмены контекста")
		}
	}
}
