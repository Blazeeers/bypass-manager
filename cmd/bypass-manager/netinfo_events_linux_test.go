//go:build linux

package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLinuxNetworkEventsWatchCancel — многократные watch/cancel: отмена ctx
// гарантированно закрывает канал (неблокирующий netlink-читатель просыпается
// не позже ~100 мс), дескриптор закрывается ровно один раз (единственный
// defer читателя), утечки fd нет. Требует Linux — на Windows только компиляция.
func TestLinuxNetworkEventsWatchCancel(t *testing.T) {
	countFDs := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return -1
		}
		return len(entries)
	}
	before := countFDs()
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		ch := linuxNetworkEvents(ctx)
		select {
		case _, ok := <-ch:
			if !ok {
				t.Fatalf("итерация %d: канал закрыт до отмены ctx (netlink недоступен?)", i)
			}
		case <-time.After(150 * time.Millisecond):
			// Событий нет — ожидаемо; проверяем, что канал ещё жив.
		}
		start := time.Now()
		cancel()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					goto closed
				}
			case <-deadline:
				t.Fatalf("итерация %d: канал не закрылся после отмены ctx", i)
			}
		}
	closed:
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("итерация %d: завершение после отмены заняло %v", i, d)
		}
	}
	// Даём deferred close отработать и сверяем число открытых дескрипторов.
	time.Sleep(50 * time.Millisecond)
	after := countFDs()
	if before >= 0 && after >= 0 && after > before+2 {
		t.Fatalf("утечка дескрипторов: до %d, после %d (20 циклов watch/cancel)", before, after)
	}
}
