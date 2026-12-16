package component

import (
	"os/exec"
	"syscall"
	"unsafe"
)

// Attach the child to a private kill-on-close job before providing stdin.
// If the parent dies before assignment, the empty pipe gives the child EOF.
func startBound(cmd *exec.Cmd) (func(), error) {
	kernel := syscall.NewLazyDLL("kernel32.dll")
	job, _, err := kernel.NewProc("CreateJobObjectW").Call(0, 0)
	if job == 0 {
		return nil, err
	}
	closeJob := func() { syscall.CloseHandle(syscall.Handle(job)) }
	// JOBOBJECT_EXTENDED_LIMIT_INFORMATION on Windows AMD64.
	var limits struct {
		ProcessTime, JobTime int64
		LimitFlags           uint32
		Rest                 [124]byte
	}
	limits.LimitFlags = 0x2000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	ok, _, err := kernel.NewProc("SetInformationJobObject").Call(job, 9, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits))
	if ok == 0 {
		closeJob()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		closeJob()
		return nil, err
	}
	proc, err := syscall.OpenProcess(0x0101, false, uint32(cmd.Process.Pid))
	if err == nil {
		defer syscall.CloseHandle(proc)
		ok, _, err = kernel.NewProc("AssignProcessToJobObject").Call(job, uintptr(proc))
		if ok != 0 {
			return closeJob, nil
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	closeJob()
	return nil, err
}
