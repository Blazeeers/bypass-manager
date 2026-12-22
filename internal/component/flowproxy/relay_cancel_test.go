package flowproxy

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestRelayCancelDuringHalfClose(t *testing.T) {
	client, a := net.Pipe()
	b, upstream := net.Pipe()
	defer upstream.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := Relay(ctx, a, b); done <- err }()
	client.Close()
	// One side has EOF. The other read remains blocked until Relay closes it.
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("cancel result: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel stalled in half-close")
	}
}
