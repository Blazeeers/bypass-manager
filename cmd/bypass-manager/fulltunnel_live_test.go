//go:build linux && components

package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

// The full-tunnel live test runs only inside the disposable two-namespace
// stand created by tools/lab/linux-guard.sh on a GitHub-hosted runner. It
// exercises the real pinned sing-box TUN bridge and engine, not a mock.
type labFullEnv struct {
	clientNS      string
	extNS         string
	clientIP      string
	externalIP    string
	iface         string
	alt1          string
	alt2          string
	v6Addr        string
	componentsDir string
}

func loadLabFullEnv(t *testing.T) labFullEnv {
	t.Helper()
	if os.Getenv("BM_LIVE_FULL_NS") != "1" {
		t.Skip("requires disposable two-namespace lab (BM_LIVE_FULL_NS=1)")
	}
	if os.Geteuid() != 0 {
		t.Fatal("full-tunnel lab requires root inside the disposable namespace")
	}
	need := func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			t.Fatalf("missing %s", key)
		}
		return v
	}
	env := labFullEnv{
		clientNS: need("BM_LIVE_FULL_CLIENT_NS"), extNS: need("BM_LIVE_FULL_EXT_NS"),
		clientIP: need("BM_LIVE_FULL_CLIENT_IP"), externalIP: need("BM_LIVE_FULL_EXTERNAL_IP"),
		iface: need("BM_LIVE_FULL_IFACE"), alt1: need("BM_LIVE_FULL_ALT1"), alt2: need("BM_LIVE_FULL_ALT2"),
		v6Addr: need("BM_LIVE_FULL_V6_ADDR"), componentsDir: need("BM_LIVE_COMPONENTS_DIR"),
	}
	for _, raw := range []string{env.clientIP, env.externalIP, env.alt1, env.alt2} {
		if ip, err := netip.ParseAddr(raw); err != nil || !ip.Is4() {
			t.Fatalf("invalid IPv4 address %q", raw)
		}
	}
	if _, err := netip.ParseAddr(env.v6Addr); err != nil {
		t.Fatalf("invalid IPv6 address %q", env.v6Addr)
	}
	self, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	initNS, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(self, initNS) {
		t.Fatal("test is running in the host network namespace")
	}
	if ns, err := os.Stat("/run/netns/" + env.clientNS); err == nil && !os.SameFile(self, ns) {
		t.Fatal("test is not in the configured client namespace")
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		t.Fatal("missing /dev/net/tun")
	}
	return env
}

