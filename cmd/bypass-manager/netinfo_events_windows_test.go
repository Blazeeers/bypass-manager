//go:build windows

package main

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"
)

func waitChannelClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatalf("%s: канал событий не закрылся после отмены ctx", what)
		}
	}
}

func firstNamedUpInterface(t *testing.T) string {
	t.Helper()
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatalf("net.Interfaces: %v", err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 && i.Name != "" {
			return i.Name
		}
	}
	return ""
}

// TestWindowsNetworkEventsDoNotBreakAdapters — регрессия: CloseHandle на
// handle, возвращённом NotifyAddrChange/NotifyRouteChange (так делала
// прежняя реализация), ломал iphlpapi в процессе — net.Interfaces/
// net.InterfaceByName после этого падали с
// «route ip+net: getadaptersaddresses: The handle is invalid.»
// После отмены ctx и закрытия канала события перечисление адаптеров обязано
// работать (handle API не закрываем, ждём своё событие в overlapped.hEvent).
func TestWindowsNetworkEventsDoNotBreakAdapters(t *testing.T) {
	name := firstNamedUpInterface(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := windowsNetworkEvents(ctx)
	defer cancel()
	time.Sleep(150 * time.Millisecond) // дать горутинам зарегистрировать Notify*
	if _, err := net.Interfaces(); err != nil {
		t.Fatalf("net.Interfaces при активных событиях: %v", err)
	}
	if name != "" {
		if _, err := net.InterfaceByName(name); err != nil {
			t.Fatalf("net.InterfaceByName(%q) при активных событиях: %v", name, err)
		}
	}
	cancel()
	waitChannelClosed(t, ch, "windowsNetworkEvents")
	if _, err := net.Interfaces(); err != nil {
		t.Fatalf("после отмены событий net.Interfaces сломан: %v", err)
	}
	if name != "" {
		if _, err := net.InterfaceByName(name); err != nil {
			t.Fatalf("после отмены событий net.InterfaceByName(%q) сломан: %v", name, err)
		}
	}
}

// TestWindowsNetworkEventsConcurrentWatchers — несколько одновременных
// подписок (daemon.networkEventLoop + externalSession.watch в одном
// процессе): перечисления адаптеров работают и во время ожидания, и после
// отмены всех подписок; каждый канал закрывается.
func TestWindowsNetworkEventsConcurrentWatchers(t *testing.T) {
	name := firstNamedUpInterface(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch1 := windowsNetworkEvents(ctx)
	ch2 := windowsNetworkEvents(ctx)
	defer cancel()
	for i := 0; i < 15; i++ {
		time.Sleep(20 * time.Millisecond)
		if _, err := net.Interfaces(); err != nil {
			cancel()
			t.Fatalf("net.Interfaces (активные подписки, итерация %d): %v", i, err)
		}
		if name != "" {
			if _, err := net.InterfaceByName(name); err != nil {
				cancel()
				t.Fatalf("net.InterfaceByName(%q) (итерация %d): %v", name, i, err)
			}
		}
	}
	cancel()
	waitChannelClosed(t, ch1, "watch1")
	waitChannelClosed(t, ch2, "watch2")
	if _, err := net.Interfaces(); err != nil {
		t.Fatalf("после отмены всех подписок net.Interfaces сломан: %v", err)
	}
}

// TestWindowsNetworkEventsCreateWaitEvent — createWaitEvent даёт валидное
// auto-reset событие: ожидание с нулевым таймаутом — WAIT_TIMEOUT, после
// SetEvent — WAIT_OBJECT_0; своё событие закрывается.
func TestWindowsNetworkEventsCreateWaitEvent(t *testing.T) {
	ev, err := createWaitEvent()
	if err != nil {
		t.Fatalf("createWaitEvent: %v", err)
	}
	defer syscall.CloseHandle(ev)
	r, _ := syscall.WaitForSingleObject(ev, 0)
	if r != uint32(syscall.WAIT_TIMEOUT) {
		t.Fatalf("новое событие: wait=%d, хотим WAIT_TIMEOUT", r)
	}
	setEvent := syscall.NewLazyDLL("kernel32.dll").NewProc("SetEvent")
	if res, _, serr := setEvent.Call(uintptr(ev)); res == 0 {
		t.Fatalf("SetEvent: %v", serr)
	}
	r, _ = syscall.WaitForSingleObject(ev, 100)
	if r != uint32(syscall.WAIT_OBJECT_0) {
		t.Fatalf("после SetEvent: wait=%d, хотим WAIT_OBJECT_0", r)
	}
}
