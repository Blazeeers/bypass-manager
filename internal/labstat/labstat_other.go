//go:build !windows && !linux

package labstat

import "errors"

// Read is unsupported on this platform; callers leave the columns empty.
func Read(pid int) (Counter, error) {
	_ = pid
	return Counter{}, errors.New("labstat: unsupported platform")
}

// ReadMany is unsupported on this platform.
func ReadMany(pids []int) (map[int]Counter, map[int]error) {
	errs := make(map[int]error, len(pids))
	for _, pid := range pids {
		errs[pid] = errors.New("labstat: unsupported platform")
	}
	return map[int]Counter{}, errs
}
