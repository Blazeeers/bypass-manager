package main

import (
	"os"
	"strconv"
	"strings"
)

func omarchyNetworkCaps() bool {
	if os.Getenv("OMARCHY_TUN_SERVICE") != "1" {
		return false
	}
	data, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return false
	}
	const required = 1<<12 | 1<<13 // CAP_NET_ADMIN and CAP_NET_RAW
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "CapEff:"); ok {
			bits, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			return err == nil && bits&required == required
		}
	}
	return false
}
