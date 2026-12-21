package quality

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// BudgetSlidingWindowMinutes — длина скользящего окна бюджета
// диагностических загрузок: час из 60 минутных корзин (раздел 6 плана).
const BudgetSlidingWindowMinutes = 60

const budgetPersistVersion = 1

type budgetSlot struct {
	minute int64
	bytes  int64
}

// Budget — бюджет диагностических загрузок за скользящий час: 60 минутных
// корзин, резерв верхней оценки до старта задачи и учёт фактически
// прочитанного. Лимит задаётся в байтах (automation.BudgetBytes).
//
// Время берётся из now (инъекция часов). Часы считаются не убывающими:
// перевод часов назад не освобождает уже израсходованное и не стирает
// корзины, а перевод вперёд двигает окно вперёд. Отрицательных величин нет:
// used/remaining/reserved зажаты в ноль.
type Budget struct {
	mu       sync.Mutex
	limit    int64
	now      func() time.Time
	slots    [BudgetSlidingWindowMinutes]budgetSlot
	lastMin  int64
	hasLast  bool
	reserved int64
	pending  []int64
}

// NewBudget — бюджет с лимитом байт за скользящий час. now — часы (nil —
// time.Now); отрицательный лимит равен нулю.
func NewBudget(limit int64, now func() time.Time) *Budget {
	if now == nil {
		now = time.Now
	}
	if limit < 0 {
		limit = 0
	}
	return &Budget{limit: limit, now: now}
}

func slotIndex(minute int64) int {
	idx := int(minute % BudgetSlidingWindowMinutes)
	if idx < 0 {
		idx += BudgetSlidingWindowMinutes
	}
	return idx
}

// minuteLocked — текущая минута с защитой от хода часов назад.
func (b *Budget) minuteLocked() int64 {
	m := b.now().Unix() / 60
	if !b.hasLast || m > b.lastMin {
		b.lastMin = m
		b.hasLast = true
	}
	return b.lastMin
}

func (b *Budget) usedLocked(m int64) int64 {
	var total int64
	for i := range b.slots {
		s := &b.slots[i]
		if s.bytes <= 0 || s.minute > m || m-s.minute >= BudgetSlidingWindowMinutes {
			continue
		}
		total += s.bytes
	}
	if total < 0 {
		return 0
	}
	return total
}

func (b *Budget) chargeLocked(m, n int64) {
	if n <= 0 {
		return
	}
	s := &b.slots[slotIndex(m)]
	if s.minute != m {
		*s = budgetSlot{minute: m}
	}
	if s.bytes > (1<<62)-n {
		s.bytes = 1 << 62
		return
	}
	s.bytes += n
}

// SetLimit меняет лимит байт за скользящий час, сохраняя израсходованное.
// Отрицательный лимит равен нулю.
func (b *Budget) SetLimit(limit int64) {
	if limit < 0 {
		limit = 0
	}
	b.mu.Lock()
	b.limit = limit
	b.mu.Unlock()
}

// Limit — текущий лимит байт за скользящий час.
func (b *Budget) Limit() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit
}

// Used — израсходовано байт за скользящий час (без резервов).
func (b *Budget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usedLocked(b.minuteLocked())
}

// Remaining — свободно байт с учётом резервов; не меньше нуля.
func (b *Budget) Remaining() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.minuteLocked()
	rem := b.limit - b.usedLocked(m) - b.reserved
	if rem < 0 {
		return 0
	}
	return rem
}

// Reserve резервирует верхнюю оценку объёма n до старта задачи. false —
// лимит исчерпан или n не положительно; резерв не меняется.
func (b *Budget) Reserve(n int64) bool {
	if n <= 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.minuteLocked()
	used := b.usedLocked(m)
	if b.limit <= 0 || used > b.limit || b.reserved > b.limit-used {
		return false
	}
	free := b.limit - used - b.reserved
	if n > free {
		return false
	}
	if b.reserved > (1<<62)-n {
		return false
	}
	b.reserved += n
	b.pending = append(b.pending, n)
	return true
}

// Commit завершает последний резерв: излишек резерва возвращается, в
// текущую минутную корзину записывается фактически израсходованное used.
// Отрицательное used равно нулю, использованное не больше резерва (если
// резерв был) и не больше свободного остатка лимита.
func (b *Budget) Commit(used int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.minuteLocked()
	var reserved int64
	hasRes := len(b.pending) > 0
	if hasRes {
		reserved = b.pending[len(b.pending)-1]
		b.pending = b.pending[:len(b.pending)-1]
		b.reserved -= reserved
		if b.reserved < 0 {
			b.reserved = 0
		}
	}
	if used < 0 {
		used = 0
	}
	if hasRes && used > reserved {
		used = reserved
	}
	spent := b.usedLocked(m)
	if spent >= b.limit {
		return
	}
	if used > b.limit-spent {
		used = b.limit - spent
	}
	b.chargeLocked(m, used)
}

// Refund отменяет последний резерв без списания.
func (b *Budget) Refund() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return
	}
	res := b.pending[len(b.pending)-1]
	b.pending = b.pending[:len(b.pending)-1]
	b.reserved -= res
	if b.reserved < 0 {
		b.reserved = 0
	}
}

type budgetSnapshot struct {
	Version int              `json:"version"`
	Buckets []budgetSlotJSON `json:"buckets"`
}

type budgetSlotJSON struct {
	Minute int64 `json:"minute"`
	Bytes  int64 `json:"bytes"`
}

// Persist — сериализация израсходованного по минутным корзинам в JSON
// (для сохранения бюджета при перезапуске и смене сети). Резервы
// выполняющейся задачи не сохраняются: после перезапуска задачи нет.
func (b *Budget) Persist() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.minuteLocked()
	snap := budgetSnapshot{Version: budgetPersistVersion, Buckets: []budgetSlotJSON{}}
	for i := range b.slots {
		s := &b.slots[i]
		if s.bytes > 0 && s.minute <= m && m-s.minute < BudgetSlidingWindowMinutes {
			snap.Buckets = append(snap.Buckets, budgetSlotJSON{Minute: s.minute, Bytes: s.bytes})
		}
	}
	sort.Slice(snap.Buckets, func(i, j int) bool { return snap.Buckets[i].Minute < snap.Buckets[j].Minute })
	return json.Marshal(snap)
}

// FromJSON восстанавливает бюджет из Persist. bytes <= 0 отбрасываются,
// дубликаты минут суммируются, корзины старше окна выпадают при первом
// обращении к Used/Reserve. Некорректный JSON или чужая версия — ошибка.
func FromJSON(data []byte, limit int64, now func() time.Time) (*Budget, error) {
	var snap budgetSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("quality: бюджет: некорректный JSON: %w", err)
	}
	if snap.Version != budgetPersistVersion {
		return nil, fmt.Errorf("quality: бюджет: неподдерживаемая версия %d", snap.Version)
	}
	b := NewBudget(limit, now)
	for _, it := range snap.Buckets {
		if it.Bytes <= 0 {
			continue
		}
		slot := &b.slots[slotIndex(it.Minute)]
		switch {
		case slot.bytes > 0 && slot.minute == it.Minute:
			if slot.bytes > (1<<62)-it.Bytes {
				slot.bytes = 1 << 62
			} else {
				slot.bytes += it.Bytes
			}
		case slot.bytes == 0 || it.Minute > slot.minute:
			*slot = budgetSlot{minute: it.Minute, bytes: it.Bytes}
		}
	}
	return b, nil
}
