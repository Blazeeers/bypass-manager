//go:build lab && !windows && !linux

package main

import (
	"runtime"
	"time"
)

// Заглушка для прочих ОС: процессорное время недоступно, RSS — MemStats.Sys.
func processCPU() time.Duration { return 0 }

var monoBase = time.Now()

func nowNanos() int64 { return int64(time.Since(monoBase)) }

func processFDs() int { return -1 }

func processRSS() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.Sys
}
