package kernel

import "testing"

// Приёмка D07: два подписчика получают одно и то же поколение (seq).
func TestBus_D07_TwoSubscribersSameGeneration(t *testing.T) {
	b := NewBus()
	s1, err := b.Subscribe(0, 8)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := b.Subscribe(0, 8)
	if err != nil {
		t.Fatal(err)
	}
	ev := b.Publish("test.topic", nil)
	e1 := <-s1.Events()
	e2 := <-s2.Events()
	if e1.Seq != ev.Seq || e2.Seq != ev.Seq {
		t.Errorf("подписчики получили разные поколения: %d, %d (ожид %d)", e1.Seq, e2.Seq, ev.Seq)
	}
}

// Приёмка D07: одно событие не доставляется дважды одному подписчику.
func TestBus_D07_NoDoubleDelivery(t *testing.T) {
	b := NewBus()
	sub, err := b.Subscribe(0, 16)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		b.Publish("t", i)
	}
	seen := map[int64]bool{}
	for i := 0; i < 5; i++ {
		ev := <-sub.Events()
		if seen[ev.Seq] {
			t.Errorf("дубль события seq=%d", ev.Seq)
		}
		seen[ev.Seq] = true
	}
	if len(seen) != 5 {
		t.Errorf("уникальных событий = %d, хотим 5", len(seen))
	}
}

// Приёмка D07: отключившийся клиент догоняет по after_seq.
func TestBus_D07_CatchUp(t *testing.T) {
	b := NewBus()
	b.Publish("a", nil) // seq 1
	b.Publish("b", nil) // seq 2
	// Клиент отключился после seq 1; переподписка с after_seq=1 → seq 2.
	sub, err := b.Subscribe(1, 8)
	if err != nil {
		t.Fatalf("догон по after_seq: %v", err)
	}
	ev := <-sub.Events()
	if ev.Seq != 2 {
		t.Errorf("догон = seq %d, хотим 2", ev.Seq)
	}
}

// Приёмка D07: отставший клиент получает RESYNC_REQUIRED (after_seq вне буфера).
func TestBus_D07_FallenBehindResync(t *testing.T) {
	b := NewBus()
	b.limit = 2
	b.Publish("a", nil)
	b.Publish("b", nil)
	b.Publish("c", nil) // вытесняет a; oldest теперь 2
	// after_seq=0 < oldest-1=1 → resync.
	if _, err := b.Subscribe(0, 8); err != ErrResync {
		t.Errorf("ожидался ErrResync, получено %v", err)
	}
}
