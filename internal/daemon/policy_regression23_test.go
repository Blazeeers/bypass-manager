package daemon

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

func startPolicyUDPUpstreamRegression32(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close(); pc.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := flowproxy.ReadGreeting(c, true); err != nil {
					return
				}
				if err := flowproxy.ReadUserPass(c, c, "u", "p"); err != nil {
					return
				}
				req, err := flowproxy.ReadRequest(c)
				if err != nil || !req.IsUDP() {
					return
				}
				bound := pc.LocalAddr().(*net.UDPAddr).AddrPort()
				if err := flowproxy.WriteResponse(c, 0, bound); err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, c)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func openPolicyUDPClientRegression32(t *testing.T, proxyAddr string) (net.Conn, *net.UDPConn) {
	t.Helper()
	ctrl, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = ctrl.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := ctrl.Write([]byte{5, 1, 2}); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	sel := make([]byte, 2)
	if _, err := io.ReadFull(ctrl, sel); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	auth := []byte{1, byte(len("adaptive"))}
	auth = append(auth, []byte("adaptive")...)
	auth = append(auth, byte(len("relay-pass")))
	auth = append(auth, []byte("relay-pass")...)
	if _, err := ctrl.Write(auth); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	res := make([]byte, 2)
	if _, err := io.ReadFull(ctrl, res); err != nil || res[1] != 0 {
		ctrl.Close()
		t.Fatalf("relay auth res=%v err=%v", res, err)
	}
	req := flowproxy.WriteRequestBytes(3, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
	if _, err := ctrl.Write(req); err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	rep, bound, err := flowproxy.ReadResponse(ctrl)
	if err != nil || rep != 0 {
		ctrl.Close()
		t.Fatalf("relay UDP associate rep=%d err=%v", rep, err)
	}
	uc, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		ctrl.Close()
		t.Fatal(err)
	}
	_ = ctrl.SetDeadline(time.Time{})
	return ctrl, uc
}

func policyUDPDomainDatagram(host string, port uint16, payload string) []byte {
	b := []byte{0, 0, 0, 3, byte(len(host))}
	b = append(b, host...)
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], port)
	b = append(b, p[:]...)
	return append(b, payload...)
}

func TestPOL169LocalUDPCapacityNoPolicyPenaltyRegression32(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{
			"strategies": []any{"vpn"}, "failure_threshold": 1, "return": false, "cooldown_seconds": 5,
		}, autoRule("cap-one.example", "cap-two.example")),
	})
	upstreamAddr := startPolicyUDPUpstreamRegression32(t)
	var mu sync.Mutex
	var events []flowproxy.Event
	srv, err := flowproxy.NewServer(flowproxy.ServerOptions{
		Epoch: a.Epoch, ListenAddr: "127.0.0.1:0", Username: "adaptive", Password: "relay-pass",
		UDPIdleSeconds: 10, MaxUDP: 1,
		Upstreams: map[string]flowproxy.UpstreamConfig{
			"proxy": {Tag: "proxy", Addr: upstreamAddr, Username: "u", Password: "p"},
		},
		Decide: func(req flowproxy.Request) flowproxy.RouteDecision {
			primary, allowed, reason, _ := a.PlanFlowOwned(req.FlowID, req.Target(), req.IsUDP())
			strict := DecisionStrict(reason)
			return flowproxy.RouteDecision{Primary: primary, Allowed: allowed, Reason: reason, Strict: strict,
				PolicyRevision: a.PolicyRevision(), Generation: a.Epoch(), Scope: "adaptive"}
		},
		OnEvent: func(e flowproxy.Event) {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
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
	proxyAddr, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	snapshot := func() []flowproxy.Event {
		mu.Lock()
		defer mu.Unlock()
		return append([]flowproxy.Event(nil), events...)
	}
	wait := func(desc string, ok func([]flowproxy.Event) bool) []flowproxy.Event {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			ev := snapshot()
			if ok(ev) {
				return ev
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s; events=%+v", desc, snapshot())
		return nil
	}

	ctrl1, uc1 := openPolicyUDPClientRegression32(t, proxyAddr)
	if _, err := uc1.Write(policyUDPDomainDatagram("cap-one.example", 5353, "one")); err != nil {
		t.Fatal(err)
	}
	wait("cap-one proxy binding", func(ev []flowproxy.Event) bool {
		for _, e := range ev {
			if e.Type == flowproxy.EventConnectOK && e.Target == "cap-one.example:5353" && e.Upstream == "proxy" && srv.ActiveUDP() == 1 {
				return true
			}
		}
		return false
	})
	beforeTarget := "cap-two.example:5353"
	beforeKey, err := a.key(beforeTarget, true)
	if err != nil {
		t.Fatal(err)
	}
	beforeState := a.policyMemo.snapshot(beforeKey.String())

	ctrl2, uc2 := openPolicyUDPClientRegression32(t, proxyAddr)
	defer ctrl2.Close()
	defer uc2.Close()
	if _, err := uc2.Write(policyUDPDomainDatagram("cap-two.example", 5353, "two")); err != nil {
		t.Fatal(err)
	}
	ev := wait("cap-two capacity cleanup", func(ev []flowproxy.Event) bool {
		for _, e := range ev {
			if e.Type == flowproxy.EventFlowClose && e.Target == beforeTarget && e.EndReason == "udp_capacity" {
				return true
			}
		}
		return false
	})
	for _, e := range ev {
		if e.Target == beforeTarget && e.Upstream != "" && (e.Type == flowproxy.EventConnectError || e.Type == flowproxy.EventConnectSkipped) {
			t.Fatalf("capacity rejection recorded tagged failure/skip: %+v", e)
		}
	}
	afterKey, err := a.key(beforeTarget, true)
	if err != nil {
		t.Fatal(err)
	}
	afterState := a.policyMemo.snapshot(afterKey.String())
	if beforeState != nil || afterState != nil {
		if beforeState != nil && beforeState.Candidates["proxy"].Failures != 0 {
			t.Fatalf("precondition had failure state: %+v", beforeState.Candidates["proxy"])
		}
		if afterState != nil && afterState.Candidates["proxy"].Failures != 0 {
			t.Fatalf("capacity rejection penalized policy candidate: %+v", afterState.Candidates["proxy"])
		}
	}
	p, allowed, reason := a.PlanFlow(900, beforeTarget, true)
	if p != "proxy" || len(allowed) == 0 || allowed[0] != "proxy" || reason == "policy_exhausted" {
		t.Fatalf("capacity rejection changed policy decision=%q/%v/%q", p, allowed, reason)
	}

	ctrl1.Close()
	uc1.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && srv.ActiveUDP() != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.ActiveUDP() != 0 {
		t.Fatalf("capacity not freed activeUDP=%d", srv.ActiveUDP())
	}
	if _, err := uc2.Write(policyUDPDomainDatagram("cap-two.example", 5353, "again")); err != nil {
		t.Fatal(err)
	}
	wait("cap-two retry binding", func(ev []flowproxy.Event) bool {
		for _, e := range ev {
			if e.Type == flowproxy.EventConnectOK && e.Target == beforeTarget && e.Upstream == "proxy" && srv.ActiveUDP() == 1 {
				return true
			}
		}
		return false
	})
}
