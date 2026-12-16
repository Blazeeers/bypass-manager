//go:build windows

package engine

import "syscall"

const processQueryLimitedInformation = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION

// ProcessCreationNanos — время создания процесса (unix-нс) средствами ОС
// (R06): GetProcessTimes; FILETIME — интервалы по 100 нс от 1601-01-01,
// смещение unix-эпохи — 116444736000000000. 0 — идентичность недоступна.
func ProcessCreationNanos(pid int) int64 {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0
	}
	ft := int64(creation.HighDateTime)<<32 | int64(creation.LowDateTime)
	return (ft - 116444736000000000) / 100
}
