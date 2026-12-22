//go:build lab

package main

import (
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseProcNetTCPPorts(t *testing.T) {
	sample := strings.Join([]string{
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 100 1 0 0",
		"   1: 0100007F:1F91 0100007F:0050 06 00000000:00000000 03:00000000 00000000     0        0 0 2 0 0",
		"   2: 0100007F:1F91 0100007F:0051 06 00000000:00000000 03:00000000 00000000     0        0 0 3 0 0",
		"   3: 0100007F:1F92 0100007F:0050 01 00000000:00000000 03:00000000 00000000     0        0 0 4 0 0",
		"   4: 0100007F:1F93 0100007F:0050 06 00000000:00000000 03:00000000 00000000     0        0 0 5 0 0",
		"garbage line",
	}, "\n")
	ports := map[uint16]struct{}{}
	parseProcNetTCPPorts(sample, ports)
	if len(ports) != 2 {
		t.Fatalf("TIME_WAIT портов %d (%v), ожидалось 2 (0x1F91, 0x1F93)", len(ports), ports)
	}
	if _, ok := ports[0x1F91]; !ok {
		t.Fatal("нет порта 0x1F91 (повтор строки должен схлопнуться)")
	}
	if _, ok := ports[0x1F93]; !ok {
		t.Fatal("нет порта 0x1F93")
	}
	if _, ok := ports[0x1F90]; ok {
		t.Fatal("LISTEN 0A попал в TIME_WAIT")
	}
	if _, ok := ports[0x1F92]; ok {
		t.Fatal("ESTABLISHED 01 попал в TIME_WAIT")
	}
}

// buildTcpTable собирает синтетический MIB_TCPTABLE_OWNER_PID: dwNumEntries
// (offset 0), строки по 24 байта с offset 4; state — offset 0 строки,
// dwLocalPort — offset 8 (network byte order в младших 16 битах).
func buildTcpTable(rows ...struct{ state, port uint16 }) []byte {
	buf := make([]byte, 4+len(rows)*tcpRowOwnerPidSize)
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(rows)))
	for i, r := range rows {
		off := 4 + i*tcpRowOwnerPidSize
		row := buf[off : off+tcpRowOwnerPidSize]
		binary.LittleEndian.PutUint32(row[0:4], uint32(r.state))
		raw := r.port<<8 | r.port>>8 // network order в младших 16 битах DWORD
		binary.LittleEndian.PutUint32(row[8:12], uint32(raw))
		binary.LittleEndian.PutUint32(row[20:24], uint32(1000+i))
	}
	return buf
}