func TestFullTunnelIsolated(t *testing.T) {
	env := loadLabFullEnv(t)
	if v6, err := hostIPv6BeyondLoopback(); err != nil || v6 {
		t.Fatalf("client namespace must start IPv4-only: v6=%v err=%v", v6, err)
	}
	resolvHash := labResolvHash()
	clientBase, err := labNetnsSnapshot(env.clientNS)
	if err != nil {
		t.Fatal(err)
	}
	extBase, err := labNetnsSnapshot(env.extNS)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	helper := startLabExternal(t, env, stateDir)

	// Prove the control server distinguishes direct client traffic from
	// proxied traffic before enabling capture.
	tcpAddr := net.JoinHostPort(env.externalIP, strconv.Itoa(helper.info.TCPPort))
	udpAddr := net.JoinHostPort(env.externalIP, strconv.Itoa(helper.info.UDPPort))
	dnsAddr := net.JoinHostPort(env.externalIP, strconv.Itoa(helper.info.DNSPort))
	if out, err := labTCPEcho(tcpAddr, "direct-baseline", 3*time.Second); err != nil || out != "DIRECT:direct-baseline" {
		t.Fatalf("direct TCP baseline: out=%q err=%v", out, err)
	}
	if out, err := labUDPEcho(udpAddr, "direct-baseline", 3*time.Second); err != nil || out != "DIRECT:direct-baseline" {
		t.Fatalf("direct UDP baseline: out=%q err=%v", out, err)
	}
	if ip, err := labDNSQueryA(dnsAddr, "baseline.test", 3*time.Second); err != nil || !ip.Equal(net.ParseIP(env.alt1)) {
		t.Fatalf("direct DNS baseline: ip=%v err=%v", ip, err)
	}
	st := helper.mustStats(t)
	if st.TCPDirect < 1 || st.UDPDirect < 1 || st.DNSDirect < 1 {
		t.Fatalf("direct traffic was not observed by control server: %+v", st)
	}
	helper.reset(t)
	if st := helper.mustStats(t); st.TCPDirect != 0 || st.UDPDirect != 0 || st.DNSDirect != 0 {
		t.Fatalf("reset failed: %+v", st)
	}

	workDir := labPrepareWorkDir(t, env, helper.info)
	registryDir := t.TempDir()
	basePIDs, err := labSingBoxPIDs(workDir)
	if err != nil {
		t.Fatal(err)
	}

	startFrom := func(dir string, gen int64) *externalSession {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		s, err := startExternal(ctx, dir, registryDir, "lab", gen, false, true, nil, "tun_full", func(string, time.Duration) {}, nil)
		if err != nil {
			t.Fatalf("startExternal full: %v", err)
		}
		health := s.health()
		if !health.Running || !health.TUN || health.Engine != "sing-box" {
			t.Fatalf("unexpected session health: %+v", health)
		}
		if s.bridge() == "" || !fullTunnelReady(s.bridge()) {
			t.Fatalf("bridge %q not ready", s.bridge())
		}
		if labLeaseFree(registryDir) {
			t.Fatal("sing-box lease was not held by the active session")
		}
		return s
	}
	start := func(gen int64) *externalSession { return startFrom(workDir, gen) }

	// --- TCP, UDP, DNS, DNS re-resolution and IPv6 coverage while running ---
	s := start(1)
	if resp, err := labTCPEcho(tcpAddr, "tcp-through", 5*time.Second); err != nil || resp != "PROXIED:tcp-through" {
		t.Fatalf("TCP via tunnel: resp=%q err=%v", resp, err)
	}
	if resp, err := labUDPEcho(udpAddr, "udp-through", 6*time.Second); err != nil || resp != "PROXIED:udp-through" {
		t.Fatalf("UDP via tunnel: resp=%q err=%v", resp, err)
	}
	if ip, err := labDNSQueryA(dnsAddr, "service.test", 6*time.Second); err != nil || !ip.Equal(net.ParseIP(env.alt1)) {
		t.Fatalf("initial DNS through tunnel: ip=%v err=%v", ip, err)
	}
	if resp, err := labTCPEcho(net.JoinHostPort(env.alt1, strconv.Itoa(helper.info.TCPPort)), "resolved-alt1", 5*time.Second); err != nil || resp != "PROXIED:resolved-alt1" {
		t.Fatalf("connect to initially resolved address: resp=%q err=%v", resp, err)
	}
	helper.setDNS(t, env.alt2)
	if ip, err := labDNSQueryA(dnsAddr, "service.test", 6*time.Second); err != nil || !ip.Equal(net.ParseIP(env.alt2)) {
		t.Fatalf("re-resolved DNS through tunnel: ip=%v err=%v", ip, err)
	}
	if resp, err := labTCPEcho(net.JoinHostPort(env.alt2, strconv.Itoa(helper.info.TCPPort)), "resolved-alt2", 5*time.Second); err != nil || resp != "PROXIED:resolved-alt2" {
		t.Fatalf("connect to re-resolved address: resp=%q err=%v", resp, err)
	}
	st = helper.mustStats(t)
	if st.TCPDirect != 0 || st.UDPDirect != 0 || st.DNSDirect != 0 {
		t.Fatalf("direct leak while bridge is active: %+v", st)
	}
	if st.TCPProxied == 0 || st.UDPProxied == 0 || st.DNSProxied == 0 {
		t.Fatalf("proxied traffic missing: %+v", st)
	}
	if c, err := net.DialTimeout("udp6", "[2001:db8::1]:53", time.Second); err == nil {
		c.Close()
		t.Fatal("IPv6 egress is unexpectedly available while the IPv4-only bridge is active")
	}
	t.Logf("PASS TCP/UDP/DNS and DNS re-resolution through real sing-box TUN; stats=%+v", st)

	// --- §3: нумерованная серия UDP к двум управляемым ответчикам ---
	udpAddr2 := net.JoinHostPort(env.externalIP, strconv.Itoa(helper.info.UDPPort2))
	seriesBefore := helper.mustStats(t)
	for i, target := range []string{udpAddr, udpAddr2} {
		prefix := fmt.Sprintf("udp-series-%d", i+1)
		if got, err := labUDPSeries(target, prefix, 8, 5*time.Second); err != nil {
			t.Fatalf("UDP series #%d (%s) через туннель: %v", i+1, target, err)
		} else {
			t.Logf("UDP series #%d target=%s packets=%d first=%q last=%q", i+1, target, len(got), got[0], got[len(got)-1])
		}
	}
	seriesAfter := helper.mustStats(t)
	if seriesAfter.UDPDirect != 0 {
		t.Fatalf("UDP series: direct leak: %+v", seriesAfter)
	}
	if got := seriesAfter.UDPProxied - seriesBefore.UDPProxied; got != 16 {
		t.Fatalf("UDP series: оба ответчика получили %d пакетов, ожидалось 16; stats=%+v", got, seriesAfter)
	}
	t.Logf("PASS UDP series: 2 responders x 8 numbered packets, payload exact, no duplicates, exit=PROXIED, direct=0; stats=%+v", seriesAfter)

	// --- Unavailable VPN exit while capture stays alive ---
	before := helper.mustStats(t)
	helper.proxy(t, "down")
	if helper.mustStats(t).ProxyUp {
		t.Fatal("proxy did not stop")
	}
	if resp, err := labTCPEcho(tcpAddr, "blocked-tcp", 2*time.Second); err == nil && strings.HasPrefix(resp, "PROXIED:") {
		t.Fatalf("TCP unexpectedly succeeded with proxy down: %q", resp)
	}
	if resp, err := labUDPEcho(udpAddr, "blocked-udp", 2*time.Second); err == nil && strings.HasPrefix(resp, "PROXIED:") {
		t.Fatalf("UDP unexpectedly succeeded with proxy down: %q", resp)
	}
	// §3 запрет: серия нумерованных UDP-пакетов к обоим ответчикам при
	// закрытом VPN не доходит ни до одного выхода (ни direct, ни proxy).
	blockedBefore := helper.mustStats(t)
	for i := 1; i <= 3; i++ {
		for _, target := range []string{udpAddr, udpAddr2} {
			if resp, err := labUDPEcho(target, fmt.Sprintf("blocked-udp:%d", i), 1*time.Second); err == nil && strings.HasPrefix(resp, "PROXIED:") {
				t.Fatalf("UDP unexpectedly succeeded with proxy down: %q", resp)
			}
		}
	}
	time.Sleep(100 * time.Millisecond)
	blockedAfter := helper.mustStats(t)
	if blockedAfter.UDPDirect != 0 || blockedAfter.UDPProxied != blockedBefore.UDPProxied {
		t.Fatalf("запрещённые UDP-пакеты дошли до выхода: before=%+v after=%+v", blockedBefore, blockedAfter)
	}
	t.Logf("PASS UDP blocked series: 6 numbered packets, no reply for any, no exit received them (UDPDirect=0, UDPProxied=%d unchanged)", blockedAfter.UDPProxied)
	if ip, err := labDNSQueryA(dnsAddr, "blocked.test", 2*time.Second); err == nil {
		t.Fatalf("DNS unexpectedly succeeded with proxy down: %v", ip)
	}
	time.Sleep(200 * time.Millisecond)
	after := helper.mustStats(t)
	if after.TCPDirect != 0 || after.UDPDirect != 0 || after.DNSDirect != 0 {
		t.Fatalf("direct leak with unavailable VPN: before=%+v after=%+v", before, after)
	}
	if health := s.health(); !health.Running || !fullTunnelReady(s.bridge()) {
		t.Fatalf("capture stopped when only the VPN exit failed: %+v", health)
	}
	helper.proxy(t, "up")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if resp, err := labTCPEcho(tcpAddr, "recovered", 2*time.Second); err == nil && resp == "PROXIED:recovered" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("traffic did not recover after proxy restart")
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Logf("PASS unavailable VPN exit caused no direct traffic; stats=%+v", helper.mustStats(t))

	// --- Bridge process termination stops the session ---
	pids, err := labSingBoxPIDs(workDir)
	if err != nil {
		t.Fatal(err)
	}
	bridgePIDs := labPIDDiff(pids, basePIDs, s.enginePID())
	if len(bridgePIDs) != 1 {
		t.Fatalf("expected one bridge sing-box process, got %v (all %v, main %d)", bridgePIDs, pids, s.enginePID())
	}
	// SIGTERM terminates the bridge outside the session's release path while
	// letting sing-box remove its own policy routing/rules.
	if err := syscall.Kill(bridgePIDs[0], syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.finished:
	case <-time.After(10 * time.Second):
		t.Fatal("session did not notice bridge exit")
	}
	if s.health().Running {
		t.Fatal("session still reports Running after bridge exit")
	}
	if err := labStopSession(s, 10*time.Second); err != nil {
		t.Fatalf("stop after bridge exit: %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
	t.Log("PASS bridge exit stopped engine and restored network state")

	// --- Bridge SIGKILL leaves policy rules; release removes them ---
	s = start(5)
	if resp, err := labTCPEcho(tcpAddr, "before-bridge-kill", 5*time.Second); err != nil || resp != "PROXIED:before-bridge-kill" {
		t.Fatalf("TCP before bridge SIGKILL: resp=%q err=%v", resp, err)
	}
	if out := labRun(t, "ip", "-4", "rule", "show"); !strings.Contains(out, "lookup 2022") {
		t.Fatalf("expected bridge policy rules while running:\n%s", out)
	}
	pids, err = labSingBoxPIDs(workDir)
	if err != nil {
		t.Fatal(err)
	}
	bridgePIDs = labPIDDiff(pids, basePIDs, s.enginePID())
	if len(bridgePIDs) != 1 {
		t.Fatalf("expected one bridge sing-box process, got %v (all %v, main %d)", bridgePIDs, pids, s.enginePID())
	}
	if err := syscall.Kill(bridgePIDs[0], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.finished:
	case <-time.After(15 * time.Second):
		t.Fatal("session did not notice killed bridge")
	}
	if s.health().Running {
		t.Fatal("session still reports Running after bridge SIGKILL")
	}
	if err := labStopSession(s, 10*time.Second); err != nil {
		t.Fatalf("stop after bridge SIGKILL (release must clean rules): %v", err)
	}
	if tuns, err := labTunInterfaces(); err != nil || len(tuns) != 0 {
		t.Fatalf("TUN left after bridge SIGKILL: %v err=%v", tuns, err)
	}
	for _, family := range []string{"-4", "-6"} {
		out := labRun(t, "ip", family, "rule", "show")
		if strings.Contains(out, "lookup 2022") || strings.Contains(out, "goto 9010") || strings.Contains(out, "from all nop") {
			t.Fatalf("residual policy rules after bridge SIGKILL:\n%s", out)
		}
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
	t.Log("PASS bridge SIGKILL cleaned policy rules and interface")

	// --- Main engine crash releases the bridge and restores state ---
	s = start(2)
	if resp, err := labTCPEcho(tcpAddr, "before-engine-crash", 5*time.Second); err != nil || resp != "PROXIED:before-engine-crash" {
		t.Fatalf("TCP before engine crash: resp=%q err=%v", resp, err)
	}
	if err := syscall.Kill(s.enginePID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.finished:
	case <-time.After(10 * time.Second):
		t.Fatal("session did not notice engine exit")
	}
	if s.health().Running {
		t.Fatal("session still reports Running after engine crash")
	}
	if err := labStopSession(s, 10*time.Second); err != nil {
		t.Fatalf("stop after engine crash: %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
	t.Log("PASS engine crash released bridge and restored network state")

	// --- Cancellation before readiness ---
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(2*time.Millisecond, cancel)
	s, err = startExternal(ctx, workDir, registryDir, "lab", 3, false, true, nil, "tun_full", func(string, time.Duration) {}, nil)
	if err == nil {
		_ = labStopSession(s, 5*time.Second)
		t.Fatal("cancelled start unexpectedly returned Running session")
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
	t.Logf("PASS cancelled start cleaned up: %v", err)

	// --- Busy TunnelIP address ---
	labRun(t, "ip", "-n", env.clientNS, "link", "add", "lab-conflict", "type", "dummy")
	labRun(t, "ip", "-n", env.clientNS, "link", "set", "lab-conflict", "up")
	labRun(t, "ip", "-n", env.clientNS, "addr", "add", "198.18.0.1/32", "dev", "lab-conflict")
	_, _, err = openFullTunnelWith(context.Background(), workDir, registryDir, false, false, env.iface, 12345, nil)
	labRun(t, "ip", "-n", env.clientNS, "link", "del", "lab-conflict")
	if err == nil || !strings.Contains(err.Error(), "capability_missing") || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy TunnelIP refusal = %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)

	// --- Busy bridge interface name ---
	labRun(t, "ip", "-n", env.clientNS, "link", "add", "bypass-tun-abcd", "type", "dummy")
	_, _, err = openFullTunnelNamed(context.Background(), workDir, registryDir, false, false, env.iface, "bypass-tun-abcd", 12345, nil)
	labRun(t, "ip", "-n", env.clientNS, "link", "del", "bypass-tun-abcd")
	if err == nil || !strings.Contains(err.Error(), "capability_missing") || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy interface name refusal = %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)

	// --- IPv6 enabled in the namespace refuses before Running ---
	labRun(t, "ip", "-n", env.clientNS, "-6", "addr", "add", env.v6Addr+"/64", "dev", env.iface, "nodad")
	if v6, err := hostIPv6BeyondLoopback(); err != nil || !v6 {
		labRun(t, "ip", "-n", env.clientNS, "-6", "addr", "del", env.v6Addr+"/64", "dev", env.iface)
		t.Fatalf("IPv6 address not detected: v6=%v err=%v", v6, err)
	}
	_, _, err = openFullTunnelWith(context.Background(), workDir, registryDir, false, false, env.iface, 12345, nil)
	labRun(t, "ip", "-n", env.clientNS, "-6", "addr", "del", env.v6Addr+"/64", "dev", env.iface)
	if err == nil || !strings.Contains(err.Error(), "capability_missing") || !strings.Contains(err.Error(), "Linux full tunnel requires IPv4-only outbound (IPv6 is enabled)") {
		t.Fatalf("IPv6-enabled refusal = %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
	t.Log("PASS busy address/name and IPv6 preflight refusals")

	// --- Repeated Stop is idempotent ---
	s = start(4)
	if err := labStopSession(s, 10*time.Second); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if err := labStopSession(s, 5*time.Second); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)

	// --- 20 start/stop cycles with per-cycle cleanup and snapshot equality ---
	for i := 0; i < 20; i++ {
		s = start(int64(100 + i))
		want := fmt.Sprintf("PROXIED:cycle-%d", i)
		if resp, err := labTCPEcho(tcpAddr, fmt.Sprintf("cycle-%d", i), 5*time.Second); err != nil || resp != want {
			t.Fatalf("cycle %d TCP: resp=%q err=%v", i, resp, err)
		}
		if err := labStopSession(s, 10*time.Second); err != nil {
			t.Fatalf("cycle %d stop: %v", i, err)
		}
		labAssertClean(t, env, workDir, registryDir, clientBase, resolvHash)
		st = helper.mustStats(t)
		if st.TCPDirect != 0 || st.UDPDirect != 0 || st.DNSDirect != 0 {
			t.Fatalf("cycle %d direct leak: %+v", i, st)
		}
	}
	t.Log("PASS 20 start/stop cycles with no leftover interface/rules/process/lease")

	finalStats := helper.mustStats(t)
	if finalStats.TCPDirect != 0 || finalStats.UDPDirect != 0 || finalStats.DNSDirect != 0 {
		t.Fatalf("final direct leak: %+v", finalStats)
	}
	if finalStats.TCPProxied == 0 || finalStats.UDPProxied == 0 || finalStats.DNSProxied == 0 {
		t.Fatalf("final proxied counters missing: %+v", finalStats)
	}

	// --- Domain-named VPN server resolved through pinned engine DNS ---
	// The node's SOCKS server is a domain. sing-box has no dns section, so
	// pinFullExits must materialise the system nameserver (pointed at the lab
	// DNS through a temporary resolv.conf path) on the pinned direct outbound.
	domainDir := labPrepareWorkDirServer(t, env, helper.info, "vpn.lab.test")
	oldResolvPath := systemResolvConfPath
	resolvPath := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvPath, []byte("nameserver "+env.externalIP+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	systemResolvConfPath = resolvPath
	defer func() { systemResolvConfPath = oldResolvPath }()
	helper.setDNS(t, env.externalIP)
	helper.reset(t)
	s = startFrom(domainDir, 61)
	if resp, err := labTCPEcho(tcpAddr, "domain-server", 5*time.Second); err != nil || resp != "PROXIED:domain-server" {
		t.Fatalf("TCP via domain-named VPN server: resp=%q err=%v", resp, err)
	}
	ds := helper.mustStats(t)
	if ds.TCPDirect != 0 || ds.UDPDirect != 0 || ds.DNSProxied != 0 || ds.DNSDirect < 1 {
		t.Fatalf("domain server DNS/traffic not pinned to uplink: %+v", ds)
	}
	if err := labStopSession(s, 10*time.Second); err != nil {
		t.Fatalf("stop domain server session: %v", err)
	}
	systemResolvConfPath = oldResolvPath
	helper.setDNS(t, env.alt1)
	labAssertClean(t, env, domainDir, registryDir, clientBase, resolvHash)
	t.Logf("PASS domain-named VPN server resolved through pinned direct DNS; stats=%+v", ds)

	extNow, err := labNetnsSnapshot(env.extNS)
	if err != nil {
		t.Fatal(err)
	}
	labCompareSnapshots(t, "external namespace after all tests", extBase, extNow)
	t.Logf("PASS full-tunnel lab complete; stats=%+v", finalStats)
}

// --- external namespace helper process client ---

type labExternalHelper struct {
	env     labFullEnv
	dir     string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	logPath string
	logFile *os.File
	sock    string
	info    labHelperInfo
}

func startLabExternal(t *testing.T, env labFullEnv, dir string) *labExternalHelper {
	t.Helper()
	h := &labExternalHelper{env: env, dir: dir, sock: filepath.Join(dir, "control.sock"), logPath: filepath.Join(dir, "helper.log")}
	readyPath := filepath.Join(dir, "helper.json")
	_ = os.Remove(readyPath)
	_ = os.Remove(h.sock)
	logFile, err := os.Create(h.logPath)
	if err != nil {
		t.Fatal(err)
	}
	h.logFile = logFile
	cmd := exec.Command("ip", "netns", "exec", env.extNS, os.Args[0], "-test.run", "^TestFullTunnelExternalHelper$", "-test.timeout", "10m")
	cmd.Env = append(os.Environ(),
		"BM_LIVE_FULL_HELPER=1",
		"BM_LIVE_FULL_DIR="+dir,
		"BM_LIVE_FULL_CLIENT_IP="+env.clientIP,
		"BM_LIVE_FULL_EXTERNAL_IP="+env.externalIP,
		"BM_LIVE_FULL_ALT1="+env.alt1,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		logFile.Close()
		t.Fatal(err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		stdin.Close()
		logFile.Close()
		t.Fatalf("start external helper: %v", err)
	}
	h.cmd, h.stdin = cmd, stdin
	t.Cleanup(h.close)
	deadline := time.Now().Add(10 * time.Second)
	for {
		raw, err := os.ReadFile(readyPath)
		if err == nil {
			if err := json.Unmarshal(raw, &h.info); err != nil {
				t.Fatalf("helper info: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("external helper not ready; log:\n%s", h.log())
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("external helper ready: %+v", h.info)
	return h
}

func (h *labExternalHelper) log() string {
	raw, _ := os.ReadFile(h.logPath)
	return string(raw)
}

func (h *labExternalHelper) call(t *testing.T, cmd, value string) labResponse {
	t.Helper()
	conn, err := net.DialTimeout("unix", h.sock, 2*time.Second)
	if err != nil {
		t.Fatalf("helper control dial: %v\n%s", err, h.log())
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := json.NewEncoder(conn).Encode(labRequest{Cmd: cmd, Value: value}); err != nil {
		t.Fatalf("helper control write: %v", err)
	}
	var resp labResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("helper control read: %v", err)
	}
	if !resp.OK {
		t.Fatalf("helper control %s: %s", cmd, resp.Error)
	}
	return resp
}

func (h *labExternalHelper) mustStats(t *testing.T) labStats {
	t.Helper()
	return h.call(t, "stats", "").Stats
}

func (h *labExternalHelper) reset(t *testing.T) {
	t.Helper()
	h.call(t, "reset", "")
}

func (h *labExternalHelper) setDNS(t *testing.T, ip string) {
	t.Helper()
	h.call(t, "dns", ip)
}

func (h *labExternalHelper) proxy(t *testing.T, state string) {
	t.Helper()
	h.call(t, "proxy", state)
}

func (h *labExternalHelper) close() {
	if h == nil || h.cmd == nil {
		return
	}
	conn, err := net.DialTimeout("unix", h.sock, time.Second)
	if err == nil {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(conn).Encode(labRequest{Cmd: "shutdown"})
		var resp labResponse
		_ = json.NewDecoder(conn).Decode(&resp)
		_ = conn.Close()
	}
	if h.stdin != nil {
		_ = h.stdin.Close()
	}
	done := make(chan struct{})
	go func() {
		_ = h.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = h.cmd.Process.Kill()
		<-done
	}
	if h.logFile != nil {
		_ = h.logFile.Close()
	}
	h.cmd = nil
}

// --- session/network asserts ---

func labStopSession(s *externalSession, timeout time.Duration) error {
	if s == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.stop(ctx)
}

func labResolvHash() [32]byte {
	raw, _ := os.ReadFile("/etc/resolv.conf")
	return sha256.Sum256(raw)
}

func labPrepareWorkDir(t *testing.T, env labFullEnv, info labHelperInfo) string {
	t.Helper()
	return labPrepareWorkDirServer(t, env, info, env.externalIP)
}

func labPrepareWorkDirServer(t *testing.T, env labFullEnv, info labHelperInfo, server string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(env.componentsDir, "sing-box")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read pinned sing-box %s: %v", src, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sing-box"), raw, 0755); err != nil {
		t.Fatal(err)
	}
	node := map[string]any{
		"engine": "sing-box",
		"outbound": map[string]any{
			"type": "socks", "tag": "proxy", "server": server,
			"server_port": info.ProxyPort, "version": "5",
		},
		"probe": "http://" + net.JoinHostPort(env.externalIP, strconv.Itoa(info.TCPPort)) + "/probe",
	}
	rawNodes, err := json.Marshal(map[string]any{"lab": node})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), rawNodes, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func labRun(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

var labSnapshotKinds = []struct {
	key    string
	family string
	args   []string
}{
	{"addr4", "-4", []string{"addr", "show"}}, {"addr6", "-6", []string{"addr", "show"}},
	{"route4", "-4", []string{"route", "show", "table", "all"}}, {"route6", "-6", []string{"route", "show", "table", "all"}},
	{"rule4", "-4", []string{"rule", "show"}}, {"rule6", "-6", []string{"rule", "show"}},
}

func labNetnsSnapshot(ns string) (map[string]string, error) {
	out := make(map[string]string, len(labSnapshotKinds))
	for _, kind := range labSnapshotKinds {
		args := append([]string{"-n", ns, "-j", kind.family}, kind.args...)
		raw, err := exec.Command("ip", args...).Output()
		if err != nil {
			return nil, fmt.Errorf("ip %v: %w", args, err)
		}
		norm, err := labNormalizeIPJSON(raw)
		if err != nil {
			return nil, fmt.Errorf("normalize %s: %w", kind.key, err)
		}
		out[kind.key] = norm
	}
	return out, nil
}

func labNormalizeIPJSON(raw []byte) (string, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	labStripVolatile(value)
	norm, err := json.Marshal(value)
	return string(norm), err
}

func labStripVolatile(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			switch key {
			case "stats", "stats64", "valid_life_time", "preferred_life_time", "expires", "last_used", "use", "cacheinfo", "cache",
				"tentative", "optimistic", "dadfailed":
				delete(v, key)
				continue
			}
			labStripVolatile(item)
		}
	case []any:
		for _, item := range v {
			labStripVolatile(item)
		}
	}
}

func labCompareSnapshots(t *testing.T, label string, want, got map[string]string) {
	t.Helper()
	if reflect.DeepEqual(want, got) {
		return
	}
	for _, kind := range labSnapshotKinds {
		if want[kind.key] != got[kind.key] {
			t.Errorf("%s %s changed:\nwant: %s\ngot:  %s", label, kind.key, labClip(want[kind.key]), labClip(got[kind.key]))
		}
	}
	t.Fatalf("%s: network snapshot differs from baseline", label)
}

func labClip(s string) string {
	if len(s) > 2000 {
		return s[:2000] + "..."
	}
	return s
}

func labTunInterfaces() ([]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, i := range ifs {
		if strings.HasPrefix(i.Name, "bypass-tun-") {
			names = append(names, i.Name)
		}
	}
	return names, nil
}

func labSingBoxPIDs(dir string) ([]int, error) {
	needle := filepath.Join(dir, "sing-box")
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if strings.Contains(string(raw), needle) {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids, nil
}

func labPIDDiff(pids, base []int, extra ...int) []int {
	skip := map[int]bool{}
	for _, pid := range base {
		skip[pid] = true
	}
	for _, pid := range extra {
		skip[pid] = true
	}
	var out []int
	for _, pid := range pids {
		if !skip[pid] {
			out = append(out, pid)
		}
	}
	return out
}

func labLeaseFree(registry string) bool {
	unlock, err := modulestore.New(registry).Lease("sing-box")
	if err != nil {
		return false
	}
	unlock()
	return true
}

func labAssertClean(t *testing.T, env labFullEnv, workDir, registryDir string, baseline map[string]string, resolv [32]byte) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		tuns, err := labTunInterfaces()
		if err != nil {
			t.Fatal(err)
		}
		pids, err := labSingBoxPIDs(workDir)
		if err != nil {
			t.Fatal(err)
		}
		leaseFree := labLeaseFree(registryDir)
		if len(tuns) == 0 && len(pids) == 0 && leaseFree {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("leftovers after stop: tun=%v pids=%v leaseFree=%v", tuns, pids, leaseFree)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if labResolvHash() != resolv {
		t.Fatal("/etc/resolv.conf changed during the session")
	}
	snap, err := labNetnsSnapshot(env.clientNS)
	if err != nil {
		t.Fatal(err)
	}
	labCompareSnapshots(t, "client namespace after stop", baseline, snap)
}

// --- traffic and DNS helpers ---

func labTCPEcho(addr, payload string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("tcp4", addr, timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(conn, payload); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func labUDPEcho(addr, payload string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("udp4", addr, timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) {
		_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if _, err := io.WriteString(conn, payload); err != nil {
			return "", err
		}
		n, err := conn.Read(buf)
		if err == nil && n > 0 {
			return string(buf[:n]), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("UDP %s: no response", addr)
}

// labUDPSeries — серия нумерованных дейтаграмм с одного обычного UDP-сокета
// через TUN: проверяет точную полезную нагрузку, маркер выхода PROXIED,
// отсутствие дублей и лишних ответов.
func labUDPSeries(addr, prefix string, count int, timeout time.Duration) ([]string, error) {
	conn, err := net.DialTimeout("udp4", addr, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	buf := make([]byte, 4096)
	seen := map[string]bool{}
	got := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		payload := fmt.Sprintf("%s:%d", prefix, i)
		_ = conn.SetDeadline(time.Now().Add(timeout))
		if _, err := io.WriteString(conn, payload); err != nil {
			return nil, fmt.Errorf("запись %s: %w", payload, err)
		}
		n, err := conn.Read(buf)
		if err != nil {
			return nil, fmt.Errorf("ответ на %s: %w", payload, err)
		}
		resp := string(buf[:n])
		if resp != "PROXIED:"+payload {
			return nil, fmt.Errorf("пакет %s: ответ %q, ожидался PROXIED:%s", payload, resp, payload)
		}
		if seen[resp] {
			return nil, fmt.Errorf("дубль ответа %q", resp)
		}
		seen[resp] = true
		got = append(got, resp)
	}
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, err := conn.Read(buf); err == nil {
		return nil, fmt.Errorf("лишний ответ после серии: %q", buf[:n])
	}
	return got, nil
}

func labDNSQueryA(addr, name string, timeout time.Duration) (net.IP, error) {
	id := uint16(time.Now().UnixNano())
	conn, err := net.DialTimeout("udp4", addr, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	query := labDNSQuery(name, id)
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) {
		_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		n, err := conn.Read(buf)
		if err == nil && n > 0 {
			return labDNSAnswerA(buf[:n])
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, fmt.Errorf("DNS %s: no response", name)
}

func labDNSQuery(name string, id uint16) []byte {
	msg := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(msg[0:2], id)
	binary.BigEndian.PutUint16(msg[2:4], 0x0100)
	binary.BigEndian.PutUint16(msg[4:6], 1)
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0, 0, 1, 0, 1)
	return msg
}

func labDNSAnswerA(msg []byte) (net.IP, error) {
	if len(msg) < 12 {
		return nil, fmt.Errorf("short DNS response")
	}
	qd := int(binary.BigEndian.Uint16(msg[4:6]))
	an := int(binary.BigEndian.Uint16(msg[6:8]))
	off := 12
	var err error
	for i := 0; i < qd; i++ {
		if off, err = labSkipDNSName(msg, off); err != nil {
			return nil, err
		}
		off += 4
		if off > len(msg) {
			return nil, fmt.Errorf("short DNS question")
		}
	}
	for i := 0; i < an; i++ {
		if off, err = labSkipDNSName(msg, off); err != nil {
			return nil, err
		}
		if off+10 > len(msg) {
			return nil, fmt.Errorf("short DNS answer")
		}
		typ := binary.BigEndian.Uint16(msg[off : off+2])
		rdlen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdlen > len(msg) {
			return nil, fmt.Errorf("short DNS rdata")
		}
		if typ == 1 && rdlen == 4 {
			return net.IP(append([]byte(nil), msg[off:off+4]...)), nil
		}
		off += rdlen
	}
	return nil, fmt.Errorf("no A record in DNS response")
}

func labSkipDNSName(msg []byte, off int) (int, error) {
	for {
		if off >= len(msg) {
			return 0, fmt.Errorf("truncated DNS name")
		}
		l := int(msg[off])
		if l == 0 {
			return off + 1, nil
		}
		if l&0xc0 == 0xc0 {
			if off+1 >= len(msg) {
				return 0, fmt.Errorf("truncated DNS pointer")
			}
			return off + 2, nil
		}
		if l&0xc0 != 0 || off+1+l > len(msg) {
			return 0, fmt.Errorf("invalid DNS label")
		}
		off += 1 + l
	}
}
