package component

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// Let sing-box remove the policy routing rules it installed before shutdown.
func (c *Child) StopBridge() error {
	if !c.Alive() {
		return nil
	}
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errors.Join(err, c.Stop())
	}
	select {
	case <-c.Done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.Join(errors.New("bridge shutdown timeout; verify policy rules"), c.Stop())
	}
}