func TestParseTcpTableTimeWaitPorts(t *testing.T) {
	buf := buildTcpTable(
		struct{ state, port uint16 }{11, 8080},
		struct{ state, port uint16 }{11, 8080}, // дубль local port
		struct{ state, port uint16 }{1, 9090},  // ESTABLISHED — мимо
		struct{ state, port uint16 }{11, 443},
	)
	buf = append(buf, 0xAA, 0xBB) // хвост сверх заявленного размера допустим
	ports, err := parseTcpTableTimeWaitPorts(buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 2 {
		t.Fatalf("портов %d (%v), ожидалось 2 (8080, 443)", len(ports), ports)
	}
	if _, ok := ports[8080]; !ok {
		t.Fatal("нет порта 8080 (network order / дубль)")
	}
	if _, ok := ports[443]; !ok {
		t.Fatal("нет порта 443")
	}
	if _, ok := ports[9090]; ok {
		t.Fatal("ESTABLISHED попал в TIME_WAIT")
	}
	// 0 строк — пустое множество без ошибки.
	empty, err := parseTcpTableTimeWaitPorts([]byte{0, 0, 0, 0})
	if err != nil || len(empty) != 0 {
		t.Fatalf("0 строк: ports=%v err=%v", empty, err)
	}
	// Обрезанный заголовок и обрезанные строки — ошибка с кодом 87.
	for name, bad := range map[string][]byte{
		"заголовок": {1, 2, 3},
		"строки":    buildTcpTable(struct{ state, port uint16 }{11, 1}, struct{ state, port uint16 }{11, 2})[:4+tcpRowOwnerPidSize+12],
	} {
		if _, err := parseTcpTableTimeWaitPorts(bad); err == nil {
			t.Fatalf("%s: ошибка не возвращена", name)
		} else if timeWaitErrorCode(err) != 87 {
			t.Fatalf("%s: код=%d, ожидалось 87 (%v)", name, timeWaitErrorCode(err), err)
		}
	}
}

type fakeTwClock struct{ t time.Time }

func (c *fakeTwClock) now() time.Time { return c.t }
func (c *fakeTwClock) sleep(d time.Duration) {
	c.t = c.t.Add(d)
}

func TestWaitTimeWaitBelow(t *testing.T) {
	base := time.Unix(1700000000, 0)

	t.Run("ждёт до падения ниже порога", func(t *testing.T) {
		seq := []int{36800, 35000, 28000}
		idx := 0
		count := func() (int, error) {
			if idx >= len(seq) {
				return seq[len(seq)-1], nil
			}
			v := seq[idx]
			idx++
			return v, nil
		}
		clk := &fakeTwClock{t: base}
		var msg string
		waited := waitTimeWaitBelowWith(count, 30000, 3*time.Minute, 2*time.Second, clk.sleep, clk.now, func(s string) { msg = s })
		if waited != 4*time.Second {
			t.Fatalf("ждали %s, ожидалось 4s", waited)
		}
		if !strings.Contains(msg, "36800 → 28000") || !strings.Contains(msg, "ждали 4.0 с") {
			t.Fatalf("сообщение: %q", msg)
		}
		if idx != 3 {
			t.Fatalf("опросов %d, ожидалось 3", idx)
		}
	})

	t.Run("уважает maxWait", func(t *testing.T) {
		calls := 0
		count := func() (int, error) { calls++; return 40000, nil }
		clk := &fakeTwClock{t: base}
		var msg string
		waited := waitTimeWaitBelowWith(count, 30000, 7*time.Second, 2*time.Second, clk.sleep, clk.now, func(s string) { msg = s })
		if waited != 7*time.Second {
			t.Fatalf("ждали %s, ожидалось ровно maxWait=7s", waited)
		}
		if clk.now().Sub(base) != 7*time.Second {
			t.Fatalf("пауза %s, ожидалось 7s", clk.now().Sub(base))
		}
		if !strings.Contains(msg, "лимит ожидания") || !strings.Contains(msg, "40000 → 40000") {
			t.Fatalf("сообщение: %q", msg)
		}
	})

	t.Run("poll<=0 даёт 2s по умолчанию", func(t *testing.T) {
		seq := []int{40000, 25000}
		idx := 0
		count := func() (int, error) {
			v := seq[idx]
			if idx+1 < len(seq) {
				idx++
			}
			return v, nil
		}
		var sleeps []time.Duration
		clk := &fakeTwClock{t: base}
		waited := waitTimeWaitBelowWith(count, 30000, time.Minute, 0, func(d time.Duration) {
			sleeps = append(sleeps, d)
			clk.sleep(d)
		}, clk.now, nil)
		if waited != 2*time.Second || len(sleeps) != 1 || sleeps[0] != 2*time.Second {
			t.Fatalf("poll<=0: waited=%s sleeps=%v", waited, sleeps)
		}
	})

	t.Run("счётчик недоступен сразу", func(t *testing.T) {
		slept := 0
		clk := &fakeTwClock{t: base}
		var msg string
		waited := waitTimeWaitBelowWith(func() (int, error) { return 0, &timeWaitError{Code: 5, Msg: "api"} }, 20000, time.Minute, 2*time.Second,
			func(d time.Duration) { slept++; clk.sleep(d) }, clk.now, func(s string) { msg = s })
		if waited != 0 || slept != 0 {
			t.Fatalf("ошибка счётчика: waited=%s slept=%d", waited, slept)
		}
		if msg != "счётчик TIME_WAIT-портов недоступен (код 5): остывание не выполнялось" {
			t.Fatalf("сообщение: %q", msg)
		}
	})

	t.Run("счётчик не поддерживается", func(t *testing.T) {
		var msg string
		clk := &fakeTwClock{t: base}
		waited := waitTimeWaitBelowWith(func() (int, error) { return 0, errTimeWaitUnsupported }, 20000, time.Minute, 2*time.Second,
			clk.sleep, clk.now, func(s string) { msg = s })
		if waited != 0 || !strings.Contains(msg, "не поддерживается") || !strings.Contains(msg, "остывание не выполнялось") {
			t.Fatalf("unsupported: waited=%s msg=%q", waited, msg)
		}
	})

	t.Run("счётчик стал недоступен во время ожидания", func(t *testing.T) {
		calls := 0
		count := func() (int, error) {
			calls++
			if calls == 1 {
				return 40000, nil
			}
			return 0, &timeWaitError{Code: 7, Msg: "api"}
		}
		clk := &fakeTwClock{t: base}
		var msg string
		waited := waitTimeWaitBelowWith(count, 20000, time.Minute, 2*time.Second, clk.sleep, clk.now, func(s string) { msg = s })
		if waited != 2*time.Second {
			t.Fatalf("ждали %s, ожидалось 2s", waited)
		}
		if !strings.Contains(msg, "счётчик недоступен (код 7) во время ожидания") || !strings.Contains(msg, "ждали 2.0 с") {
			t.Fatalf("сообщение: %q", msg)
		}
		if calls != 2 {
			t.Fatalf("опросов %d, ожидалось 2", calls)
		}
	})

	t.Run("count<=limit не ждёт", func(t *testing.T) {
		slept := 0
		clk := &fakeTwClock{t: base}
		reported := false
		waited := waitTimeWaitBelowWith(func() (int, error) { return 30000, nil }, 30000, time.Minute, 2*time.Second,
			func(d time.Duration) { slept++; clk.sleep(d) }, clk.now, func(string) { reported = true })
		if waited != 0 || slept != 0 || reported {
			t.Fatalf("count<=limit: waited=%s slept=%d reported=%v", waited, slept, reported)
		}
	})

	t.Run("ошибка не ошибка: errors.Is unsupported", func(t *testing.T) {
		if !errors.Is(errTimeWaitUnsupported, errTimeWaitUnsupported) {
			t.Fatal("errors.Is сломан")
		}
	})
}

// TestCountTimeWaitLive запускается вручную с BM_LAB_LIVE_TW=1 после
// massConnect-прогона: проверяет, что счётчик доступен и видит TIME_WAIT.
func TestCountTimeWaitLive(t *testing.T) {
	if os.Getenv("BM_LAB_LIVE_TW") == "" {
		t.Skip("живая проверка: задайте BM_LAB_LIVE_TW=1 после massConnect-прогона")
	}
	n, err := countTimeWaitLocalPorts()
	if err != nil || n <= 0 {
		t.Fatalf("countTimeWaitLocalPorts() = %d, err=%v; ожидались TIME_WAIT-порты", n, err)
	}
	t.Logf("TIME_WAIT local ports: %d", n)
}
