package quality

import (
	"testing"
	"time"
)

type budgetClock struct{ t time.Time }

func (c *budgetClock) now() time.Time      { return c.t }
func (c *budgetClock) add(d time.Duration) { c.t = c.t.Add(d) }

func newTestBudget(limit int64) (*Budget, *budgetClock) {
	clock := &budgetClock{t: time.Unix(1_700_000_040, 0)} // кратно минуте
	return NewBudget(limit, clock.now), clock
}

func TestBudgetReserveCommitRefund(t *testing.T) {
	b, _ := newTestBudget(1000)
	if b.Reserve(0) || b.Reserve(-5) {
		t.Fatal("неположительный резерв не должен проходить")
	}
	if !b.Reserve(600) {
		t.Fatal("резерв 600 при лимите 1000 должен пройти")
	}
	if b.Remaining() != 400 || b.Used() != 0 {
		t.Fatalf("после резерва: remaining=%d used=%d, хотим 400/0", b.Remaining(), b.Used())
	}
	if b.Reserve(500) {
		t.Fatal("резерв сверх свободного остатка должен отказать")
	}
	if !b.Reserve(400) {
		t.Fatal("резерв 400 должен пройти")
	}
	if b.Remaining() != 0 || b.Reserve(1) {
		t.Fatalf("остаток должен быть 0: %d", b.Remaining())
	}
	// Commit завершает последний резерв (400), возвращает излишек 150;
	// первый резерв 600 остаётся удерживаться.
	b.Commit(250)
	if b.Used() != 250 || b.Remaining() != 150 {
		t.Fatalf("после Commit(250): used=%d remaining=%d, хотим 250/150", b.Used(), b.Remaining())
	}
	// Refund отменяет оставшийся резерв 600 без списания.
	b.Refund()
	if b.Used() != 250 || b.Remaining() != 750 {
		t.Fatalf("после Refund: used=%d remaining=%d, хотим 250/750", b.Used(), b.Remaining())
	}
	b.Refund() // повторный Refund — no-op
	if b.Remaining() != 750 {
		t.Fatalf("повторный Refund изменил остаток: %d", b.Remaining())
	}
	if !b.Reserve(750) {
		t.Fatal("резерв всего остатка должен пройти")
	}
	// used больше резерва зажимается резервом: в минус и за лимит не уйти.
	b.Commit(900)
	if b.Used() != 1000 || b.Remaining() != 0 {
		t.Fatalf("после Commit(900): used=%d remaining=%d, хотим 1000/0", b.Used(), b.Remaining())
	}
	if b.Reserve(1) {
		t.Fatal("исчерпанный бюджет не должен резервировать")
	}
	// Commit без резерва сверх лимита ничего не добавляет.
	b.Commit(50)
	if b.Used() != 1000 || b.Remaining() != 0 {
		t.Fatalf("перерасход: used=%d remaining=%d", b.Used(), b.Remaining())
	}
	// Отрицательное использованное не уменьшает счётчик.
	b.Commit(-100)
	if b.Used() != 1000 {
		t.Fatalf("отрицательный Commit изменил used: %d", b.Used())
	}
}

func TestBudgetSlidingWindow(t *testing.T) {
	b, clock := newTestBudget(1000)
	if !b.Reserve(300) {
		t.Fatal("резерв 300")
	}
	b.Commit(300)
	if b.Used() != 300 {
		t.Fatalf("used=%d, хотим 300", b.Used())
	}
	clock.add(30 * time.Minute)
	if !b.Reserve(500) {
		t.Fatal("резерв 500 через 30 минут")
	}
	b.Commit(500)
	if b.Used() != 800 {
		t.Fatalf("used=%d, хотим 800", b.Used())
	}
	// Минута +59: первая корзина ещё в окне.
	clock.add(29 * time.Minute)
	if b.Used() != 800 {
		t.Fatalf("на 59-й минуте used=%d, хотим 800", b.Used())
	}
	// Минута +60: корзина первой минуты выпала.
	clock.add(time.Minute)
	if b.Used() != 500 {
		t.Fatalf("на 60-й минуте used=%d, хотим 500", b.Used())
	}
	// Минута +90: окно опустело.
	clock.add(30 * time.Minute)
	if b.Used() != 0 || b.Remaining() != 1000 {
		t.Fatalf("на 90-й минуте used=%d remaining=%d, хотим 0/1000", b.Used(), b.Remaining())
	}
	if !b.Reserve(1000) {
		t.Fatal("окно опустело — резерв всего лимита должен пройти")
	}
	b.Refund()
	if b.Remaining() != 1000 {
		t.Fatalf("после Refund remaining=%d, хотим 1000", b.Remaining())
	}
}

