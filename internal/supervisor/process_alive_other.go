//go:build !windows

package supervisor

import (
	"os"
	"syscall"
)

// processAlive — жив ли процесс (POSIX: signal 0).
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
