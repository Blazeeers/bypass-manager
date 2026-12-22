//go:build lab && linux

package main

import "os"

// countTimeWaitLocalPorts — число различных локальных портов TIME_WAIT по
// /proc/net/tcp и /proc/net/tcp6. Если не читается ни один файл — ошибка.
func countTimeWaitLocalPorts() (int, error) {
	ports := make(map[uint16]struct{})
	okAny := false
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		okAny = true
		parseProcNetTCPPorts(string(b), ports)
	}
	if !okAny {
		return 0, &timeWaitError{Code: 2, Msg: "не читается /proc/net/tcp(6)"}
	}
	return len(ports), nil
}