func TestBudgetClockBackwardsAndLimits(t *testing.T) {
	b, clock := newTestBudget(1000)
	if !b.Reserve(300) {
		t.Fatal("резерв")
	}
	b.Commit(300)
	// Часы ушли назад на два часа: израсходованное не исчезает.
	clock.add(-2 * time.Hour)
	if b.Used() != 300 || b.Remaining() != 700 {
		t.Fatalf("часы назад: used=%d remaining=%d, хотим 300/700", b.Used(), b.Remaining())
	}
	if !b.Reserve(700) {
		t.Fatal("резерв остатка после хода часов назад")
	}
	b.Refund()
	// Часы ушли вперёд на три часа: окно опустело.
	clock.add(3 * time.Hour)
	if b.Used() != 0 {
		t.Fatalf("часы вперёд: used=%d, хотим 0", b.Used())
	}

	// Нулевой и отрицательный лимит.
	zero := NewBudget(-5, clock.now)
	if zero.Limit() != 0 || zero.Reserve(1) || zero.Remaining() != 0 || zero.Used() != 0 {
		t.Fatalf("отрицательный лимит: limit=%d remaining=%d", zero.Limit(), zero.Remaining())
	}
	zero.SetLimit(100)
	if !zero.Reserve(50) {
		t.Fatal("после SetLimit(100) резерв 50 должен пройти")
	}
	zero.Commit(50)
	if zero.Used() != 50 || zero.Remaining() != 50 {
		t.Fatalf("после SetLimit: used=%d remaining=%d", zero.Used(), zero.Remaining())
	}
	// Снижение лимита ниже израсходованного не уводит Remaining в минус.
	zero.SetLimit(10)
	if zero.Used() != 50 || zero.Remaining() != 0 || zero.Reserve(1) {
		t.Fatalf("лимит ниже использованного: used=%d remaining=%d", zero.Used(), zero.Remaining())
	}
}

func TestBudgetPersistRoundTrip(t *testing.T) {
	b, clock := newTestBudget(1000)
	if !b.Reserve(200) {
		t.Fatal("резерв 200")
	}
	b.Commit(200)
	clock.add(time.Minute)
	if !b.Reserve(300) {
		t.Fatal("резерв 300")
	}
	b.Commit(300)
	data, err := b.Persist()
	if err != nil {
		t.Fatal(err)
	}
	restoredClock := &budgetClock{t: clock.t}
	restored, err := FromJSON(data, 1000, restoredClock.now)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Used() != 500 || restored.Remaining() != 500 {
		t.Fatalf("после восстановления: used=%d remaining=%d, хотим 500/500", restored.Used(), restored.Remaining())
	}
	// Корзины скользят и после восстановления.
	restoredClock.t = clock.t.Add(58 * time.Minute) // минута +59 от первой
	if restored.Used() != 500 {
		t.Fatalf("+58м: used=%d, хотим 500", restored.Used())
	}
	restoredClock.add(time.Minute) // минута +60 от первой
	if restored.Used() != 300 {
		t.Fatalf("+59м: used=%d, хотим 300", restored.Used())
	}
	restoredClock.add(time.Minute) // минута +61 от первой
	if restored.Used() != 0 {
		t.Fatalf("+60м: used=%d, хотим 0", restored.Used())
	}

	for name, bad := range map[string]string{
		"не JSON":      "{",
		"чужая версия": `{"version":99,"buckets":[]}`,
	} {
		if _, err := FromJSON([]byte(bad), 1000, clock.now); err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
		}
	}
}
