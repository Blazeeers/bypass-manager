// Package policy — политика автоматических обновлений (карточка I07):
// согласованные ручной и автоматический режимы, расписание, политика
// активной сессии, перенос проверки при недоступности сети, объединение
// совпадающих проверок. Настройка хранится один раз на установку
// (владелец — вызывающая сторона; здесь чистая логика с швом часов).
package policy

import (
	"sync"
	"time"
)

// Mode — режим проверок.
type Mode string

const (
	ModeManual Mode = "manual" // только ручные проверки
	ModeAuto   Mode = "auto"   // расписание + ручные
)

// Policy — настройка обновлений (одна на установку).
type Policy struct {
	Mode              Mode
	Interval          time.Duration
	ActiveSessionOnly bool // проверка только при активной сессии
}

func (p *Policy) withDefaults() {
	if p.Mode == "" {
		p.Mode = ModeManual
	}
	if p.Interval <= 0 {
		p.Interval = 24 * time.Hour
	}
}

// Scheduler — расписание проверок: шов часов (тесты двигают время).
type Scheduler struct {
	mu        sync.Mutex
	policy    Policy
	lastCheck time.Time
	inFlight  bool
}

// NewScheduler — планировщик с политикой (значения по умолчанию приводятся).
func NewScheduler(p Policy) *Scheduler {
	p.withDefaults()
	return &Scheduler{policy: p}
}

// SetPolicy сохраняет сведения об активной и последней успешной проверках.
func (s *Scheduler) SetPolicy(p Policy) {
	p.withDefaults()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policy = p
}

func (s *Scheduler) Policy() Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policy
}

// Due — пора ли проверять: авто-режим по интервалу; ручная проверка —
// по намерению (вызывающая сторона), планировщик её не блокирует.
// ActiveSessionOnly — только при активной сессии.
func (s *Scheduler) Due(now time.Time, sessionActive bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policy.Mode != ModeAuto {
		return false
	}
	if s.policy.ActiveSessionOnly && !sessionActive {
		return false
	}
	return now.Sub(s.lastCheck) >= s.policy.Interval
}

// BeginCheck — объединение совпадающих проверок: если проверка уже идёт —
// false (второй запуск не создаётся, наблюдает за первой).
func (s *Scheduler) BeginCheck() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight {
		return false
	}
	s.inFlight = true
	return true
}

// EndCheck — завершение проверки: успех фиксирует время (следующая — через
// интервал); отказ (сеть недоступна) — перенос: время не фиксируется,
// проверка повторится по расписанию, без серии догоняющих установок.
func (s *Scheduler) EndCheck(now time.Time, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight = false
	if success {
		s.lastCheck = now
	}
}

// InFlight — проверка уже идёт (для интерфейса: один прогресс на оба клиента).
func (s *Scheduler) InFlight() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight
}

// LastCheck — время последней успешной проверки.
func (s *Scheduler) LastCheck() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCheck
}
