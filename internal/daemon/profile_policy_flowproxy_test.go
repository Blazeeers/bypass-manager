package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

func fakeUpstreamDialer(errorsByAddr map[string]bool, markerByAddr map[string]string, calls *atomic.Int64) flowproxy.Dialer {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if calls != nil {
			calls.Add(1)
		}
		if errorsByAddr[addr] {
			return nil, errors.New("upstream down")
		}
		client, server := net.Pipe()
		go serveFakeSOCKSUpstream(server, markerByAddr[addr])
		return client, nil
	}
}

func serveFakeSOCKSUpstream(conn net.Conn, marker string) {
	defer conn.Close()
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return
	}
	auth := make([]byte, 2)
	if _, err := io.ReadFull(conn, auth); err != nil {
		return
	}
	user := make([]byte, int(auth[1]))
	if _, err := io.ReadFull(conn, user); err != nil {
		return
	}
	plen := make([]byte, 1)
	if _, err := io.ReadFull(conn, plen); err != nil {
		return
	}
	pass := make([]byte, int(plen[0]))
	if _, err := io.ReadFull(conn, pass); err != nil {
		return
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil {
		return
	}
	var skip int
	switch req[3] {
	case 1:
		skip = 4
	case 4:
		skip = 16
	case 3:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return
		}
		skip = int(lb[0])
	default:
		return
	}
	if _, err := io.ReadFull(conn, make([]byte, skip+2)); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	if marker != "" {
		if _, err := conn.Write([]byte(marker)); err != nil {
			return
		}
	}
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if _, werr := conn.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func dialPolicySOCKSServer(t *testing.T, addr, target string) (net.Conn, error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		conn.Close()
		return nil, err
	}
	sel := make([]byte, 2)
	if _, err := io.ReadFull(conn, sel); err != nil {
		conn.Close()
		return nil, err
	}
	auth := append([]byte{1, byte(len("adaptive"))}, []byte("adaptive")...)
	auth = append(auth, byte(len("relay-pass")))
	auth = append(auth, []byte("relay-pass")...)
	if _, err := conn.Write(auth); err != nil {
		conn.Close()
		return nil, err
	}
	ar := make([]byte, 2)
	if _, err := io.ReadFull(conn, ar); err != nil {
		conn.Close()
		return nil, err
	}
	host, portStr, _ := net.SplitHostPort(target)
	port, _ := strconv.Atoi(portStr)
	req, _ := flowproxy.WriteRequestDomainBytes(1, host, uint16(port))
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	rep, _, err := flowproxy.ReadResponse(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if rep != 0 {
		conn.Close()
		return nil, errors.New("socks rep=" + strconv.Itoa(int(rep)))
	}
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	return conn, nil
}

