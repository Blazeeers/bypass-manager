//go:build windows

package windows

import (
	"syscall"
)

// helperBackend — elevated-бэкенд хэлпера (W2). Процесс хэлпера уже повышен
// (UAC), поэтому операции SCM выполняются напрямую. TUN-адаптер — wintun-бэкенд
// (wintun.dll из каталога бинарника; DLL нет — честный отказ, без ложного успеха).
type helperBackend struct {
	tun    wintunBackend
	bridge *bridge
}

// NewHelperBackend — бэкенд хэлпера для роли helper (доверенный бинарник).
// wintun.dll загружается из каталога бинарника; отсутствие — честный отказ TUN.
func NewHelperBackend() helperBackend {
	return helperBackend{tun: loadWintunExeDir(), bridge: &bridge{}}
}

// newHelperBackendWithTUN — бэкенд хэлпера с заданным wintun-бэкендом (тесты).
func newHelperBackendWithTUN(w wintunBackend) helperBackend {
	return helperBackend{tun: w}
}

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

// TUNCreate — создание TUN-адаптера через wintun (имя — с маркером владельца;
// wintun.dll нет / адаптер не создан — ошибка, без ложного успеха).
func (b helperBackend) TUNCreate(name string) error {
	return b.tun.CreateTUNAdapter(name)
}

// TUNRemove — подтверждённая остановка TUN-адаптера (R08): ровно одно закрытие
// удерживаемого дескриптора владельца (удаляет этот адаптер; общий драйвер
// WintunDeleteDriver не используется — чужие TUN не затрагиваются).
func (b helperBackend) TUNRemove(name string) error {
	if b.bridge != nil && b.bridge.name == name && b.bridge.child != nil {
		return b.bridge.close()
	}
	return b.tun.RemoveTUNAdapter(name)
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

// Close also runs on EOF when the daemon exits unexpectedly.
func (b helperBackend) Close() {
	_ = b.bridge.close()
	if b.tun.owner != nil && b.tun.close != nil {
		b.tun.owner.forceRelease(b.tun.close)
	}
}
