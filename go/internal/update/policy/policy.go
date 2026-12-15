// Package policy — политика автоматических обновлений (карточка I07):
// согласованные ручной и автоматический режимы, расписание, политика
// активной сессии, перенос проверки при недоступности сети, объединение
// совпадающих проверок. Настройка хранится один раз на установку
// (владелец — вызывающая сторона; здесь чистая логика с швом часов).
package policy

import "time"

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
	policy    Policy
	lastCheck time.Time
	inFlight  bool
	zero      time.Time
}

// NewScheduler — планировщик с политикой (значения по умолчанию приводятся).
func NewScheduler(p Policy) *Scheduler {
	p.withDefaults()
	return &Scheduler{policy: p, zero: time.Time{}}
}

// Policy — действующая политика (для отображения в интерфейсе).
func (s *Scheduler) Policy() Policy { return s.policy }

// Due — пора ли проверять: авто-режим по интервалу; ручная проверка —
// по намерению (вызывающая сторона), планировщик её не блокирует.
// ActiveSessionOnly — только при активной сессии.
func (s *Scheduler) Due(now time.Time, sessionActive bool) bool {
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
	s.inFlight = false
	if success {
		s.lastCheck = now
	}
}

// InFlight — проверка уже идёт (для интерфейса: один прогресс на оба клиента).
func (s *Scheduler) InFlight() bool { return s.inFlight }

// LastCheck — время последней успешной проверки.
func (s *Scheduler) LastCheck() time.Time { return s.lastCheck }
