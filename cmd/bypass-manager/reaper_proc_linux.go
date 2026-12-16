//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// processAlive — жив ли процесс (R06): сигнал 0; зомби (процесс завершился,
// но необран) считается завершившимся — владение возвращено.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if p.Signal(syscall.Signal(0)) != nil {
		return false
	}
	raw, rerr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if rerr == nil {
		s := string(raw)
		if idx := strings.LastIndexByte(s, ')'); idx >= 0 {
			if fields := strings.Fields(s[idx+1:]); len(fields) > 0 && fields[0] == "Z" {
				return false
			}
		}
	}
	return true
}

// terminateProcess — SIGTERM доказано своего процесса (R06).
func terminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return syscall.ESRCH
	}
	return p.Signal(syscall.SIGTERM)
}
