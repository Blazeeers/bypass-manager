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
// &overlapped) возвращает ERROR_IO_PENDING; ожидание — по собственному
// событию в overlapped.hEvent, отмена — CancelIPChangeNotify(&overlapped).
// Каждое уведомление сигналит общий канал (буфер 1); серия объединяется
// потребителем (daemon.networkEventLoop). Если API недоступен, горутины
// завершаются и остаётся резервный опрос; ctx отменяет ожидание немедленно.
//
// ВАЖНО (документация NotifyAddrChange/NotifyRouteChange): handle, который
// API возвращает через первый параметр, закрывать НЕЛЬЗЯ — «Do not close
// this handle». CloseHandle на нём ломает iphlpapi в процессе: следующие
// GetAdaptersAddresses (а значит net.Interfaces/net.InterfaceByName) начинают
// возвращать ERROR_INVALID_HANDLE («getadaptersaddresses: The handle is
// invalid»). Поэтому закрываем только собственное событие ожидания.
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

var (
	procCreateEventW        = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateEventW")
	procGetOverlappedResult = syscall.NewLazyDLL("kernel32.dll").NewProc("GetOverlappedResult")
)

// createWaitEvent — собственное auto-reset событие для overlapped.hEvent.
func createWaitEvent() (syscall.Handle, error) {
	// lpEventAttributes=nil, bManualReset=0, bInitialState=0, lpName=nil.
	r, _, err := procCreateEventW.Call(0, 0, 0, 0)
	if r == 0 {
		return 0, err
	}
	return syscall.Handle(r), nil
}

func waitIPChange(ctx context.Context, proc, cancelProc *syscall.LazyProc, out chan<- struct{}) {
	// Не более нескольких ошибок подряд: платформа без API или неожиданный
	// отказ не должны крутить горутину.
	failures := 0
	for ctx.Err() == nil {
		ev, err := createWaitEvent()
		if err != nil {
			return
		}
		// OVERLAPPED в куче: ядро держит указатель до завершения/отмены
		// асинхронной операции, а стек горутины может переехать. Событие
		// ожидания — наше (ev); его и закрываем после операции.
		ov := &syscall.Overlapped{HEvent: ev}
		var handle syscall.Handle
		r1, _, err := proc.Call(uintptr(unsafe.Pointer(&handle)), uintptr(unsafe.Pointer(ov)))
		if err != syscall.ERROR_IO_PENDING {
			// Своё событие закрываем; handle от API не закрываем никогда.
			syscall.CloseHandle(ev)
			// Немедленный результат: 0 — изменение уже наступило; иначе
			// API недоступен/отказал — выходим, остаётся резервный опрос.
			if r1 == 0 && handle != 0 {
				notifyEvent(out)
				continue
			}
			failures++
			if failures >= 3 {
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
			syscall.CloseHandle(ev)
			return
		}
		// Ждём сигнала своего события короткими шагами, чтобы отмена ctx
		// закрывала ожидание через CancelIPChangeNotify без отдельного события.
		notified := false
		for {
			evRes, _ := syscall.WaitForSingleObject(ev, 200)
			if evRes == syscall.WAIT_OBJECT_0 {
				notified = true
				break
			}
			if evRes != syscall.WAIT_TIMEOUT {
				break
			}
			if ctx.Err() != nil {
				break
			}
		}
		if notified {
			// Завершаем overlapped-операцию; handle нужен только для
			// GetOverlappedResult и не закрывается. Закрываем только своё
			// событие: handle от NotifyAddrChange/NotifyRouteChange
			// закрывать нельзя (см. комментарий выше).
			var n uint32
			procGetOverlappedResult.Call(uintptr(handle), uintptr(unsafe.Pointer(ov)), uintptr(unsafe.Pointer(&n)), 0)
			syscall.CloseHandle(ev)
			runtime.KeepAlive(ov)
			notifyEvent(out)
			continue
		}
		// Отмена ожидания по тому же &overlapped, что передан в API;
		// дожидаемся завершения операции на своём событии (оно сигналится
		// при отмене), чтобы не закрыть его, пока ядро ещё держит указатель
		// на OVERLAPPED. Если отмена не подтверждена/не завершилась —
		// событие не закрываем (утечка одного события вместо порчи iphlpapi).
		cancelled, _, _ := cancelProc.Call(uintptr(unsafe.Pointer(ov)))
		finished := false
		if cancelled != 0 {
			waitDL := time.Now().Add(2 * time.Second)
			for time.Now().Before(waitDL) {
				evRes, _ := syscall.WaitForSingleObject(ev, 200)
				if evRes == syscall.WAIT_OBJECT_0 {
					finished = true
					break
				}
				if evRes != syscall.WAIT_TIMEOUT {
					break
				}
			}
		}
		if finished {
			syscall.CloseHandle(ev)
		}
		runtime.KeepAlive(ov)
		return
	}
}

func notifyEvent(out chan<- struct{}) {
	select {
	case out <- struct{}{}:
	default:
	}
}
