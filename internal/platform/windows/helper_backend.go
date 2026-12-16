//go:build windows

package windows

import (
	"syscall"
)

// helperBackend — elevated-бэкенд хэлпера (W2). Процесс хэлпера уже повышен
// (UAC), поэтому операции SCM выполняются напрямую. TUN-адаптер (wintun) —
// честная заглушка до реализации wintun (сообщение явно, без ложного успеха).
type helperBackend struct{}

// NewHelperBackend — бэкенд хэлпера для роли helper (доверенный бинарник).
func NewHelperBackend() helperBackend { return helperBackend{} }

var (
	procStartServiceW  = advapi32.NewProc("StartServiceW")
	procControlService = advapi32.NewProc("ControlService")
)

// Доступы SCM/службы (Win32).
const (
	scManagerConnect = 0x1  // SC_MANAGER_CONNECT
	serviceQuerySt   = 0x4  // SERVICE_QUERY_STATUS
	serviceStartAcc  = 0x10 // SERVICE_START
	serviceStopAcc   = 0x20 // SERVICE_STOP
	svcControlStop   = 1    // SERVICE_CONTROL_STOP
)

// TUNCreate — создание TUN-адаптера (wintun): не реализовано (честный отказ,
// без ложного успеха). Реализация wintun — отдельный шаг.
func (helperBackend) TUNCreate(name string) error {
	return syscall.EWINDOWS
}

// TUNRemove — удаление TUN-адаптера (wintun): не реализовано (честный отказ).
func (helperBackend) TUNRemove(name string) error {
	return syscall.EWINDOWS
}

// ServiceControl — управление службой через SCM (процесс хэлпера повышен):
// start → StartServiceW; stop → ControlService(SERVICE_CONTROL_STOP).
func (helperBackend) ServiceControl(name, cmd string) error {
	mgr, err := openSCManager(scManagerConnect)
	if err != nil {
		return err
	}
	defer closeServiceHandle(mgr)
	access := uint32(serviceStartAcc | serviceStopAcc | serviceQuerySt)
	h, err := openService(mgr, name, access)
	if err != nil {
		return err
	}
	defer closeServiceHandle(h)
	if cmd == "start" {
		r, _, _ := procStartServiceW.Call(uintptr(h), 0, 0)
		if r == 0 {
			return syscall.GetLastError()
		}
		return nil
	}
	// stop: ControlService(SERVICE_CONTROL_STOP)
	r, _, _ := procControlService.Call(uintptr(h), uintptr(svcControlStop), 0)
	if r == 0 {
		return syscall.GetLastError()
	}
	return nil
}
