//go:build lab && linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// processCPU — суммарное процессорное время процесса (user+kernel) по всем
// потокам через getrusage(RUSAGE_SELF).
func processCPU() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

var monoBase = time.Now()

// nowNanos — монотонное время в наносекундах для измерения RTT.
func nowNanos() int64 { return int64(time.Since(monoBase)) }

// processFDs — число открытых файловых дескрипторов процесса.
func processFDs() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(entries)
}

// processRSS — резидентная память процесса из /proc/self/statm (второе поле — страницы).
func processRSS() uint64 {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	pages, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize())
}
