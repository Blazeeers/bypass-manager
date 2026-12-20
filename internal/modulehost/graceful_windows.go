//go:build windows

package modulehost

import (
	"time"
)

// GracefulStop — на Windows штатного сигнала процессу нет: немедленное
// завершение собственного процесса (Kill) с ожиданием Done. Задание
// kill-on-close гарантирует завершение потомков.
func (p *Process) GracefulStop(timeout time.Duration) error {
	if p.cmd.Process == nil {
		return nil
	}
	if err := p.terminate(); err != nil {
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-time.After(timeout):
		return nil
	}
}
