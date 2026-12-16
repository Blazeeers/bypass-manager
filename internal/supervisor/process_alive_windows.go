//go:build windows

package supervisor

import "syscall"

// Константы из x/sys/windows (в стандартной библиотеке syscall не
// экспортируются).
const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

// processAlive — жив ли процесс (Windows: OpenProcess + код выхода).
func processAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
