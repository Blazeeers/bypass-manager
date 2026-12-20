//go:build !windows

package modulehost

import (
	"syscall"
	"time"
)

// gracefulSignal — штатное завершение на unix: SIGTERM собственному процессу.
func gracefulSignal(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// GracefulStop — сначала штатное завершение (SIGTERM), ограниченное ожидание,
// затем завершение только собственного процесса (Kill). Wait ожидается
// вызывающей стороной (Done/Wait) до освобождения ресурсов.
func (p *Process) GracefulStop(timeout time.Duration) error {
	if p.cmd.Process == nil {
		return nil
	}
	if err := gracefulSignal(p.cmd.Process.Pid); err != nil {
		return p.terminate()
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(timeout):
		return p.terminate()
	}
}
