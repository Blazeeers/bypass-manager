//go:build linux

package labstat

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ReadMany читает несколько процессов (на Linux — независимые /proc).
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

// Read reads /proc/<pid>: utime+stime in clock ticks (USER_HZ=100),
// VmRSS in kB, open file descriptors and Threads.
func Read(pid int) (Counter, error) {
	if pid <= 0 {
		return Counter{}, errors.New("labstat: invalid pid")
	}
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return Counter{}, err
	}
	// comm may contain spaces/parentheses: split after the last ')'.
	s := string(stat)
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 || idx+2 > len(s) {
		return Counter{}, errors.New("labstat: malformed stat")
	}
	fields := strings.Fields(s[idx+2:])
	if len(fields) < 13 {
		return Counter{}, errors.New("labstat: short stat")
	}
	utime, _ := strconv.ParseInt(fields[11], 10, 64)
	stime, _ := strconv.ParseInt(fields[12], 10, 64)
	// USER_HZ is 100 on Linux for /proc/<pid>/stat.
	cpu := time.Duration(utime+stime) * 10 * time.Millisecond

	status, err := os.ReadFile(dir + "/status")
	if err != nil {
		return Counter{}, err
	}
	var rss uint64
	var threads int
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				kb, _ := strconv.ParseUint(f[0], 10, 64)
				rss = kb * 1024
			}
		}
		if v, ok := strings.CutPrefix(line, "Threads:"); ok {
			threads, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	ents, err := os.ReadDir(filepath.Join(dir, "fd"))
	if err != nil {
		return Counter{}, err
	}
	return Counter{At: time.Now(), CPUTime: cpu, RSSBytes: rss, Handles: len(ents), Threads: threads}, nil
}
