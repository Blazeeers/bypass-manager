//go:build live_udp

package daemon

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

const liveXraySource = `F:\Plugins\bypass-tray\bin\xray.exe`

// liveUDPForwarder — loopback-форвардер UDP к доверенному ответчику.
// dropEvery > 0 отбрасывает каждый N-й входящий датаграмм (по счётчику),
// чтобы получить предсказуемые потери на одном из выходов.
type liveUDPForwarder struct {
	addr      string
	conn      *net.UDPConn
	responder *net.UDPAddr
	dropEvery int64

	received  atomic.Int64
	dropped   atomic.Int64
	forwarded atomic.Int64
	replies   atomic.Int64

	mu    sync.Mutex
	peers map[string]*net.UDPConn
}

func startLiveUDPForwarder(t *testing.T, responder netip.AddrPort, dropEvery int64) *liveUDPForwarder {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("forwarder ListenUDP: %v", err)
	}
	f := &liveUDPForwarder{
		addr:      conn.LocalAddr().String(),
		conn:      conn,
		responder: net.UDPAddrFromAddrPort(responder),
		dropEvery: dropEvery,
		peers:     map[string]*net.UDPConn{},
	}
	t.Cleanup(func() {
		_ = conn.Close()
		f.mu.Lock()
		for _, p := range f.peers {
			_ = p.Close()
		}
		f.mu.Unlock()
	})
	go f.serve()
	return f
}

func (f *liveUDPForwarder) serve() {
	buf := make([]byte, 65535)
	for {
		n, from, err := f.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		seq := f.received.Add(1)
		if f.dropEvery > 0 && seq%f.dropEvery == 0 {
			f.dropped.Add(1)
			continue
		}
		out := f.peer(from)
		if out == nil {
			continue
		}
		if _, err := out.Write(buf[:n]); err != nil {
			continue
		}
		f.forwarded.Add(1)
	}
}

func (f *liveUDPForwarder) peer(client *net.UDPAddr) *net.UDPConn {
	key := client.String()
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.peers[key]; ok {
		return p
	}
	// Отдельный исходящий сокет на клиента: ответы ответчика приходят на
	// него и пересылаются обратно клиенту с исходного адреса форвардера.
	p, err := net.DialUDP("udp4", nil, f.responder)
	if err != nil {
		return nil
	}
	f.peers[key] = p
	go func() {
		rb := make([]byte, 65535)
		for {
			n, err := p.Read(rb)
			if err != nil {
				return
			}
			if _, err := f.conn.WriteToUDP(rb[:n], client); err != nil {
				return
			}
			f.replies.Add(1)
		}
	}()
	return p
}

func freeLiveTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitLiveListening(t *testing.T, child *component.Child, timeout time.Duration, ports ...int) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for _, port := range ports {
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		ok := false
		for time.Now().Before(deadline) {
			if !child.Alive() {
				t.Fatalf("xray exited before listening on %s", addr)
			}
			c, err := net.DialTimeout("tcp4", addr, 150*time.Millisecond)
			if err == nil {
				_ = c.Close()
				ok = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ok {
			t.Fatalf("xray did not start listening on %s in %s", addr, timeout)
		}
	}
}

// TestLiveUDPSelectionThroughRealXray proves the production UDP probe path
// end-to-end: flowproxy.DialUpstreamUDP -> private SOCKS inbound of the real
// Xray binary (password auth, udp:true) -> outbound -> lossy/clean loopback
// relays -> trusted BMU1 responder -> compareUDPExits picks the clean exit B.
// Everything listens on 127.0.0.1; no external network, proxy or firewall is
// touched. Run with: go test -tags live_udp -run TestLiveUDPSelectionThroughRealXray -v ./internal/daemon/
func TestLiveUDPSelectionThroughRealXray(t *testing.T) {
	if _, err := os.Stat(liveXraySource); err != nil {
		t.Fatalf("xray binary not found at %s: %v", liveXraySource, err)
	}

	// Trusted BMU1 responder (clean: no drop/delay policy).
	respConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("responder ListenUDP: %v", err)
	}
	resp := udpresponder.NewResponder(respConn, udpresponder.Policy{})
	respCtx, respCancel := context.WithCancel(context.Background())
	go func() { _ = resp.Serve(respCtx) }()
	t.Cleanup(func() {
		respCancel()
		_ = respConn.Close()
	})
	respAddr := respConn.LocalAddr().String()
	respAP := respConn.LocalAddr().(*net.UDPAddr).AddrPort()

	// A loses every 3rd datagram; B forwards everything.
	lossy := startLiveUDPForwarder(t, respAP, 3)
	clean := startLiveUDPForwarder(t, respAP, 0)

	// Stage all temporary files under the approved opencode temp directory and
	// remove them (including the config/copy of xray.exe) when the test ends.
	base := filepath.Join(os.Getenv("LOCALAPPDATA"), "Temp", "opencode")
	if os.Getenv("LOCALAPPDATA") == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir temp base: %v", err)
	}
	dir, err := os.MkdirTemp(base, "live-udp-xray-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	dirRemoved := false
	removeDir := func() {
		if dirRemoved {
			return
		}
		dirRemoved = true
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove temp dir: %v", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("temp dir still exists: %v", err)
		}
	}
	defer removeDir()

	src, err := os.Open(liveXraySource)
	if err != nil {
		t.Fatalf("open xray source: %v", err)
	}
	dst, err := os.Create(filepath.Join(dir, "xray.exe"))
	if err != nil {
		_ = src.Close()
		t.Fatalf("create xray copy: %v", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = src.Close()
		t.Fatalf("copy xray: %v", err)
	}
	_ = dst.Close()
	_ = src.Close()

	portA := freeLiveTCPPort(t)
	portB := freeLiveTCPPort(t)
	for portB == portA {
		portB = freeLiveTCPPort(t)
	}
	const xrayPass = "live-loopback-pass"

	// Same inbound shape as cmd/bypass-manager/adaptive.go for the private
	// SOCKS entry of each exit: password auth, udp:true, loopback only.
	inbound := func(tag string, port int) map[string]any {
		return map[string]any{
			"protocol": "socks",
			"tag":      tag,
			"listen":   "127.0.0.1",
			"port":     port,
			"settings": map[string]any{
				"auth":     "password",
				"udp":      true,
				"ip":       "127.0.0.1",
				"accounts": []any{map[string]any{"user": "relay", "pass": xrayPass}},
			},
		}
	}
	cfg := map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{
			inbound("private-alt-a", portA),
			inbound("private-alt-b", portB),
		},
		"outbounds": []any{
			map[string]any{"protocol": "freedom", "tag": "out-a", "settings": map[string]any{"redirect": lossy.addr}},
			map[string]any{"protocol": "freedom", "tag": "out-b", "settings": map[string]any{"redirect": clean.addr}},
		},
		"routing": map[string]any{
			"rules": []any{
				map[string]any{"type": "field", "inboundTag": []any{"private-alt-a"}, "outboundTag": "out-a"},
				map[string]any{"type": "field", "inboundTag": []any{"private-alt-b"}, "outboundTag": "out-b"},
			},
		},
	}

	// component.Start verifies SHA-256 against the pinned digest and binds the
	// child to a kill-on-close job, so it cannot outlive this process.
	child, err := component.Start(dir, "xray", cfg)
	if err != nil {
		t.Fatalf("start xray: %v", err)
	}
	defer func() {
		if err := child.Stop(); err != nil {
			t.Errorf("stop xray: %v", err)
		}
		if child.Alive() {
			t.Errorf("xray child still alive after Stop (pid %d)", child.PID())
		}
		select {
		case <-child.Done:
		default:
			t.Errorf("xray Done channel not closed after Stop")
		}
		// Listener must be gone once the process is dead.
		closed := false
		for i := 0; i < 20; i++ {
			c, derr := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", portA), 100*time.Millisecond)
			if derr != nil {
				closed = true
				break
			}
			_ = c.Close()
			time.Sleep(50 * time.Millisecond)
		}
		if !closed {
			t.Errorf("xray inbound port %d still accepting after Stop", portA)
		}
		removeDir()
	}()
	waitLiveListening(t, child, 10*time.Second, portA, portB)

	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	p1Save(t, s, func(st *storage.State) {
		st.Data[settingQualityUDPTarget] = map[string]any{"addr": respAddr, "probe_id": "live-1"}
		st.Data[settingQualityProfile] = p1Profile(0)
	})

	upstreams := map[string]flowproxy.UpstreamConfig{
		"alt-a": {Tag: "alt-a", Addr: fmt.Sprintf("127.0.0.1:%d", portA), Username: "relay", Password: xrayPass},
		"alt-b": {Tag: "alt-b", Addr: fmt.Sprintf("127.0.0.1:%d", portB), Username: "relay", Password: xrayPass},
	}
	// The base exit is probed with tag "proxy": in production it has its own
	// private inbound; here it shares the alt-a inbound (lossy side).
	upstreams["proxy"] = upstreams["alt-a"]

	var udpCalls atomic.Int64
	udpDial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
		udpCalls.Add(1)
		up, ok := upstreams[tag]
		if !ok {
			return nil, fmt.Errorf("unknown upstream %q", tag)
		}
		target, err := netip.ParseAddrPort(addr)
		if err != nil {
			return nil, err
		}
		return flowproxy.DialUpstreamUDP(ctx, nil, up, target)
	}
	tcpDial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	a.ConfigureExitsWithUDP([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, tcpDial, udpDial)

	const target = "game.example:3478"
	udpKey, ok := a.qualityKey(target, "proxy", true)
	if !ok {
		t.Fatal("udp key")
	}
	for i := 0; i < 3; i++ {
		a.compareUDPExits(context.Background(), udpKey, false)
		if i < 2 {
			clk.set(clk.now().Add(2 * time.Second))
		}
	}

	tr := a.qualityTracker()
	now := a.now()
	mA, okA := tr.Quality(exitLockedKey(udpKey, "proxy"), now)
	// Tracker key uses the exit NodeID ("B"), not its protocol tag ("alt-b").
	mB, okB := tr.Quality(exitLockedKey(udpKey, "B"), now)
	usedBudget := s.qualityTestManager().budget.Used()
	selected := a.selectedExit(target, true)
	unknown := a.UDPUnknownReason(udpKey)
	rStats := resp.Stats()
	t.Logf("live udp: selected=%q unknown=%q lossA=%.4f(valid=%v) lossB=%.4f(valid=%v) rttB=%.2fms(valid=%v) jitterB=%.2fms(valid=%v)",
		selected, unknown, mA.Loss.Value, mA.Loss.Valid, mB.Loss.Value, mB.Loss.Valid, mB.RTTMS.Value, mB.RTTMS.Valid, mB.JitterMS.Value, mB.JitterMS.Valid)
	t.Logf("live udp: lossy received=%d dropped=%d forwarded=%d replies=%d; clean received=%d dropped=%d forwarded=%d replies=%d; responder received=%d sent=%d; budgetUsed=%d; dialCalls=%d",
		lossy.received.Load(), lossy.dropped.Load(), lossy.forwarded.Load(), lossy.replies.Load(),
		clean.received.Load(), clean.dropped.Load(), clean.forwarded.Load(), clean.replies.Load(),
		rStats.Received, rStats.Sent, usedBudget, udpCalls.Load())

	if unknown != "" {
		t.Fatalf("UDP unknown reason = %q, want empty", unknown)
	}
	if selected != "alt-b" {
		t.Fatalf("selected exit = %q, want alt-b", selected)
	}
	if !okA || !okB {
		t.Fatalf("tracker metrics missing: A ok=%v, B ok=%v", okA, okB)
	}
	if !mA.Loss.Valid || mA.Loss.Value <= 0 {
		t.Fatalf("lossy exit loss = %v (valid=%v), want > 0", mA.Loss.Value, mA.Loss.Valid)
	}
	if !mB.Loss.Valid || mB.Loss.Value != 0 {
		t.Fatalf("clean exit loss = %v (valid=%v), want 0", mB.Loss.Value, mB.Loss.Valid)
	}
	if !mB.RTTMS.Valid || !mB.JitterMS.Valid {
		t.Fatalf("clean exit RTT/jitter invalid: rtt=%+v jitter=%+v", mB.RTTMS, mB.JitterMS)
	}
	if lossy.dropped.Load() == 0 {
		t.Fatal("lossy forwarder dropped no datagrams")
	}
	if clean.dropped.Load() != 0 {
		t.Fatalf("clean forwarder dropped %d datagrams", clean.dropped.Load())
	}
	if lossy.received.Load() == 0 || clean.received.Load() == 0 {
		t.Fatalf("probes bypassed xray: lossy received=%d clean received=%d", lossy.received.Load(), clean.received.Load())
	}
	if rStats.Received == 0 {
		t.Fatal("responder received no datagrams")
	}
	if usedBudget <= 0 {
		t.Fatalf("quality budget used = %d, want > 0", usedBudget)
	}
	if got := udpCalls.Load(); got != 6 {
		t.Fatalf("DialUpstreamUDP calls = %d, want 6 (2 exits x 3 windows)", got)
	}
}
