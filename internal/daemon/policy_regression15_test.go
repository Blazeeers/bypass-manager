package daemon

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPOL117RelayRevalidatesPendingBackupBeforeDialRegression15(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "node:backup"}},
			autoRule("relay-revalidate.example")),
		exits: []AlternateExit{{
			ID: "backup", Tag: "alt-b", Protocols: []string{"tcp"},
			expires: clk.now().Add(time.Minute),
		}},
	})
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var altDials atomic.Int64
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "proxy-upstream":
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, errors.New("proxy handshake failed")
		case "alt-upstream":
			altDials.Add(1)
			return nil, errors.New("revoked backup must not dial")
		default:
			return nil, errors.New("unexpected upstream")
		}
	}
	_, addr := newPolicyRelay(t, a, dial)
	done := make(chan error, 1)
	go func() {
		_, err := dialPolicySOCKSServer(t, addr, "relay-revalidate.example:443")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first handshake did not start")
	}
	// Backup expires while the first SOCKS handshake is held.
	clk.set(clk.now().Add(2 * time.Minute))
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected connection failure after both candidates unavailable")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("relay did not finish after release")
	}
	if altDials.Load() != 0 {
		t.Fatalf("revoked backup dialed %d times", altDials.Load())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.policyMemo.mu.Lock()
		flows, owners := len(a.policyMemo.flows), len(a.policyMemo.owners)
		a.policyMemo.mu.Unlock()
		a.nr.mu.Lock()
		leases := len(a.nr.flows)
		a.nr.mu.Unlock()
		if flows == 0 && owners == 0 && leases == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("policy or node reservations remained after failed connection")
}
