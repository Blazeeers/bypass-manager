//go:build !windows && !linux

package engine

// ProcessCreationNanos — идентичность процесса на этой ОС недоступна: 0.
// Маркер без идентичности не доказывает владение (reaper сигнал не посылает).
func ProcessCreationNanos(pid int) int64 { return 0 }
