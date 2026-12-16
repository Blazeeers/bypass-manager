//go:build !windows && !linux

package main

import (
	"os"
	"syscall"
)

// processAlive — жив ли процесс (R06): сигнал 0.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// terminateProcess — SIGTERM доказано своего процесса (R06).
func terminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return syscall.ESRCH
	}
	return p.Signal(syscall.SIGTERM)
}
