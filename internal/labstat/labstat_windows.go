//go:build windows

package labstat

import (
	"errors"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	ntdll                    = syscall.NewLazyDLL("ntdll.dll")
	psapi                    = syscall.NewLazyDLL("psapi.dll")
	procOpenProcess          = kernel32.NewProc("OpenProcess")
	procCloseHandle          = kernel32.NewProc("CloseHandle")
	procGetProcessTimes      = kernel32.NewProc("GetProcessTimes")
	procGetProcessHandleCnt  = kernel32.NewProc("GetProcessHandleCount")
	procGetProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
	procNtQuerySystemInfo    = ntdll.NewProc("NtQuerySystemInformation")
	procNtGetNextThread      = ntdll.NewProc("NtGetNextThread")
	procCreateToolhelp32     = kernel32.NewProc("CreateToolhelp32Snapshot")
	procThread32First        = kernel32.NewProc("Thread32First")
	procThread32Next         = kernel32.NewProc("Thread32Next")
)

const (
	processQueryInformation         = 0x0400
	processQueryLimitedInfo         = 0x1000
	processVMRead                   = 0x0010
	threadQueryLimitedInfo          = 0x0800
	statusNoMoreEntries     uint32  = 0x8000001A
	th32csSnapThread                = 0x00000004
	invalidHandleValue      uintptr = ^uintptr(0)
)

type filetime struct{ low, high uint32 }

func (f filetime) nanosec() int64 {
	return (int64(f.high)<<32 | int64(f.low)) * 100
}

// processMemoryCounters mirrors PROCESS_MEMORY_COUNTERS from psapi.h.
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

// threadEntry32 mirrors THREADENTRY32 from tlhelp32.h.
type threadEntry32 struct {
	size           uint32
	cntUsage       uint32
	threadID       uint32
	ownerProcessID uint32
	basePri        int32
	deltaPri       int32
	flags          uint32
}

// Read returns the current cumulative counters of pid. Query rights only:
// the process is not modified or suspended.
func Read(pid int) (Counter, error) {
	c, threadsOK, err := readBase(pid)
	if err != nil {
		return Counter{}, err
	}
	if !threadsOK {
		threads, terr := countThreads(uint32(pid))
		if terr != nil {
			return Counter{}, terr
		}
		c.Threads = threads
	}
	return c, nil
}

// ReadMany читает несколько процессов; на Windows чтение одного процесса
// дёшево (NtGetNextThread вместо общесистемного Toolhelp-снимка), поэтому
// пакетный вызов — просто последовательность Read с теми же ошибками по PID.
func ReadMany(pids []int) (map[int]Counter, map[int]error) {
	out := make(map[int]Counter, len(pids))
	errs := make(map[int]error)
	for _, pid := range pids {
		c, err := Read(pid)
		if err != nil {
			errs[pid] = err
			continue
		}
		out[pid] = c
	}
	return out, errs
}

// readBase читает CPU-время, RSS, handles и число потоков процесса.
// threadsOK=false — API перечисления потоков не сработал (нужен резерв).
func readBase(pid int) (Counter, bool, error) {
	if pid <= 0 {
		return Counter{}, false, errors.New("labstat: invalid pid")
	}
	access := uintptr(processQueryInformation | processQueryLimitedInfo | processVMRead)
	h, _, err := procOpenProcess.Call(access, 0, uintptr(uint32(pid)))
	if h == 0 {
		// Some protected processes only grant limited query rights.
		h, _, err = procOpenProcess.Call(uintptr(processQueryLimitedInfo), 0, uintptr(uint32(pid)))
		if h == 0 {
			return Counter{}, false, err
		}
	}
	defer procCloseHandle.Call(h)

	var creation, exit, kernel, user filetime
	ok, _, terr := procGetProcessTimes.Call(h,
		uintptr(unsafe.Pointer(&creation)), uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if ok == 0 {
		return Counter{}, false, terr
	}
	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	ok, _, merr := procGetProcessMemoryInfo.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.cb))
	if ok == 0 {
		return Counter{}, false, merr
	}
	var handles uint32
	if r, _, herr := procGetProcessHandleCnt.Call(h, uintptr(unsafe.Pointer(&handles))); r == 0 {
		return Counter{}, false, herr
	}
	threads, tok := ntThreadCountHandle(h)
	return Counter{
		At:       time.Now(),
		CPUTime:  time.Duration(kernel.nanosec() + user.nanosec()),
		RSSBytes: uint64(pmc.workingSetSize),
		Handles:  int(handles),
		Threads:  threads,
	}, tok, nil
}

