//go:build lab && windows

package main

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcess    = kernel32.NewProc("GetCurrentProcess")
	procGetProcessTimes      = kernel32.NewProc("GetProcessTimes")
	procGetProcessHandleCnt  = kernel32.NewProc("GetProcessHandleCount")
	psapi                    = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
	procQueryPerformanceCnt  = kernel32.NewProc("QueryPerformanceCounter")
	procQueryPerformanceFreq = kernel32.NewProc("QueryPerformanceFrequency")
	qpcFreq                  int64
)

func init() {
	var f int64
	if r, _, _ := procQueryPerformanceFreq.Call(uintptr(unsafe.Pointer(&f))); r != 0 && f > 0 {
		qpcFreq = f
	}
}

// nowNanos — монотонное высокоточное время (QPC) в наносекундах: время стены
// time.Now() на Windows бывает округлено до ~0,5 мс и не годится для RTT.
func nowNanos() int64 {
	if qpcFreq == 0 {
		return time.Now().UnixNano()
	}
	var c int64
	procQueryPerformanceCnt.Call(uintptr(unsafe.Pointer(&c)))
	sec := c / qpcFreq
	rem := c % qpcFreq
	return sec*1_000_000_000 + rem*1_000_000_000/qpcFreq
}

type filetime struct {
	low, high uint32
}

func (f filetime) nanosec() int64 {
	return (int64(f.high)<<32 | int64(f.low)) * 100
}

type processMemoryCounters struct {
	cb                      uint32
	pageFaultCount          uint32
	peakWorkingSetSize      uintptr
	workingSetSize          uintptr
	quotaPeakPagedPoolUsage uintptr
	quotaPagedPoolUsage     uintptr
	quotaPeakNonPagedUsage  uintptr
	quotaNonPagedPoolUsage  uintptr
	pagefileUsage           uintptr
	peakPagefileUsage       uintptr
	privateUsage            uintptr
}

// processCPU — суммарное процессорное время процесса (user+kernel) по всем
// потокам (GetProcessTimes). Делится на время стены и умножается на 100%.
func processCPU() time.Duration {
	var creation, exit, kernel, user filetime
	h, _, _ := procGetCurrentProcess.Call()
	r1, _, _ := procGetProcessTimes.Call(h,
		uintptr(unsafe.Pointer(&creation)), uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if r1 == 0 {
		return 0
	}
	return time.Duration(kernel.nanosec() + user.nanosec())
}

// processFDs — число открытых handles процесса (GetProcessHandleCount).
// На Windows сюда входят и handles потоков runtime, поэтому в проверке
// освобождения ресурсов допускается небольшой допуск.
func processFDs() int {
	var count uint32
	h, _, _ := procGetCurrentProcess.Call()
	r, _, _ := procGetProcessHandleCnt.Call(h, uintptr(unsafe.Pointer(&count)))
	if r == 0 {
		return -1
	}
	return int(count)
}

// processRSS — рабочий набор процесса (WorkingSetSize) через psapi.
func processRSS() uint64 {
	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	h, _, _ := procGetCurrentProcess.Call()
	r1, _, _ := procGetProcessMemoryInfo.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb))
	if r1 == 0 {
		return 0
	}
	return uint64(pmc.workingSetSize)
}