func newPolicyRelay(t *testing.T, a *AdaptiveSession, dial flowproxy.Dialer) (*flowproxy.Server, string) {
	t.Helper()
	srv, err := flowproxy.NewServer(flowproxy.ServerOptions{
		Epoch: a.Epoch, ListenAddr: "127.0.0.1:0", Username: "adaptive", Password: "relay-pass",
		Dialer: dial,
		Upstreams: map[string]flowproxy.UpstreamConfig{
			"direct": {Tag: "direct", Addr: "direct-upstream", Username: "u", Password: "p"},
			"proxy":  {Tag: "proxy", Addr: "proxy-upstream", Username: "u", Password: "p"},
			"alt-b":  {Tag: "alt-b", Addr: "alt-upstream", Username: "u", Password: "p"},
		},
		Decide: func(req flowproxy.Request) flowproxy.RouteDecision {
			primary, allowed, reason, policyOwned := a.PlanFlowOwned(req.FlowID, req.Target(), req.IsUDP())
			primary, allowed, reason = FilterAvoidDecision(primary, allowed, reason, req.Avoid, policyOwned)
			strict := DecisionStrict(reason)
			return flowproxy.RouteDecision{Primary: primary, Allowed: allowed, Reason: reason, Strict: strict,
				PolicyRevision: a.PolicyRevision(), Generation: a.Epoch(), Scope: "adaptive"}
		},
		OnEvent: func(e flowproxy.Event) {
			if e.Type == flowproxy.EventFlowClose {
				a.ReleaseFlow(e.FlowID)
				a.ObserveCloseFlow(e.FlowID, e.Epoch, e.Target, e.Upstream, e.UDP, e.RX, e.TX)
			}
			if e.Type == flowproxy.EventConnectOK {
				a.BindFlowUpstream(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventConnectError && e.FlowID != 0 {
				if e.Upstream == "" {
					a.ReleaseFlow(e.FlowID)
				} else {
					a.FailFlowUpstream(e.FlowID, e.Upstream)
				}
			}
			if e.Type == flowproxy.EventConnectSkipped && e.FlowID != 0 && e.Upstream != "" {
				a.ReleaseUpstreamReservation(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventFirstReply {
				a.ConfirmFlowUpstream(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventFirstReply || e.Type == flowproxy.EventConnectError && e.Upstream != "" {
				a.ObserveAt(e.Epoch, e.Target, e.Upstream, e.UDP, e.Type == flowproxy.EventFirstReply)
			}
		},
		AuthorizeAttempt: a.UpstreamAuthorizedAttempt,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv, addr
}

func readExactly(t *testing.T, conn net.Conn, want string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != want {
		t.Fatalf("read %q err=%v want %q", buf, err, want)
	}
}

func waitNoPolicyLeases(t *testing.T, a *AdaptiveSession) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if a.nr == nil {
			return
		}
		a.nr.mu.Lock()
		n := len(a.nr.flows)
		a.nr.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("flow leases remained after close")
}

func TestPOL14FlowLeasesFollowActualUpstream(t *testing.T) {
	// Direct -> proxy fallback acquires the engine lease only for actual proxy.
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		nodes:        routerCatalog("A", "B"),
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}, "failure_threshold": 2},
			autoRule("fallback.example")),
	})
	var dialCalls atomic.Int64
	dial := fakeUpstreamDialer(map[string]bool{"direct-upstream": true},
		map[string]string{"proxy-upstream": "PROXY|"}, &dialCalls)
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "fallback.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "PROXY|")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		a.nr.mu.Lock()
		n := len(a.nr.flows)
		node := a.nr.flowNodes[1]
		a.nr.mu.Unlock()
		if n >= 1 {
			_ = node
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.nr.mu.Lock()
	if len(a.nr.flows) == 0 {
		a.nr.mu.Unlock()
		t.Fatal("proxy fallback did not acquire a lease")
	}
	a.nr.mu.Unlock()
	c.Close()
	waitNoPolicyLeases(t, a)

	// Proxy -> direct fallback must not retain the planned proxy lease.
	auto := degradeSwitchAuto(t)
	_ = auto
	_, b, _ := policySession(t, policyOpts{
		qualityClock: clk,
		nodes:        routerCatalog("A", "B"),
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}, "failure_threshold": 2},
			autoRule("reverse.example")),
	})
	dial2 := fakeUpstreamDialer(map[string]bool{"proxy-upstream": true},
		map[string]string{"direct-upstream": "DIRECT|"}, nil)
	_, addr2 := newPolicyRelay(t, b, dial2)
	c2, err := dialPolicySOCKSServer(t, addr2, "reverse.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c2, "DIRECT|")
	time.Sleep(30 * time.Millisecond)
	b.nr.mu.Lock()
	if len(b.nr.flows) != 0 {
		b.nr.mu.Unlock()
		t.Fatalf("direct fallback retained proxy lease: %v", b.nr.flowNodes)
	}
	b.nr.mu.Unlock()
	c2.Close()
}

func TestPOL14NamedExitAndTotalFailureRelease(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		nodes:        routerCatalog("A", "B"),
		profile: policyProfile(map[string]any{"strategies": []any{"node:b", "vpn"}, "failure_threshold": 1, "return": false},
			autoRule("named.example", "fail.example")),
		exits: []AlternateExit{{ID: "b", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	dial := fakeUpstreamDialer(map[string]bool{},
		map[string]string{"alt-upstream": "ALT|", "proxy-upstream": "PROXY|"}, nil)
	_, addr := newPolicyRelay(t, a, dial)
	c, err := dialPolicySOCKSServer(t, addr, "named.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c, "ALT|")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		a.nr.mu.Lock()
		ok := false
		for _, flowID := range a.nr.flows {
			if flowID != "" {
				ok = true
			}
		}
		a.nr.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.nr.mu.Lock()
	if len(a.nr.flows) == 0 {
		a.nr.mu.Unlock()
		t.Fatal("named alternate exit did not get a reservation")
	}
	a.nr.mu.Unlock()
	c.Close()
	waitNoPolicyLeases(t, a)

	// Total TCP failure releases any reservation and final error is untagged.
	_, b, _ := policySession(t, policyOpts{
		qualityClock: clk,
		nodes:        routerCatalog("A", "B"),
		profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}},
			autoRule("allfail.example")),
	})
	dialFail := fakeUpstreamDialer(map[string]bool{"proxy-upstream": true, "direct-upstream": true}, nil, nil)
	_, addrFail := newPolicyRelay(t, b, dialFail)
	if _, err := dialPolicySOCKSServer(t, addrFail, "allfail.example:443"); err == nil {
		t.Fatal("expected total failure")
	}
	waitNoPolicyLeases(t, b)
}

func TestPOL14PolicyExhaustionStrictAndOpenFlowPinned(t *testing.T) {
	// Policy exhaustion is Strict: flowproxy returns REP=not_allowed without dialing.
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, exhausted, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{"strategies": []any{"vpn"}, "failure_threshold": 1, "return": false},
			autoRule("exhausted.example")),
	})
	exhausted.ObserveAt(exhausted.Epoch(), "exhausted.example:443", "proxy", false, false)
	var calls atomic.Int64
	dial := fakeUpstreamDialer(map[string]bool{}, map[string]string{"proxy-upstream": "PROXY|"}, &calls)
	_, addr := newPolicyRelay(t, exhausted, dial)
	if _, err := dialPolicySOCKSServer(t, addr, "exhausted.example:443"); err == nil || err.Error() != "socks rep=2" {
		t.Fatalf("policy exhaustion not strict rep=2: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("exhausted policy dialed upstream %d times", calls.Load())
	}

	// Open direct flow stays on direct while failover/recovery changes new flows.
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		profile: policyProfile(map[string]any{"strategies": []any{"direct", "vpn"}, "failure_threshold": 1, "cooldown_seconds": 5, "return": true, "recovery_successes": 2},
			autoRule("pinned.example")),
	})
	dial2 := fakeUpstreamDialer(map[string]bool{},
		map[string]string{"direct-upstream": "DIRECT|", "proxy-upstream": "PROXY|"}, nil)
	_, addr2 := newPolicyRelay(t, a, dial2)
	c1, err := dialPolicySOCKSServer(t, addr2, "pinned.example:443")
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	readExactly(t, c1, "DIRECT|")
	a.ObserveAt(a.Epoch(), "pinned.example:443", "direct", false, false)
	c2, err := dialPolicySOCKSServer(t, addr2, "pinned.example:443")
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	readExactly(t, c2, "PROXY|")
	if _, err := c1.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	readExactly(t, c1, "ping")
	// Recovery changes only new flows; both existing flows keep their upstreams.
	clk.set(clk.now().Add(6 * time.Second))
	c3, err := dialPolicySOCKSServer(t, addr2, "pinned.example:443")
	if err != nil {
		t.Fatal(err)
	}
	readExactly(t, c3, "DIRECT|")
	c3.Close()
	if _, err := c2.Write([]byte("stay")); err != nil {
		t.Fatal(err)
	}
	readExactly(t, c2, "stay")
	if _, err := c1.Write([]byte("still")); err != nil {
		t.Fatal(err)
	}
	readExactly(t, c1, "still")
	_ = json.Number("1")
	_ = netip.AddrPort{}
}