// countThreadHandles проходит цепочку NtGetNextThread и закрывает каждый
// полученный хэндл потока РОВНО один раз. nextFn(prev) возвращает (next,
// status) — семантика NtGetNextThread; closeFn закрывает хэндл. Хэндл cur
// обнуляется сразу после закрытия, поэтому завершающая итерация (status≠0)
// и пост-цикловый close не закрывают его повторно. Вынесено отдельно для
// детерминированного unit-теста (реальный NtGetNextThread не подменяется).
func countThreadHandles(nextFn func(prev uintptr) (uintptr, uint32), closeFn func(uintptr)) (int, bool) {
	var cur uintptr
	n := 0
	for i := 0; i < 65536; i++ {
		next, st32 := nextFn(cur)
		if cur != 0 {
			closeFn(cur)
			cur = 0
		}
		if st32 != 0 {
			if i == 0 && st32 != statusNoMoreEntries {
				// Первый же вызов не сработал (API недоступен/нет прав) —
				// нужен резервный путь.
				return 0, false
			}
			break
		}
		if next == 0 {
			break
		}
		cur = next
		n++
	}
	if cur != 0 {
		closeFn(cur)
	}
	return n, true
}

// ntThreadCountHandle считает потоки конкретного процесса через
// NtGetNextThread(ProcessHandle, …): ~0.01 мс на процесс вместо ~40 мс
// общесистемного Toolhelp-снимка или ~7 мс NtQuerySystemInformation.
// Возвращаемые хэндлы потоков закрываются ровно один раз (countThreadHandles).
func ntThreadCountHandle(h uintptr) (int, bool) {
	return countThreadHandles(func(prev uintptr) (uintptr, uint32) {
		var next uintptr
		st, _, _ := procNtGetNextThread.Call(h, prev, threadQueryLimitedInfo, 0, 0, uintptr(unsafe.Pointer(&next)))
		return next, uint32(st)
	}, func(th uintptr) {
		procCloseHandle.Call(th)
	})
}

// countThreads counts live OS threads owned by pid. Основной путь в Read —
// NtGetNextThread по уже открытому хэндлу процесса (readBase →
// ntThreadCountHandle, ~0.01 мс). Здесь резерв, если он не сработал:
// NtQuerySystemInformation(SystemProcessInformation) одним вызовом, затем
// Toolhelp-снимок всех потоков системы (~40 мс на машине с тысячами потоков —
// при сэмплинге каждые 5 с сам съедал бы проценты ядра, искажая бюджет CPU).
func countThreads(pid uint32) (int, error) {
	if n, ok := ntThreadCount(pid); ok {
		return n, nil
	}
	return toolhelpThreadCount(pid)
}

const (
	ntStatusInfoLengthMismatch = 0xC0000004
	systemProcessInformation   = 5
)

// ntThreadCount читает NumberOfThreads одного процесса.
func ntThreadCount(pid uint32) (int, bool) {
	threads, ok := ntThreadCounts()
	if !ok {
		return 0, false
	}
	n, found := threads[pid]
	if !found {
		return 0, false
	}
	return int(n), true
}

// ntThreadCounts читает NumberOfThreads всех процессов из одного снимка
// SYSTEM_PROCESS_INFORMATION (x64). Смещения фиксированы для x64:
// NextEntryOffset=0x00 (ULONG), NumberOfThreads=0x04 (ULONG),
// UniqueProcessId=0x50 (HANDLE, 8 байт).
func ntThreadCounts() (map[uint32]uint32, bool) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, false
	}
	size := uintptr(256 << 10)
	for attempt := 0; attempt < 4; attempt++ {
		buf := make([]byte, size)
		var retLen uint32
		status, _, _ := procNtQuerySystemInfo.Call(systemProcessInformation, uintptr(unsafe.Pointer(&buf[0])), size, uintptr(unsafe.Pointer(&retLen)))
		if uint32(status) == ntStatusInfoLengthMismatch {
			size = uintptr(retLen) + 64<<10
			continue
		}
		if status != 0 {
			return nil, false
		}
		out := make(map[uint32]uint32, 256)
		off := 0
		for off+0x58 <= len(buf) {
			next := int(*(*uint32)(unsafe.Pointer(&buf[off])))
			threads := *(*uint32)(unsafe.Pointer(&buf[off+4]))
			entryPID := *(*uint64)(unsafe.Pointer(&buf[off+0x50]))
			if entryPID != 0 {
				out[uint32(entryPID)] = threads
			}
			if next <= 0 || off+next > len(buf) {
				break
			}
			off += next
		}
		return out, true
	}
	return nil, false
}

// toolhelpThreadCount — резервный подсчёт потоков через Toolhelp-снимок.
func toolhelpThreadCount(pid uint32) (int, error) {
	snap, _, err := procCreateToolhelp32.Call(th32csSnapThread, 0)
	if snap == 0 || snap == invalidHandleValue {
		return 0, err
	}
	defer procCloseHandle.Call(snap)
	entry := threadEntry32{size: uint32(unsafe.Sizeof(threadEntry32{}))}
	ok, _, ferr := procThread32First.Call(snap, uintptr(unsafe.Pointer(&entry)))
	if ok == 0 {
		return 0, ferr
	}
	n := 0
	for {
		if entry.ownerProcessID == pid {
			n++
		}
		entry.size = uint32(unsafe.Sizeof(threadEntry32{}))
		ok, _, _ = procThread32Next.Call(snap, uintptr(unsafe.Pointer(&entry)))
		if ok == 0 {
			break
		}
	}
	return n, nil
}
