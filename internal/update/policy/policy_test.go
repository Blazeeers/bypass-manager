package policy

import (
	"sync"
	"testing"
	"time"
)

// TestSchedulerConcurrentChecks — F5-08: 20 одновременных запросов —
// один полёт проверки (объединение совпадающих).
func TestSchedulerConcurrentChecks(t *testing.T) {
	s := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour})
	var wg sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.BeginCheck() {
				mu.Lock()
				started++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if started != 1 {
		t.Errorf("запущено проверок = %d, хотим 1", started)
	}
	if !s.InFlight() {
		t.Error("проверка не в полёте")
	}
}

// TestSchedulerPolicyChangeDuringCheck — F5-08: смена политики во время
// проверки; изменение часов назад не запускает проверку.
func TestSchedulerPolicyChangeDuringCheck(t *testing.T) {
	s := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour})
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.BeginCheck()
	s.SetPolicy(Policy{Mode: ModeManual, Interval: 2 * time.Hour})
	if s.Due(now.Add(time.Hour), true) {
		t.Error("manual-режим: Due сработала")
	}
	s.EndCheck(now, true)
	if s.Due(now.Add(-time.Hour), true) {
		t.Error("часы назад: Due сработала")
	}
	s.SetPolicy(Policy{Mode: ModeAuto, Interval: time.Hour})
	if !s.Due(now.Add(time.Hour), true) {
		t.Error("auto после интервала: Due не сработала")
	}
}

func TestSchedulerAuto(t *testing.T) {
	s := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour})
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if !s.Due(now, true) {
		t.Error("первая проверка после долгого простоя — пора")
	}
	if !s.BeginCheck() {
		t.Error("первый запуск — разрешён")
	}
	if s.BeginCheck() {
		t.Error("совпадающая проверка объединяется (второй запуск — нет)")
	}
	s.EndCheck(now, true)
	if s.Due(now, true) {
		t.Error("сразу после успеха — не пора (интервал)")
	}
	if !s.Due(now.Add(time.Hour), true) {
		t.Error("через интервал — пора")
	}
	if s.InFlight() {
		t.Error("после EndCheck проверка не в полёте")
	}
}

func TestSchedulerNoCatchUpStorm(t *testing.T) {
	// Сдвиг тестовых часов на несколько интервалов — одна проверка, не серия.
	s := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour})
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	future := now.Add(5 * time.Hour)
	if !s.Due(future, true) {
		t.Fatal("пора")
	}
	s.BeginCheck()
	s.EndCheck(future, true)
	// После одной проверки следующие Due — только через интервал.
	if s.Due(future.Add(time.Minute), true) {
		t.Error("догоняющая серия не допускается")
	}
	if !s.Due(future.Add(time.Hour+time.Minute), true) {
		t.Error("через интервал — пора")
	}
}

func TestSchedulerOfflineDefer(t *testing.T) {
	s := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour})
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.BeginCheck()
	s.EndCheck(now, false) // сеть недоступна — перенос, время не зафиксировано
	if !s.lastCheck.IsZero() {
		t.Error("отказ не должен фиксировать время проверки")
	}
	if !s.Due(now.Add(time.Minute), true) {
		t.Error("после отказа проверка переносится — скоро повтор")
	}
}

func TestSchedulerManualAndSession(t *testing.T) {
	s := NewScheduler(Policy{Mode: ModeManual})
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if s.Due(now.Add(48*time.Hour), true) {
		t.Error("ручной режим: планировщик не проверяет по расписанию")
	}
	s2 := NewScheduler(Policy{Mode: ModeAuto, Interval: time.Hour, ActiveSessionOnly: true})
	if s2.Due(now.Add(48*time.Hour), false) {
		t.Error("без активной сессии — не пора")
	}
	if !s2.Due(now.Add(48*time.Hour), true) {
		t.Error("с активной сессией — пора")
	}
}
