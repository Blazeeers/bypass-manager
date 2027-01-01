// Package childproc binds a child process to its owner's lifetime.
package childproc

import (
	"os/exec"
	"runtime"
	"sync"
	"syscall"
)

// Linux ties Pdeathsig to the creating thread. Keep it alive until Wait,
// even if the original caller exits or the scheduler retires idle threads.
func Start(cmd *exec.Cmd) (func(), error) {
	return startWithSignal(cmd, syscall.SIGKILL)
}

// StartBridge lets sing-box remove the policy rules it owns if the manager dies.
func StartBridge(cmd *exec.Cmd) (func(), error) {
	return startWithSignal(cmd, syscall.SIGTERM)
}

func startWithSignal(cmd *exec.Cmd, sig syscall.Signal) (func(), error) {
	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Pdeathsig = sig
		err := cmd.Start()
		started <- err
		if err == nil {
			<-done
		}
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { close(done) }), nil
}
