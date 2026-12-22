//go:build lab && windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	iphlpapi                = syscall.NewLazyDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
)

const (
	afInet                = 2
	tcpTableOwnerPidAll   = 5
	errInsufficientBuffer = 122
)

// countTimeWaitLocalPorts — число различных локальных портов в состоянии
// TIME_WAIT по IPv4-таблице TCP (GetExtendedTcpTable,
// TCP_TABLE_OWNER_PID_ALL). Стенд работает только с 127.0.0.1 (IPv4),
// поэтому IPv6-таблица не входит. Ошибки API возвращаются как *timeWaitError
// с кодом (включая исчерпание 4 попыток роста буфера).
func countTimeWaitLocalPorts() (int, error) {
	var size uint32
	ret, _, lastErr := procGetExtendedTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0,
		uintptr(afInet), uintptr(tcpTableOwnerPidAll), 0)
	if ret != uintptr(errInsufficientBuffer) && ret != 0 {
		return 0, tcpTableCallError(ret, lastErr)
	}
	if size == 0 {
		return 0, &timeWaitError{Code: errInsufficientBuffer, Msg: "GetExtendedTcpTable вернул пустой размер таблицы"}
	}
	for attempt := 0; attempt < 4; attempt++ {
		buf := make([]byte, size)
		ret, _, lastErr = procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0,
			uintptr(afInet), uintptr(tcpTableOwnerPidAll), 0)
		if ret == uintptr(errInsufficientBuffer) {
			// Таблица выросла между вызовами: size обновлён, пробуем снова.
			continue
		}
		if ret != 0 {
			return 0, tcpTableCallError(ret, lastErr)
		}
		ports, perr := parseTcpTableTimeWaitPorts(buf)
		if perr != nil {
			return 0, perr
		}
		return len(ports), nil
	}
	return 0, &timeWaitError{Code: errInsufficientBuffer, Msg: "GetExtendedTcpTable: таблица не стабилизировалась за 4 попытки"}
}

func tcpTableCallError(ret uintptr, lastErr error) error {
	return &timeWaitError{
		Code: int(uint32(ret)),
		Msg:  fmt.Sprintf("GetExtendedTcpTable ret=%d lastErr=%v", uint32(ret), lastErr),
	}
}
