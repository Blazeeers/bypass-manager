package kernel

import (
	"testing"
	"time"
)

func TestReplayLargerThanQueue(t *testing.T) {
	b := NewBus()
	b.Publish("one", nil)
	b.Publish("two", nil)
	result := make(chan error, 1)
	go func() { _, err := b.Subscribe(0, 1); result <- err }()
	select {
	case err := <-result:
		if err != ErrResync {
			t.Fatalf("expected resync, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("replay blocked the bus")
	}
	b.Publish("three", nil)
}
