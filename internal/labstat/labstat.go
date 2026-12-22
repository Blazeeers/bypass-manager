// Package labstat reads per-process resource counters (CPU time, RSS,
// handles/file descriptors, threads) by PID for the §6 load stand.
//
// It is a measurement helper only: it never changes process state, opens
// processes with query rights, and on platforms without support returns an
// error so callers can leave the column empty instead of inventing numbers.
package labstat

import "time"

// Counter is one cumulative snapshot of a process.
type Counter struct {
	At       time.Time
	CPUTime  time.Duration
	RSSBytes uint64
	Handles  int
	Threads  int
}

// Delta is a per-interval rate derived from two consecutive Counters.
type Delta struct {
	CPUPct   float64 // % of one logical core over the interval
	RSSBytes uint64
	Handles  int
	Threads  int
	Valid    bool
}

// Diff computes CPU share (percent of one core) and instantaneous gauges
// between two samples of the same process. Missing/invalid values stay zero.
func Diff(prev, cur Counter) Delta {
	d := Delta{RSSBytes: cur.RSSBytes, Handles: cur.Handles, Threads: cur.Threads}
	wall := cur.At.Sub(prev.At)
	if wall > 0 && cur.CPUTime >= prev.CPUTime {
		d.CPUPct = float64(cur.CPUTime-prev.CPUTime) / float64(wall) * 100
		d.Valid = true
	}
	return d
}
