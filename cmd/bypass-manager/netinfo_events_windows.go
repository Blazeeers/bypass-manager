//go:build windows

package main

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// windowsNetworkEvents — события ОС о смене адресов и маршрутов через
// iphlpapi!NotifyAddrChange / NotifyRouteChange (stdlib syscall, без cgo и
// внешних зависимостей). Асинхронная форма: NotifyAddrChange(&handle,
// &overlapped) возвращает ERROR_IO_PENDING и сигналит handle при изменении;
// отмена — CancelIPChangeNotify(&overlapped). Каждое уведомление сигналит
// общий канал (буфер 1); серия объединяется потребителем
// (daemon.networkEventLoop). Если API недоступен, горутины завершаются и
// остаётся резервный опрос; ctx отменяет ожидание немедленно.
func windowsNetworkEvents(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	iphlpapi := syscall.NewLazyDLL("iphlpapi.dll")
	notify := []*syscall.LazyProc{
		iphlpapi.NewProc("NotifyAddrChange"),
		iphlpapi.NewProc("NotifyRouteChange"),
	}
	cancel := iphlpapi.NewProc("CancelIPChangeNotify")
	var wg sync.WaitGroup
	for _, proc := range notify {
		wg.Add(1)
		go func(proc *syscall.LazyProc) {
			defer wg.Done()
			waitIPChange(ctx, proc, cancel, out)
		}(proc)
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}

func waitIPChange(ctx context.Context, proc, cancelProc *syscall.LazyProc, out chan<- struct{}) {
	// Не более нескольких ошибок подряд: платформа без API или неожиданный
	// отказ не должны крутить горутину.
	failures := 0
	for ctx.Err() == nil {
		var ov syscall.Overlapped
		var handle syscall.Handle
		r1, _, err := proc.Call(uintptr(unsafe.Pointer(&handle)), uintptr(unsafe.Pointer(&ov)))
		if err != syscall.ERROR_IO_PENDING {
			// Немедленный результат: 0 — изменение уже наступило (handle
			// сигнален); иначе API недоступен/отказал — выходим, остаётся опрос.
			if r1 == 0 && handle != 0 {
				syscall.CloseHandle(handle)
				notifyEvent(out)
				continue
			}
			failures++
			if failures >= 3 || handle == 0 {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		failures = 0
		if handle == 0 {
			return
		}
		// Ждём сигнала handle короткими шагами, чтобы отмена ctx закрывала
		// ожидание через CancelIPChangeNotify без отдельного события.
		notified := false
		for {
			ev, _ := syscall.WaitForSingleObject(handle, 200)
			if ev == syscall.WAIT_OBJECT_0 {
				notified = true
				break
			}
			if ev != syscall.WAIT_TIMEOUT {
				break
			}
			if ctx.Err() != nil {
				break
			}
		}
		if !notified {
			// Отмена ожидания: CancelIPChangeNotify завершает операцию и
			// сигналит handle; после этого дескриптор закрываем.
			cancelProc.Call(uintptr(unsafe.Pointer(&ov)))
			syscall.WaitForSingleObject(handle, 200)
			runtime.KeepAlive(&ov)
		}
		syscall.CloseHandle(handle)
		if !notified {
			return
		}
		notifyEvent(out)
	}
}

func notifyEvent(out chan<- struct{}) {
	select {
	case out <- struct{}{}:
	default:
	}
}
