package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

// Read only the requested snapshot. These are interface counters and include
// probes, transport headers and retries, not user payload byte counts.
type counters struct {
	Source string `json:"source"`
	Index  int    `json:"ifindex"`
	RX     uint64 `json:"rx_bytes"`
	TX     uint64 `json:"tx_bytes"`
}

func parseStats(r io.Reader) (counters, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		name, fields, ok := strings.Cut(sc.Text(), ":")
		if !ok || strings.TrimSpace(name) != device {
			continue
		}
		values := strings.Fields(fields)
		if len(values) != 16 {
			break
		}
		rx, err := strconv.ParseUint(values[0], 10, 64)
		if err != nil {
			break
		}
		tx, err := strconv.ParseUint(values[8], 10, 64)
		if err != nil {
			break
		}
		return counters{Source: "linux_tun", RX: rx, TX: tx}, nil
	}
	return counters{}, errors.New("TUN counters unavailable")
}
func snapshot(g guard, h int64) (counters, error) {
	before, err := net.InterfaceByName(device)
	if err != nil {
		return counters{}, err
	}
	if err = checkRoute(binary("/usr/sbin/ip"), g.host); err != nil {
		return counters{}, err
	}
	f, err := os.Open("/proc/self/net/dev")
	if err != nil {
		return counters{}, err
	}
	defer f.Close()
	result, err := parseStats(f)
	if err != nil {
		return counters{}, err
	}
	after, err := net.InterfaceByName(device)
	if err != nil || before.Index != after.Index {
		return counters{}, conflict
	}
	if current, err := g.inspect(); err != nil || current != h {
		return counters{}, conflict
	}
	result.Index = before.Index
	return result, nil
}
