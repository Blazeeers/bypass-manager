package leases

import (
	"errors"
	"testing"
	"time"
)

// fakeClock — управляемые часы для idle-таймера (детерминизм).
type fakeClock struct {
	now   time.Time
	chans []chan time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.chans = append(c.chans, ch)
	return ch
}
func (c *fakeClock) FireAll() {
	for _, ch := range c.chans {
		ch <- c.now
	}
}

func TestLease_CycleRejected(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("a", []ModuleID{"b"})
	r.Register("b", []ModuleID{"a"}) // цикл a→b→a
	_, err := r.Acquire("a", 1, "owner")
	var cyc *ErrCycle
	if !errors.As(err, &cyc) {
		t.Fatalf("ожидался ErrCycle, получено %v", err)
	}
	if len(cyc.Chain) == 0 {
		t.Error("цикл без цепочки")
	}
	if r.Refs("a", 1) != 0 || r.Refs("b", 1) != 0 {
		t.Errorf("цикл оставил ссылки: a=%d b=%d", r.Refs("a", 1), r.Refs("b", 1))
	}
}

func TestLease_TwoClients(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("m", nil)
	l1, _ := r.Acquire("m", 1, "client-1")
	l2, _ := r.Acquire("m", 1, "client-2")
	if r.Refs("m", 1) != 2 {
		t.Fatalf("refs = %d, хотим 2", r.Refs("m", 1))
	}
	l1.Release()
	if r.Refs("m", 1) != 1 {
		t.Errorf("после первого release refs = %d", r.Refs("m", 1))
	}
	l2.Release()
	if r.Refs("m", 1) != 0 {
		t.Errorf("после второго release refs = %d", r.Refs("m", 1))
	}
}

func TestLease_RepeatedReleaseSafe(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("m", nil)
	l, _ := r.Acquire("m", 1, "o")
	l.Release()
	l.Release() // повтор — без двойного уменьшения
	l.Release()
	if r.Refs("m", 1) != 0 {
		t.Errorf("refs после повторных release = %d, хотим 0 (не отрицательно)", r.Refs("m", 1))
	}
}

func TestLease_NewRequestDuringStopping(t *testing.T) {
	clk := &fakeClock{now: time.Now()}
	r := NewRegistry(60*time.Second, clk)
	r.Register("m", nil)
	l, _ := r.Acquire("m", 1, "o")
	l.Release() // refs=0 → idle-таймер
	if !r.IdlePending("m", 1) {
		t.Fatal("idle-таймер не поставлен после обнуления ссылок")
	}
	// Новое обращение во время ожидания остановки — таймер снят, ресурс активен.
	l2, err := r.Acquire("m", 1, "o2")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if r.IdlePending("m", 1) {
		t.Error("idle-таймер не снят новым обращением")
	}
	if r.Refs("m", 1) != 1 {
		t.Errorf("refs = %d, хотим 1", r.Refs("m", 1))
	}
	l2.Release()
	clk.FireAll() // колбэк сверит ссылки и не остановит активный ресурс
}

func TestLease_DependencyStaysActive(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("m", []ModuleID{"d"})
	r.Register("d", nil)
	// Клиент A берёт M (и зависимость D): refs m=1, d=1.
	la, _ := r.Acquire("m", 1, "A")
	// Клиент B берёт только D: refs d=2.
	lb, _ := r.Acquire("d", 1, "B")
	if r.Refs("d", 1) != 2 {
		t.Fatalf("refs d = %d, хотим 2", r.Refs("d", 1))
	}
	la.Release() // A отпускает M: refs m=0, d=1
	if r.Refs("m", 1) != 0 {
		t.Errorf("refs m = %d, хотим 0", r.Refs("m", 1))
	}
	if r.Refs("d", 1) != 1 {
		t.Errorf("refs d = %d, хотим 1 (зависимость B остаётся активной)", r.Refs("d", 1))
	}
	lb.Release()
}

func TestLease_PartialStartupRollback(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("m", []ModuleID{"d1", "d2"})
	r.Register("d1", nil)
	r.Register("d2", nil)
	r.SetAvailable("d2", false) // d2 недоступен
	_, err := r.Acquire("m", 1, "o")
	var unav *ErrUnavailable
	if !errors.As(err, &unav) {
		t.Fatalf("ожидался ErrUnavailable, получено %v", err)
	}
	// Частичный старт: захваченный d1 откатан, m не взят.
	if r.Refs("m", 1) != 0 || r.Refs("d1", 1) != 0 {
		t.Errorf("частичный старт потёк: m=%d d1=%d", r.Refs("m", 1), r.Refs("d1", 1))
	}
}

func TestLease_GenerationsIndependent(t *testing.T) {
	r := NewRegistry(0, nil)
	r.Register("m", nil)
	l1, _ := r.Acquire("m", 1, "o")
	l2, _ := r.Acquire("m", 2, "o")
	if r.Refs("m", 1) != 1 || r.Refs("m", 2) != 1 {
		t.Errorf("поколения не разделены: gen1=%d gen2=%d", r.Refs("m", 1), r.Refs("m", 2))
	}
	l1.Release()
	if r.Refs("m", 1) != 0 || r.Refs("m", 2) != 1 {
		t.Errorf("release gen1 затронул gen2: gen1=%d gen2=%d", r.Refs("m", 1), r.Refs("m", 2))
	}
	l2.Release()
}
