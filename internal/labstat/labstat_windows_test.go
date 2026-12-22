//go:build windows

package labstat

import "testing"

// TestCountThreadHandlesClosesOnce — каждый хэндл потока из цепочки
// NtGetNextThread закрывается ровно один раз: завершающая итерация со
// статусом «больше нет» не должна повторно закрывать последний хэндл
// (регрессия двойного CloseHandle). Сценарий детерминирован: nextFn
// имитирует семантику NtGetNextThread без реальных хэндлов.
func TestCountThreadHandlesClosesOnce(t *testing.T) {
	handles := []uintptr{101, 102, 103, 104, 105, 106}
	closed := map[uintptr]int{}
	total := 0
	idx := 0
	nextFn := func(prev uintptr) (uintptr, uint32) {
		// Как NtGetNextThread: prev — ранее открытый хэндл (или 0 в начале);
		// на 7-м вызове возвращает STATUS_NO_MORE_ENTRIES.
		if idx >= len(handles) {
			return 0, statusNoMoreEntries
		}
		h := handles[idx]
		idx++
		return h, 0
	}
	closeFn := func(h uintptr) {
		closed[h]++
		total++
	}
	n, ok := countThreadHandles(nextFn, closeFn)
	if !ok || n != len(handles) {
		t.Fatalf("countThreadHandles = (%d, %v), хотим (%d, true)", n, ok, len(handles))
	}
	if total != len(handles) {
		t.Fatalf("CloseHandle вызван %d раз, хотим ровно %d (двойное закрытие последнего хэндла?)", total, len(handles))
	}
	for _, h := range handles {
		if closed[h] != 1 {
			t.Fatalf("хэндл %d закрыт %d раз, хотим 1 (все закрытия: %v)", h, closed[h], closed)
		}
	}
}

// TestCountThreadHandlesEmptyAndFailure — пустая цепочка (сразу
// STATUS_NO_MORE_ENTRIES) даёт 0 потоков и успех; отказ на первом же вызове
// (API недоступен) — (0,false) без закрытий, чтобы Read ушёл в резерв.
func TestCountThreadHandlesEmptyAndFailure(t *testing.T) {
	closes := 0
	n, ok := countThreadHandles(func(prev uintptr) (uintptr, uint32) {
		return 0, statusNoMoreEntries
	}, func(uintptr) { closes++ })
	if !ok || n != 0 || closes != 0 {
		t.Fatalf("пустая цепочка: n=%d ok=%v closes=%d", n, ok, closes)
	}
	n, ok = countThreadHandles(func(prev uintptr) (uintptr, uint32) {
		return 0, 0xC0000001 // STATUS_UNSUCCESSFUL на первом вызове
	}, func(uintptr) { closes++ })
	if ok || n != 0 || closes != 0 {
		t.Fatalf("отказ первого вызова: n=%d ok=%v closes=%d", n, ok, closes)
	}
}
