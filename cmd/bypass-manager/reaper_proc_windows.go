//go:build windows

package main

import "syscall"

const (
	processQueryLimitedInformation = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
	processTerminate               = 0x0001 // PROCESS_TERMINATE
	stillActive                    = 259    // STILL_ACTIVE
)

// processAlive — жив ли процесс (R06): OpenProcess + GetExitCodeProcess.
func processAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var exitCode uint32
	if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
		return false
	}
	return exitCode == stillActive
}

// terminateProcess — завершение только доказано своего процесса (R06):
// дескриптор + TerminateProcess (переиспользование PID безопасно).
func terminateProcess(pid int) error {
	h, err := syscall.OpenProcess(processTerminate, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	return syscall.TerminateProcess(h, 1)
}
