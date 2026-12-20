//go:build windows

package modulelimits

import (
	"os/exec"
	"syscall"
	"unsafe"
)

// jobObjectExtendedLimitInformation — класс SetInformationJobObject.
const jobObjectExtendedLimitInformation = 9

// Флаги JOBOBJECT_BASIC_LIMIT_INFORMATION.LimitFlags.
const (
	jobObjectLimitJobTime       = 0x1    // JOB_OBJECT_LIMIT_JOB_TIME
	jobObjectLimitActiveProcess = 0x8    // JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	jobObjectLimitJobMemory     = 0x200  // JOB_OBJECT_LIMIT_JOB_MEMORY
	jobObjectLimitKillOnClose   = 0x2000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
)

type ioCounters struct {
	readOp, writeOp, otherOp          uint64
	readBytes, writeBytes, otherBytes uint64
}

// basicLimitInformation — JOBOBJECT_BASIC_LIMIT_INFORMATION (amd64: 64 байт).
type basicLimitInformation struct {
	perProcessUserTime int64
	perJobUserTime     int64
	limitFlags         uint32
	_                  uint32
	minWorkingSet      uintptr
	maxWorkingSet      uintptr
	activeProcessLimit uint32
	_                  uint32
	affinity           uintptr
	priorityClass      uint32
	schedulingClass    uint32
}

// extendedLimitInformation — JOBOBJECT_EXTENDED_LIMIT_INFORMATION (amd64: 144 байт).
type extendedLimitInformation struct {
	basic       basicLimitInformation
	io          ioCounters
	procMem     uintptr
	jobMem      uintptr
	peakProcMem uintptr
	peakJobMem  uintptr
}

var (
	modKernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObject           = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject   = modKernel32.NewProc("SetInformationJobObject")
	procQueryInformationJobObject = modKernel32.NewProc("QueryInformationJobObject")
	procAssignProcessToJobObject  = modKernel32.NewProc("AssignProcessToJobObject")
	procOpenProcess               = modKernel32.NewProc("OpenProcess")
)

// processAccess — PROCESS_SET_QUOTA | PROCESS_TERMINATE (та же маска, что
// у childproc: достаточна для назначения заданию и завершения процесса).
const processAccess = 0x0101

// Start suspended. No module instruction runs before assignment to the Job.
func startLimited(cmd *exec.Cmd, lim Limits) (func(), Applied, *Diagnostics, error) {
	applied := Applied{}
	diag := &Diagnostics{}
	job, _, err := procCreateJobObject.Call(0, 0)
	if job == 0 {
		return nil, applied, diag, err
	}
	release := func() { syscall.CloseHandle(syscall.Handle(job)) }
	var limits extendedLimitInformation
	limits.basic.limitFlags = jobObjectLimitKillOnClose
	if lim.MaxMemoryBytes > 0 {
		limits.basic.limitFlags |= jobObjectLimitJobMemory
		limits.jobMem = uintptr(lim.MaxMemoryBytes)
		applied.Memory = true
	}
	if lim.MaxProcesses > 0 {
		limits.basic.limitFlags |= jobObjectLimitActiveProcess
		limits.basic.activeProcessLimit = uint32(lim.MaxProcesses)
		applied.Processes = true
	}
	ok, _, err := procSetInformationJobObject.Call(
		job, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits))
	if ok == 0 {
		release()
		return nil, applied, diag, err
	}
	if lim.MaxCPUPercent > 0 {
		// JobObjectCpuRateControlInformation, ENABLE | HARD_CAP, hundredths of a percent.
		rate := struct{ Flags, Rate uint32 }{5, uint32(lim.MaxCPUPercent) * 100}
		if ok, _, e := procSetInformationJobObject.Call(job, 15, uintptr(unsafe.Pointer(&rate)), unsafe.Sizeof(rate)); ok == 0 {
			release()
			return nil, applied, diag, e
		}
		applied.CPU = true
		diag.Notes = append(diag.Notes, "cpu: hard cap")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 4}
	if err := cmd.Start(); err != nil {
		release()
		return nil, applied, diag, err
	}
	proc, _, err := procOpenProcess.Call(uintptr(processAccess), 0, uintptr(cmd.Process.Pid))
	if proc == 0 {
		cmd.Process.Kill()
		cmd.Wait()
		release()
		return nil, applied, diag, err
	}
	defer syscall.CloseHandle(syscall.Handle(proc))
	ok, _, err = procAssignProcessToJobObject.Call(job, uintptr(proc))
	if ok == 0 {
		cmd.Process.Kill()
		cmd.Wait()
		release()
		return nil, applied, diag, err
	}
	if err := resumePrimary(uint32(cmd.Process.Pid)); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		release()
		return nil, applied, diag, err
	}
	// Освобождение: диагностика пиковых значений до закрытия дескриптора.
	return func() {
		queryJobDiagnostics(job, lim, diag)
		release()
	}, applied, diag, nil
}

// queryJobDiagnostics — пиковая память задания и признак достижения
// лимита памяти.
func queryJobDiagnostics(job uintptr, lim Limits, diag *Diagnostics) {
	var out extendedLimitInformation
	ok, _, _ := procQueryInformationJobObject.Call(
		job, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&out)), unsafe.Sizeof(out), 0)
	if ok == 0 {
		return
	}
	diag.PeakMemoryBytes = int64(out.peakJobMem)
	if lim.MaxMemoryBytes > 0 && int64(out.peakJobMem) >= lim.MaxMemoryBytes {
		diag.MemoryLimitHit = true
	}
}

// The initial thread is suspended and the process has not executed user code.
func resumePrimary(pid uint32) error {
	snap, _, e := modKernel32.NewProc("CreateToolhelp32Snapshot").Call(4, 0)
	if syscall.Handle(snap) == syscall.InvalidHandle {
		return e
	}
	defer syscall.CloseHandle(syscall.Handle(snap))
	var entry struct{ Size, Usage, ID, Owner, Base, Delta, Flags uint32 }
	for fn := modKernel32.NewProc("Thread32First"); ; fn = modKernel32.NewProc("Thread32Next") {
		entry.Size = uint32(unsafe.Sizeof(entry))
		if ok, _, err := fn.Call(snap, uintptr(unsafe.Pointer(&entry))); ok == 0 {
			return err
		}
		if entry.Owner != pid {
			continue
		}
		thread, _, err := modKernel32.NewProc("OpenThread").Call(0x802, 0, uintptr(entry.ID))
		if thread == 0 {
			return err
		}
		defer syscall.CloseHandle(syscall.Handle(thread))
		if owner, _, _ := modKernel32.NewProc("GetProcessIdOfThread").Call(thread); owner != uintptr(pid) {
			return syscall.EINVAL
		}
		if prev, _, _ := modKernel32.NewProc("ResumeThread").Call(thread); prev != 1 {
			return syscall.EINVAL
		}
		return nil
	}
}
