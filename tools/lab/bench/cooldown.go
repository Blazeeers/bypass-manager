//go:build lab

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// massConnectTimeWaitLimit — порог числа различных локальных портов в
// TIME_WAIT перед каждым замером massConnect. Замер D (8000 потоков: warmup
// 2000 + 6000) занимает ~24 тыс. портов (× 3 локальных звена), потолок
// динамического диапазона Windows 55 535: 20 000 + 24 000 = 44 000 с запасом
// ~11,5 тыс. Спад 48k→29k занял ~70 с, до 20k укладывается в maxWait 3 мин.
const massConnectTimeWaitLimit = 20000

// Раскладка MIB_TCPROW_OWNER_PID / MIB_TCPTABLE_OWNER_PID (IPv4).
const (
	tcpRowOwnerPidSize  = 24
	mibTcpStateTimeWait = 11
)

// timeWaitError — ошибка счётчика TIME_WAIT с числовым кодом для отчёта.
type timeWaitError struct {
	Code int
	Msg  string
}

func (e *timeWaitError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("код %d", e.Code)
	}
	return fmt.Sprintf("%s (код %d)", e.Msg, e.Code)
}

// errTimeWaitUnsupported — счётчик недоступен по природе ОС (не ошибка).
var errTimeWaitUnsupported = &timeWaitError{Code: -1, Msg: "не поддерживается"}

func timeWaitErrorCode(err error) int {
	var te *timeWaitError
	if errors.As(err, &te) {
		return te.Code
	}
	return -1
}

// timeWaitUnavailableLine — строка для лога/notes, когда счётчик недоступен.
func timeWaitUnavailableLine(err error) string {
	if errors.Is(err, errTimeWaitUnsupported) || timeWaitErrorCode(err) < 0 {
		return "счётчик TIME_WAIT-портов недоступен (не поддерживается): остывание не выполнялось"
	}
	return fmt.Sprintf("счётчик TIME_WAIT-портов недоступен (код %d): остывание не выполнялось", timeWaitErrorCode(err))
}

// parseTcpTableTimeWaitPorts — чистая функция разбора буфера
// MIB_TCPTABLE_OWNER_PID: dwNumEntries (4 байта) с offset 0, строки
// MIB_TCPROW_OWNER_PID (24 байта) с offset 4; state=11 (TIME_WAIT); порт —
// младшие 16 бит dwLocalPort в network byte order. Возвращает множество
// различных локальных портов TIME_WAIT.
func parseTcpTableTimeWaitPorts(buf []byte) (map[uint16]struct{}, error) {
	if len(buf) < 4 {
		return nil, &timeWaitError{Code: 87, Msg: "буфер таблицы TCP короче заголовка"}
	}
	rows := binary.LittleEndian.Uint32(buf[:4])
	need := uint64(4) + uint64(rows)*tcpRowOwnerPidSize
	if need > uint64(len(buf)) {
		return nil, &timeWaitError{Code: 87, Msg: "буфер таблицы TCP короче заявленного числа строк"}
	}
	ports := make(map[uint16]struct{})
	for i := uint32(0); i < rows; i++ {
		off := 4 + int(i)*tcpRowOwnerPidSize
		row := buf[off : off+tcpRowOwnerPidSize]
		if binary.LittleEndian.Uint32(row[0:4]) != mibTcpStateTimeWait {
			continue
		}
		dwLocalPort := binary.LittleEndian.Uint32(row[8:12])
		raw := uint16(dwLocalPort & 0xFFFF)
		port := raw<<8 | raw>>8
		ports[port] = struct{}{}
	}
	return ports, nil
}

// parseProcNetTCPPorts добавляет в множество локальные порты строк
// /proc/net/tcp(6) в состоянии 06 (TIME_WAIT). Формат local_address —
// hex-адрес:hex-порт. Общий для Linux-счётчика и юнит-теста.
func parseProcNetTCPPorts(data string, ports map[uint16]struct{}) {
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		// fields[0] — sl, fields[1] — local_address, fields[3] — st.
		if fields[3] != "06" {
			continue
		}
		i := strings.LastIndexByte(fields[1], ':')
		if i < 0 || i+1 >= len(fields[1]) {
			continue
		}
		v, err := strconv.ParseUint(fields[1][i+1:], 16, 16)
		if err != nil {
			continue
		}
		ports[uint16(v)] = struct{}{}
	}
}

// waitTimeWaitBelow ждёт, пока число локальных портов в TIME_WAIT не станет
// <= limit, опрашивая счётчик каждые poll (<=0 — 2 с), но не дольше maxWait.
// Если счётчик недоступен/ошибка — не ждёт, возвращает 0 и один раз сообщает
// об этом через report. report вызывается один раз и при реальном ожидании.
func waitTimeWaitBelow(limit int, maxWait, poll time.Duration, report func(string)) time.Duration {
	return waitTimeWaitBelowWith(countTimeWaitLocalPorts, limit, maxWait, poll, time.Sleep, time.Now, report)
}

func waitTimeWaitBelowWith(countFn func() (int, error), limit int, maxWait, poll time.Duration,
	sleep func(time.Duration), now func() time.Time, report func(string)) time.Duration {
	first, err := countFn()
	if err != nil {
		if report != nil {
			report(timeWaitUnavailableLine(err))
		}
		return 0
	}
	if first <= limit {
		return 0
	}
	if poll <= 0 {
		poll = 2 * time.Second
	}
	start := now()
	last := first
	for {
		elapsed := now().Sub(start)
		if elapsed >= maxWait {
			if report != nil {
				report(fmt.Sprintf("TIME_WAIT-портов %d → %d, лимит ожидания %s исчерпан, ждали %.1f с", first, last, maxWait, elapsed.Seconds()))
			}
			return elapsed
		}
		step := poll
		if rest := maxWait - elapsed; step > rest {
			step = rest
		}
		sleep(step)
		c, cerr := countFn()
		if cerr != nil {
			waited := now().Sub(start)
			if report != nil {
				report(fmt.Sprintf("TIME_WAIT-портов %d → %d, счётчик недоступен (код %d) во время ожидания, ждали %.1f с",
					first, last, timeWaitErrorCode(cerr), waited.Seconds()))
			}
			return waited
		}
		last = c
		if c <= limit {
			waited := now().Sub(start)
			if report != nil {
				report(fmt.Sprintf("TIME_WAIT-портов %d → %d, ждали %.1f с", first, c, waited.Seconds()))
			}
			return waited
		}
	}
}
