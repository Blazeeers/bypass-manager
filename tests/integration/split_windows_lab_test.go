//go:build windows && integration && components

package integration

import (
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWindowsSplitLab is the opt-in real tun_split stand on a disposable
// Windows host. It changes the host default route while capture is active
// (auto_route), so it runs only with BM_SPLIT_LAB=1, separately from the
// two-host-route job. tools/lab/live-wintun-split.ps1 prepares an independent
// snapshot/restore watcher and invokes this test.
//
// Targets: A is the public Cloudflare address 1.1.1.1 (direct rule proves the
// engine socket is not recaptured); B is TEST-NET-3 203.0.113.20 (proxy rule
// goes to the local test VPN exit, which records the requested destination in
// the stand journal). 203.0.113.21 is the always-proxied health probe.

const (
	labTargetA     = "1.1.1.1"
	labTargetB     = "203.0.113.20"
	labProbeTarget = "203.0.113.21"
	// §3 UDP: запрещённая цель IPv4 и IPv6-цели с правилом B / блоком.
	labTargetBlock   = "203.0.113.22"
	labTargetV6B     = "2001:db8::20"
	labTargetV6Block = "2001:db8::22"
)

type labSnapshot struct {
	Adapter     []string `json:"adapter"`
	Route       []string `json:"route"`
	IPInterface []string `json:"ipinterface"`
	DNS         []string `json:"dns"`
	Procs       []string `json:"procs"`
}

func (s labSnapshot) normalized() labSnapshot {
	nz := func(in []string) []string {
		if in == nil {
			return []string{}
		}
		out := append([]string(nil), in...)
		sort.Strings(out)
		return out
	}
	return labSnapshot{Adapter: nz(s.Adapter), Route: nz(s.Route), IPInterface: nz(s.IPInterface), DNS: nz(s.DNS), Procs: nz(s.Procs)}
}

func labSnapshotNow(t *testing.T) labSnapshot {
	t.Helper()
	script := `$ErrorActionPreference='Stop'
$ad=@(Get-NetAdapter -IncludeHidden | ForEach-Object { $_.Name + '|' + $_.InterfaceDescription + '|' + $_.Status + '|' + $_.MacAddress } | Sort-Object)
$rt=@(Get-NetRoute -PolicyStore ActiveStore | ForEach-Object { $_.AddressFamily.ToString() + '|' + $_.DestinationPrefix + '|' + $_.NextHop + '|' + $_.InterfaceAlias + '|' + $_.RouteMetric } | Sort-Object)
$ip=@(Get-NetIPInterface -PolicyStore ActiveStore | ForEach-Object { $_.AddressFamily.ToString() + '|' + $_.InterfaceAlias + '|' + $_.NlMtu + '|' + $_.InterfaceMetric + '|' + $_.Dhcp } | Sort-Object)
$dn=@(Get-DnsClientServerAddress | ForEach-Object { $_.InterfaceAlias + '|' + $_.AddressFamily.ToString() + '|' + ($_.ServerAddresses -join ',') } | Sort-Object)
$pr=@()
foreach($n in @('sing-box','xray')){ Get-Process -Name $n -ErrorAction SilentlyContinue | ForEach-Object { $pr += ('{0}:{1}' -f $n,$_.Id) } }
Get-CimInstance Win32_Process -Filter "Name='bypass-manager.exe'" -ErrorAction SilentlyContinue | Where-Object { $_.CommandLine -match ' helper ' } | ForEach-Object { $pr += ('helper:{0}' -f $_.ProcessId) }
$pr=@($pr | Sort-Object)
ConvertTo-Json -Compress -InputObject ([ordered]@{adapter=$ad; route=$rt; ipinterface=$ip; dns=$dn; procs=$pr})`
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	var snap labSnapshot
	if err := json.Unmarshal(out, &snap); err != nil {
		t.Fatalf("snapshot json: %v\n%s", err, out)
	}
	return snap.normalized()
}

func labCompareSnapshots(want, got labSnapshot) string {
	want, got = want.normalized(), got.normalized()
	if reflect.DeepEqual(want, got) {
		return ""
	}
	var b strings.Builder
	for _, f := range []struct {
		name string
		w, g []string
	}{
		{"adapter", want.Adapter, got.Adapter},
		{"route", want.Route, got.Route},
		{"ipinterface", want.IPInterface, got.IPInterface},
		{"dns", want.DNS, got.DNS},
		{"procs", want.Procs, got.Procs},
	} {
		if reflect.DeepEqual(f.w, f.g) {
			continue
		}
		fmt.Fprintf(&b, "\n%s changed:\n  want: %v\n  got:  %v", f.name, f.w, f.g)
	}
	return b.String()
}

// labAssertBaseline waits until the host state matches the pre-test snapshot
// (route removal after TUN teardown is asynchronous).
func labAssertBaseline(t *testing.T, base labSnapshot, label string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var diff string
	for {
		cur := labSnapshotNow(t)
		diff = labCompareSnapshots(base, cur)
		if diff == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: host state differs from baseline:%s", label, diff)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func labTunInterfaces() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var names []string
	for _, i := range ifs {
		if strings.HasPrefix(i.Name, "bypass-tun-") {
			names = append(names, i.Name)
		}
	}
	return names
}

var (
	labSplitTunNameRe = regexp.MustCompile(`^bypass-tun-[0-9a-f]{4}$`)
	labFullTunNameRe  = regexp.MustCompile(`^bypass-tun-[0-9a-f]+$`)
)

// labTunNameMatches — имя TUN по режиму захвата. split создаёт
// bypass-tun-<4hex> (splitPlan в external.go); full на Windows —
// bypass-tun-<12 hex> (fmt.Sprintf("bypass-tun-%x", [6]byte) в
// tunnel_windows.go, имя проходит FullBridgeConfig), поэтому для full
// допускается любая hex-суффиксация префикса.
func labTunNameMatches(mode, name string) bool {
	switch mode {
	case "split":
		return labSplitTunNameRe.MatchString(name)
	case "full":
		return labFullTunNameRe.MatchString(name)
	}
	return false
}

// labTunAddrsMatches — адреса TUN по режиму: split — оба документированных
// (IPv4 198.18.0.1 + IPv6 fdfe:dcba:9876::1, SplitBridgeConfig); full —
// только IPv4 198.18.0.1/30 (FullBridgeConfig: адрес TunnelIP+"/30"),
// IPv6-адреса split на full-адаптере быть не должно.
func labTunAddrsMatches(mode string, ips []string) bool {
	var v4, v6 bool
	for _, s := range ips {
		if s == "198.18.0.1" {
			v4 = true
		}
		if s == "fdfe:dcba:9876::1" {
			v6 = true
		}
	}
	switch mode {
	case "split":
		return v4 && v6
	case "full":
		return v4 && !v6
	}
	return false
}

// labWaitTunForMode ждёт отсутствия адаптеров (present=false, проверка общая
// для split/full) или ровно один адаптер этого сеанса с именем и адресами,
// соответствующими режиму захвата (split/full).
func labWaitTunForMode(t *testing.T, mode string, present bool, timeout time.Duration) string {
	t.Helper()
	if mode != "split" && mode != "full" {
		t.Fatalf("unknown capture mode %q", mode)
	}
	deadline := time.Now().Add(timeout)
	saw := labTunInterfaces()
	for {
		names := labTunInterfaces()
		saw = names
		if !present {
			if len(names) == 0 {
				return ""
			}
		} else if len(names) == 1 {
			name := names[0]
			if labTunNameMatches(mode, name) {
				if i, err := net.InterfaceByName(name); err == nil {
					var ips []string
					if addrs, err := i.Addrs(); err == nil {
						for _, a := range addrs {
							ip, _, _ := net.ParseCIDR(a.String())
							if ip != nil {
								ips = append(ips, ip.String())
							}
						}
					}
					if labTunAddrsMatches(mode, ips) {
						return name
					}
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("TUN adapter (%s) present=%v not confirmed; observed=%v", mode, present, saw)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// labWaitTun — прежняя проверка split-адаптера (TestWindowsSplitLab).
// Отсутствие адаптеров (present=false) проверяется одинаково для обоих режимов.
func labWaitTun(t *testing.T, present bool, timeout time.Duration) string {
	t.Helper()
	return labWaitTunForMode(t, "split", present, timeout)
}

type labVRExit struct {
	mu        sync.Mutex
	hostIP    string
	httpAddr  string
	socksAddr string
	socksLn   net.Listener
	httpSrv   *http.Server
	targets   []string
	journal   string
	closed    bool
	downFlag  bool
	conns     map[net.Conn]struct{}
	udpRelays map[*net.UDPConn]struct{}
	udpTarget map[string]int
	udpPay    map[string]int
}

func newLabVRExit(t *testing.T, hostIP, journal string) *labVRExit {
	t.Helper()
	x := &labVRExit{hostIP: hostIP, journal: journal, conns: map[net.Conn]struct{}{}, udpRelays: map[*net.UDPConn]struct{}{}, udpTarget: map[string]int{}, udpPay: map[string]int{}}
	httpLn, err := net.Listen("tcp4", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		t.Fatalf("vpn http listen: %v", err)
	}
	x.httpAddr = httpLn.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		x.record("vpn-http", "vpn", r.Host)
		w.Header().Set("X-BM-Lab-Exit", "vpn")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "BM-LAB-VPN")
	})
	x.httpSrv = &http.Server{Handler: mux}
	go func() { _ = x.httpSrv.Serve(httpLn) }()
	socksLn, err := net.Listen("tcp4", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		t.Fatalf("vpn socks listen: %v", err)
	}
	x.socksAddr = socksLn.Addr().String()
	x.socksLn = socksLn
	go x.accept(socksLn)
	return x
}

func (x *labVRExit) port() int {
	_, p, _ := net.SplitHostPort(x.socksAddr)
	n, _ := strconv.Atoi(p)
	return n
}

func (x *labVRExit) record(kind, exit, target string) {
	x.recordPacket(kind, exit, target, "")
}

func (x *labVRExit) recordPacket(kind, exit, target, payload string) {
	line, _ := json.Marshal(map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "kind": kind, "exit": exit, "target": target, "payload": payload, "direction": "request"})
	x.mu.Lock()
	if exit == "vpn" {
		x.targets = append(x.targets, target)
	}
	x.mu.Unlock()
	if x.journal != "" {
		if f, err := os.OpenFile(x.journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
}

// recordUDP — управляемый UDP-ответчик VPN-выхода: фиксирует цель, номер
// пакета (полезную нагрузку) и идентификатор выхода vpn.
func (x *labVRExit) recordUDP(target, payload string) {
	x.mu.Lock()
	x.udpTarget[target]++
	x.udpPay[payload]++
	x.mu.Unlock()
	x.recordPacket("vpn-udp", "vpn", target, payload)
}

func (x *labVRExit) countUDPTarget(target string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.udpTarget[target]
}

func (x *labVRExit) countUDPPayload(payload string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.udpPay[payload]
}

func (x *labVRExit) trackConn(c net.Conn) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.downFlag || x.closed {
		return false
	}
	x.conns[c] = struct{}{}
	return true
}

func (x *labVRExit) untrackConn(c net.Conn) {
	x.mu.Lock()
	delete(x.conns, c)
	x.mu.Unlock()
}

func (x *labVRExit) trackUDP(c *net.UDPConn) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.downFlag || x.closed {
		return false
	}
	x.udpRelays[c] = struct{}{}
	return true
}

func (x *labVRExit) untrackUDP(c *net.UDPConn) {
	x.mu.Lock()
	delete(x.udpRelays, c)
	x.mu.Unlock()
}

// udpSocksRelay — SOCKS5 UDP ASSOCIATE ответчик VPN-выхода: принимает
// датаграммы движка и возвращает полезную нагрузку с маркером BM-LAB-VPN.
func (x *labVRExit) handleUDPAssociate(c net.Conn) {
	ip := net.ParseIP(x.hostIP).To4()
	if ip == nil {
		_, _ = c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip, Port: 0})
	if err != nil {
		_, _ = c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	if !x.trackUDP(relay) {
		_ = relay.Close()
		return
	}
	defer func() {
		x.untrackUDP(relay)
		_ = relay.Close()
	}()
	port := relay.LocalAddr().(*net.UDPAddr).Port
	reply := []byte{5, 0, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(port >> 8), byte(port)}
	if _, err := c.Write(reply); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	go func() {
		_, _ = io.Copy(io.Discard, c)
		_ = relay.Close()
	}()
	buf := make([]byte, 65535)
	for {
		n, from, err := relay.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 4 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 {
			continue
		}
		target, payload, hdrLen, err := labParseSocksUDP(buf[:n])
		if err != nil {
			continue
		}
		x.recordUDP(target, string(payload))
		resp := append([]byte(nil), buf[:hdrLen]...)
		resp = append(resp, []byte("BM-LAB-VPN:")...)
		resp = append(resp, payload...)
		_, _ = relay.WriteToUDP(resp, from)
	}
}

func (x *labVRExit) countTarget(substr string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	n := 0
	for _, tgt := range x.targets {
		if strings.Contains(tgt, substr) {
			n++
		}
	}
	return n
}

func (x *labVRExit) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go x.handle(c)
	}
}

func (x *labVRExit) down() {
	x.mu.Lock()
	x.downFlag = true
	if x.socksLn != nil {
		_ = x.socksLn.Close()
		x.socksLn = nil
	}
	conns := make([]net.Conn, 0, len(x.conns))
	for c := range x.conns {
		conns = append(conns, c)
	}
	relays := make([]*net.UDPConn, 0, len(x.udpRelays))
	for r := range x.udpRelays {
		relays = append(relays, r)
	}
	x.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	for _, r := range relays {
		_ = r.Close()
	}
}

func (x *labVRExit) up(t *testing.T) {
	t.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || x.socksLn != nil {
		return
	}
	ln, err := net.Listen("tcp4", x.socksAddr)
	if err != nil {
		t.Fatalf("vpn socks re-listen: %v", err)
	}
	x.downFlag = false
	x.socksLn = ln
	go x.accept(ln)
}

// selfCheck проверяет, что после down()/up() слушатель VPN-выхода реально
// переслушан и обслуживает SOCKS CONNECT (отдельная цель, журнал растёт).
func (x *labVRExit) selfCheck(t *testing.T, probeTarget string) {
	t.Helper()
	before := x.countTarget(probeTarget)
	c, err := net.DialTimeout("tcp4", x.socksAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("vpn self-check: dial %s: %v", x.socksAddr, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		t.Fatalf("vpn self-check: greeting: %v", err)
	}
	var g [2]byte
	if _, err := io.ReadFull(c, g[:]); err != nil || g[0] != 5 || g[1] != 0 {
		t.Fatalf("vpn self-check: greeting reply %v %v", g, err)
	}
	host, portStr, err := net.SplitHostPort(probeTarget)
	if err != nil {
		t.Fatalf("vpn self-check target %q: %v", probeTarget, err)
	}
	ip := net.ParseIP(host).To4()
	port, err := strconv.Atoi(portStr)
	if ip == nil || err != nil || port < 1 || port > 65535 {
		t.Fatalf("vpn self-check target %q: нужен IPv4:port", probeTarget)
	}
	req := []byte{5, 1, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(port >> 8), byte(port)}
	if _, err := c.Write(req); err != nil {
		t.Fatalf("vpn self-check: request: %v", err)
	}
	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil || rep[0] != 5 || rep[1] != 0 {
		t.Fatalf("vpn self-check: reply %v %v", rep, err)
	}
	if _, err := c.Write([]byte("GET / HTTP/1.0\r\nHost: selfcheck\r\n\r\n")); err != nil {
		t.Fatalf("vpn self-check: http write: %v", err)
	}
	body, err := io.ReadAll(c)
	if err != nil && len(body) == 0 {
		t.Fatalf("vpn self-check: http read: %v", err)
	}
	if !strings.Contains(string(body), "BM-LAB-VPN") {
		t.Fatalf("vpn self-check: неожиданный ответ %q", body)
	}
	if x.countTarget(probeTarget) <= before {
		time.Sleep(200 * time.Millisecond)
	}
	if x.countTarget(probeTarget) <= before {
		t.Fatalf("vpn self-check: журнал не вырос для %s", probeTarget)
	}
	t.Logf("PASS vpn self-check: слушатель %s переслушан, target=%s exit=vpn journal=%d", x.socksAddr, probeTarget, x.countTarget(probeTarget))
}

func (x *labVRExit) close() {
	x.mu.Lock()
	x.closed = true
	if x.socksLn != nil {
		_ = x.socksLn.Close()
		x.socksLn = nil
	}
	x.mu.Unlock()
	x.down()
	if x.httpSrv != nil {
		_ = x.httpSrv.Close()
	}
}

// handle is a minimal SOCKS5 CONNECT exit: it records the requested target
// and forwards the stream to the stand's "VPN exit" HTTP responder.
func (x *labVRExit) handle(c net.Conn) {
	defer c.Close()
	if !x.trackConn(c) {
		return
	}
	defer x.untrackConn(c)
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	var head [2]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 5 {
		return
	}
	if req[1] == 3 {
		// SOCKS5-клиент sing-box передаёт в UDP ASSOCIATE адрес назначения
		// (ATYP=4 даже для IPv4-mapped адреса, и ATYP=4 для IPv6); адрес в
		// запросе не используется, но должен быть прочитан по его ATYP.
		if err := labDiscardSocksAddr(c, req[3]); err != nil {
			return
		}
		x.handleUDPAssociate(c)
		return
	}
	if req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1:
		var ip [4]byte
		if _, err := io.ReadFull(c, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		name := make([]byte, int(l[0]))
		if _, err := io.ReadFull(c, name); err != nil {
			return
		}
		host = string(name)
	case 4:
		var ip [16]byte
		if _, err := io.ReadFull(c, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	default:
		return
	}
	var portB [2]byte
	if _, err := io.ReadFull(c, portB[:]); err != nil {
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(portB[0])<<8|int(portB[1])))
	x.record("vpn-exit", "vpn", target)
	up, err := net.DialTimeout("tcp4", x.httpAddr, 3*time.Second)
	if err != nil {
		_, _ = c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	if _, err := c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done
}

// labDirectExit — локальный HTTP-ответчик на hostIP, достижимый только
// прямым outbound движка (bind_interface → Ethernet). Счётчик запросов и
// журнал фиксируют фактический direct-выход для цели, чьё правило совпадает с
// правилом B.
type labDirectExit struct {
	mu      sync.Mutex
	addr    string
	udpAddr string
	udpConn *net.UDPConn
	udpN    int
	udpPay  map[string]int
	hitsN   int
	journal string
	srv     *http.Server
	ln      net.Listener
}

func newLabDirectExit(t *testing.T, hostIP, journal string) *labDirectExit {
	t.Helper()
	ln, err := net.Listen("tcp4", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		t.Fatalf("direct responder listen: %v", err)
	}
	uc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(hostIP).To4(), Port: 0})
	if err != nil {
		ln.Close()
		t.Fatalf("direct UDP responder listen: %v", err)
	}
	d := &labDirectExit{addr: ln.Addr().String(), udpAddr: uc.LocalAddr().String(), udpConn: uc, udpPay: map[string]int{}, journal: journal, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		d.record(r.Host)
		w.Header().Set("X-BM-Lab-Exit", "direct")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "BM-LAB-DIRECT")
	})
	d.srv = &http.Server{Handler: mux}
	go func() { _ = d.srv.Serve(ln) }()
	go d.serveUDP()
	return d
}

// serveUDP — управляемый UDP-ответчик direct-выхода: фиксирует номер пакета
// (полезную нагрузку), цель (свой адрес) и идентификатор выхода direct.
func (d *labDirectExit) serveUDP() {
	buf := make([]byte, 65535)
	for {
		n, from, err := d.udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		payload := string(buf[:n])
		d.mu.Lock()
		d.udpN++
		d.udpPay[payload]++
		d.mu.Unlock()
		line, _ := json.Marshal(map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "kind": "direct-udp", "exit": "direct", "target": d.udpAddr, "payload": payload, "direction": "request", "src": from.String()})
		if d.journal != "" {
			if f, err := os.OpenFile(d.journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
		}
		_, _ = d.udpConn.WriteToUDP(append([]byte("BM-LAB-DIRECT:"), buf[:n]...), from)
	}
}

func (d *labDirectExit) udpHits() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.udpN
}

func (d *labDirectExit) countUDPPayload(payload string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.udpPay[payload]
}

func (d *labDirectExit) record(target string) {
	d.mu.Lock()
	d.hitsN++
	d.mu.Unlock()
	line, _ := json.Marshal(map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "kind": "direct-http", "exit": "direct", "target": target})
	if d.journal != "" {
		if f, err := os.OpenFile(d.journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
}

func (d *labDirectExit) hits() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hitsN
}

func (d *labDirectExit) close() {
	if d.srv != nil {
		_ = d.srv.Close()
	}
	if d.udpConn != nil {
		_ = d.udpConn.Close()
	}
}

// labSOCKSClient — клиент без proxy-переменных окружения, который явно идёт в
// штатный локальный вход политики движка (тот же SOCKS, куда направлен
// TUN-мост) и дальше подчиняется правилам движка direct/proxy.
func labSOCKSClient(listen string, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:             http.ProxyURL(&url.URL{Scheme: "socks5", Host: listen}),
		DisableKeepAlives: true,
		DialContext:       (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func labWaitDirectLocal(t *testing.T, direct *labDirectExit, listen, label string) {
	t.Helper()
	client := labSOCKSClient(listen, 10*time.Second)
	before := direct.hits()
	for i := 0; i < 5; i++ {
		code, hdr, body, err := labGet(client, "http://"+direct.addr+"/")
		if err == nil && code == http.StatusOK && hdr.Get("X-BM-Lab-Exit") == "direct" && strings.Contains(body, "BM-LAB-DIRECT") {
			if direct.hits() <= before {
				time.Sleep(200 * time.Millisecond)
			}
			if direct.hits() <= before {
				t.Fatalf("%s: direct marker without direct-responder journal increment", label)
			}
			t.Logf("PASS %s: %s exit=direct direct-responder hits=%d", label, direct.addr, direct.hits())
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s: local target %s did not exit through direct responder", label, direct.addr)
}

func labWaitVPNLocal(t *testing.T, vpn *labVRExit, direct *labDirectExit, listen, label string) {
	t.Helper()
	client := labSOCKSClient(listen, 10*time.Second)
	beforeDirect := direct.hits()
	beforeVPN := vpn.countTarget(direct.addr)
	for i := 0; i < 5; i++ {
		code, hdr, body, err := labGet(client, "http://"+direct.addr+"/")
		if err == nil && code == http.StatusOK && hdr.Get("X-BM-Lab-Exit") == "vpn" && strings.Contains(body, "BM-LAB-VPN") {
			if direct.hits() != beforeDirect {
				t.Fatalf("%s: VPN route hit direct responder (%d -> %d)", label, beforeDirect, direct.hits())
			}
			if vpn.countTarget(direct.addr) <= beforeVPN {
				time.Sleep(200 * time.Millisecond)
			}
			if vpn.countTarget(direct.addr) <= beforeVPN {
				t.Fatalf("%s: VPN marker without stand journal record for %s", label, direct.addr)
			}
			t.Logf("PASS %s: %s exit=vpn journal=%d directHits=%d", label, direct.addr, vpn.countTarget(direct.addr), direct.hits())
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s: local target %s did not exit through VPN", label, direct.addr)
}

// labExpectNoFallbackLocal — VPN-выход закрыт, правило цели = proxy: запрос не
// должен ни пройти, ни попасть в прямой ответчик (падение при попадании).
func labExpectNoFallbackLocal(t *testing.T, direct *labDirectExit, listen, label string) {
	t.Helper()
	client := labSOCKSClient(listen, 5*time.Second)
	before := direct.hits()
	for i := 0; i < 3; i++ {
		_, hdr, body, err := labGet(client, "http://"+direct.addr+"/")
		if err == nil && (hdr.Get("X-BM-Lab-Exit") == "direct" || strings.Contains(body, "BM-LAB-DIRECT")) {
			t.Fatalf("%s: fallback to direct detected (direct responder answered for %s)", label, direct.addr)
		}
		time.Sleep(400 * time.Millisecond)
	}
	if direct.hits() != before {
		t.Fatalf("%s: direct responder was hit while VPN exit is down (%d -> %d)", label, before, direct.hits())
	}
	t.Logf("PASS %s: forced VPN did not fall back to direct (direct-responder hits unchanged=%d)", label, direct.hits())
}

func labHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		DialContext:       (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func labGet(client *http.Client, url string) (int, http.Header, string, error) {
	resp, err := client.Get(url)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, resp.Header, string(raw), err
}

// --- §3: управляемый UDP-клиент и SOCKS UDP ---

// labBuildSocksUDP сериализует SOCKS5 UDP-датаграмму (ATYP по семейству).
func labBuildSocksUDP(target netip.AddrPort, payload []byte) []byte {
	var b []byte
	if target.Addr().Is4() {
		b = append([]byte{0, 0, 0, 1}, target.Addr().AsSlice()...)
	} else {
		b = append([]byte{0, 0, 0, 4}, target.Addr().AsSlice()...)
	}
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], target.Port())
	b = append(b, pb[:]...)
	return append(b, payload...)
}

// labDiscardSocksAddr читает адрес SOCKS5-запроса (ATYP IPv4/IPv6/домен +
// порт) из потока и отбрасывает его.
func labDiscardSocksAddr(r io.Reader, atyp byte) error {
	switch atyp {
	case 1:
		var b [4 + 2]byte
		_, err := io.ReadFull(r, b[:])
		return err
	case 4:
		var b [16 + 2]byte
		_, err := io.ReadFull(r, b[:])
		return err
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return err
		}
		b := make([]byte, int(l[0])+2)
		_, err := io.ReadFull(r, b)
		return err
	default:
		return fmt.Errorf("unsupported socks request atyp %d", atyp)
	}
}

// labParseSocksUDP разбирает SOCKS5 UDP-датаграмму: цель, полезная нагрузка,
// длина заголовка. Домен переписывается как есть.
func labParseSocksUDP(b []byte) (string, []byte, int, error) {
	if len(b) < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
		return "", nil, 0, fmt.Errorf("bad socks udp header")
	}
	var host string
	var i int
	switch b[3] {
	case 1:
		if len(b) < 10 {
			return "", nil, 0, fmt.Errorf("short socks udp ipv4")
		}
		host = net.IP(b[4:8]).String()
		i = 8
	case 4:
		if len(b) < 22 {
			return "", nil, 0, fmt.Errorf("short socks udp ipv6")
		}
		host = net.IP(b[4:20]).String()
		i = 20
	case 3:
		if len(b) < 5 {
			return "", nil, 0, fmt.Errorf("short socks udp domain")
		}
		l := int(b[4])
		if len(b) < 5+l+2 {
			return "", nil, 0, fmt.Errorf("short socks udp domain body")
		}
		host = string(b[5 : 5+l])
		i = 5 + l
	default:
		return "", nil, 0, fmt.Errorf("unsupported socks udp atyp %d", b[3])
	}
	port := binary.BigEndian.Uint16(b[i : i+2])
	i += 2
	return net.JoinHostPort(host, strconv.Itoa(int(port))), b[i:], i, nil
}

// labReadSocksReply читает ответ SOCKS5 (VER REP RSV ATYP ADDR PORT).
func labReadSocksReply(r io.Reader) (byte, string, int, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, "", 0, err
	}
	if h[0] != 5 {
		return 0, "", 0, fmt.Errorf("socks reply version %d", h[0])
	}
	var host string
	switch h[3] {
	case 1:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, "", 0, err
		}
		host = net.IP(b[:]).String()
	case 4:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, "", 0, err
		}
		host = net.IP(b[:]).String()
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return 0, "", 0, err
		}
		name := make([]byte, int(l[0]))
		if _, err := io.ReadFull(r, name); err != nil {
			return 0, "", 0, err
		}
		host = string(name)
	default:
		return 0, "", 0, fmt.Errorf("unsupported socks reply atyp %d", h[3])
	}
	var pb [2]byte
	if _, err := io.ReadFull(r, pb[:]); err != nil {
		return 0, "", 0, err
	}
	return h[1], host, int(binary.BigEndian.Uint16(pb[:])), nil
}

// labSocksUDPExchange — обычный UDP-клиент через штатный SOCKS5 UDP ASSOCIATE
// вход политики движка (127.0.0.1:<listen>): даёт реальному движку решать
// direct/proxy/block по правилу цели.
func labSocksUDPExchange(listen string, target netip.AddrPort, payload []byte, timeout time.Duration) ([]byte, error) {
	ctrl, err := net.DialTimeout("tcp4", listen, timeout)
	if err != nil {
		return nil, err
	}
	defer ctrl.Close()
	_ = ctrl.SetDeadline(time.Now().Add(timeout))
	if _, err := ctrl.Write([]byte{5, 1, 0}); err != nil {
		return nil, err
	}
	var greet [2]byte
	if _, err := io.ReadFull(ctrl, greet[:]); err != nil {
		return nil, err
	}
	if greet[0] != 5 || greet[1] != 0 {
		return nil, fmt.Errorf("socks greeting %v", greet)
	}
	if _, err := ctrl.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return nil, err
	}
	rep, host, port, err := labReadSocksReply(ctrl)
	if err != nil {
		return nil, err
	}
	if rep != 0 {
		return nil, fmt.Errorf("socks udp associate rep=%d", rep)
	}
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	uc, err := net.DialTimeout("udp4", net.JoinHostPort(host, strconv.Itoa(port)), timeout)
	if err != nil {
		return nil, err
	}
	defer uc.Close()
	_ = uc.SetDeadline(time.Now().Add(timeout))
	if _, err := uc.Write(labBuildSocksUDP(target, payload)); err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	n, err := uc.Read(buf)
	if err != nil {
		return nil, err
	}
	_, got, _, err := labParseSocksUDP(buf[:n])
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), got...), nil
}

// labUDPClientSeries — серия нумерованных датаграмм с одного обычного
// UDP-сокета: проверяет точную полезную нагрузку, маркер выхода, отсутствие
// дублей и лишних ответов.
func labUDPClientSeries(t *testing.T, conn net.Conn, marker, prefix string, count int, timeout time.Duration) []string {
	t.Helper()
	buf := make([]byte, 65535)
	sent := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		p := fmt.Sprintf("%s:%d", prefix, i)
		_ = conn.SetDeadline(time.Now().Add(timeout))
		if _, err := conn.Write([]byte(p)); err != nil {
			t.Fatalf("%s: запись %q: %v", prefix, p, err)
		}
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("%s: ответ на %q не получен: %v", prefix, p, err)
		}
		got := string(buf[:n])
		if !strings.HasPrefix(got, marker) {
			t.Fatalf("%s: маркер выхода %q не совпал: %q", prefix, marker, got)
		}
		body := strings.TrimPrefix(got, marker)
		if body != p {
			t.Fatalf("%s: полезная нагрузка %q != запрос %q", prefix, body, p)
		}
		for _, prev := range sent {
			if prev == body {
				t.Fatalf("%s: дубль полезной нагрузки %q", prefix, body)
			}
		}
		sent = append(sent, body)
	}
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("%s: лишний ответ после серии: %q", prefix, buf[:n])
	}
	return sent
}

// labUDPExpectBlocked — цель запрещена или пути нет: ответа быть не должно.
// Ошибка записи сама по себе не считается доказательством запрета; вызовы
// дополнительно проверяют журналы/счётчики выходов (пакет туда не дошёл).
func labUDPExpectBlocked(t *testing.T, conn net.Conn, payload string, timeout time.Duration) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte(payload)); err != nil {
		t.Fatalf("UDP %s: запись не удалась (%v) — это не доказательство запрета", payload, err)
	}
	buf := make([]byte, 65535)
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("UDP %s: неожиданный ответ %q (ожидалась тишина/запрет)", payload, buf[:n])
	}
}

func labCheckUDPOriginal(t *testing.T, engine, listen string, vpn *labVRExit, direct *labDirectExit) {
	t.Helper()
	p := func(s string) string { return engine + "-" + s }
	directBefore := direct.udpHits()
	// 1. TUN IPv4 → VPN: обычный сокет клиента, серия нумерованных пакетов.
	vpnB := net.JoinHostPort(labTargetB, "19120")
	conn, err := net.DialTimeout("udp4", vpnB, 5*time.Second)
	if err != nil {
		t.Fatalf("%s UDP TUN IPv4 VPN dial: %v", engine, err)
	}
	payloads := labUDPClientSeries(t, conn, "BM-LAB-VPN:", p("tun-vpn"), 5, 4*time.Second)
	conn.Close()
	for _, p := range payloads {
		if n := vpn.countUDPPayload(p); n != 1 {
			t.Fatalf("%s UDP TUN VPN: пакет %q в журнале выхода x%d", engine, p, n)
		}
	}
	if n := vpn.countUDPTarget(vpnB); n < len(payloads) {
		t.Fatalf("%s UDP TUN VPN: записей цели %s=%d, ожидалось >=%d", engine, vpnB, n, len(payloads))
	}
	if direct.udpHits() != directBefore {
		t.Fatalf("%s UDP TUN VPN hit direct responder (%d -> %d)", engine, directBefore, direct.udpHits())
	}
	t.Logf("PASS %s UDP TUN IPv4 VPN: %d нумерованных пакетов, payload=точно, exit=vpn, target=%s, direct-udp без изменений", engine, len(payloads), vpnB)

	// 2. TUN IPv4 → запрет: движок reject, ни один ответчик не получает пакет.
	blockTarget := net.JoinHostPort(labTargetBlock, "19122")
	bconn, err := net.DialTimeout("udp4", blockTarget, 5*time.Second)
	if err != nil {
		t.Fatalf("%s UDP TUN block dial: %v", engine, err)
	}
	labUDPExpectBlocked(t, bconn, p("tun-block:1"), 1200*time.Millisecond)
	bconn.Close()
	if vpn.countUDPTarget(blockTarget) != 0 || vpn.countUDPPayload(p("tun-block:1")) != 0 || direct.countUDPPayload(p("tun-block:1")) != 0 {
		t.Fatalf("%s UDP TUN block: запрещённый пакет дошёл до выхода (vpn target=%d payload=%d direct=%d)", engine,
			vpn.countUDPTarget(blockTarget), vpn.countUDPPayload(p("tun-block:1")), direct.countUDPPayload(p("tun-block:1")))
	}
	t.Logf("PASS %s UDP TUN IPv4 block: %s не получил ответа и записи на выходах", engine, blockTarget)

	// 3. SOCKS UDP через вход политики: локальный direct-ответчик имеет правило
	// routeB=proxy → в исходных правилах выходит через VPN, НЕ через direct.
	dirAP := netip.MustParseAddrPort(direct.udpAddr)
	got, err := labSocksUDPExchange(listen, dirAP, []byte(p("socks-direct:1")), 6*time.Second)
	if err != nil {
		t.Fatalf("%s UDP SOCKS proxy-правило для direct-ответчика: %v", engine, err)
	}
	if string(got) != "BM-LAB-VPN:"+p("socks-direct:1") {
		t.Fatalf("%s UDP SOCKS proxy-правило: ответ %q", engine, got)
	}
	if direct.udpHits() != directBefore || direct.countUDPPayload(p("socks-direct:1")) != 0 {
		t.Fatalf("%s UDP SOCKS proxy-правило попало в direct-ответчик: %d -> %d", engine, directBefore, direct.udpHits())
	}
	if vpn.countUDPPayload(p("socks-direct:1")) != 1 {
		t.Fatalf("%s UDP SOCKS proxy-правило: журнал VPN=%d", engine, vpn.countUDPPayload(p("socks-direct:1")))
	}

	// 4. SOCKS UDP на цель B → VPN.
	got, err = labSocksUDPExchange(listen, netip.MustParseAddrPort(vpnB), []byte(p("socks-vpn:1")), 6*time.Second)
	if err != nil || string(got) != "BM-LAB-VPN:"+p("socks-vpn:1") {
		t.Fatalf("%s UDP SOCKS цель B: ответ %q err=%v", engine, got, err)
	}
	if vpn.countUDPPayload(p("socks-vpn:1")) != 1 {
		t.Fatalf("%s UDP SOCKS цель B: журнал VPN=%d", engine, vpn.countUDPPayload(p("socks-vpn:1")))
	}

	// 5. IPv6-цель через SOCKS UDP: VPN-выход и запрет.
	v6B := netip.MustParseAddrPort(net.JoinHostPort(labTargetV6B, "19220"))
	got, err = labSocksUDPExchange(listen, v6B, []byte(p("socks-v6-vpn:1")), 6*time.Second)
	if err != nil || string(got) != "BM-LAB-VPN:"+p("socks-v6-vpn:1") {
		t.Fatalf("%s UDP SOCKS IPv6 цель B: ответ %q err=%v", engine, got, err)
	}
	if vpn.countUDPPayload(p("socks-v6-vpn:1")) != 1 || vpn.countUDPTarget(v6B.String()) < 1 {
		t.Fatalf("%s UDP SOCKS IPv6 цель B: журнал payload=%d target=%d", engine, vpn.countUDPPayload(p("socks-v6-vpn:1")), vpn.countUDPTarget(v6B.String()))
	}
	v6Block := netip.MustParseAddrPort(net.JoinHostPort(labTargetV6Block, "19222"))
	if got, err := labSocksUDPExchange(listen, v6Block, []byte(p("socks-v6-block:1")), 1500*time.Millisecond); err == nil {
		t.Fatalf("%s UDP SOCKS IPv6 запрет: неожиданный ответ %q", engine, got)
	}
	if vpn.countUDPPayload(p("socks-v6-block:1")) != 0 || direct.countUDPPayload(p("socks-v6-block:1")) != 0 {
		t.Fatalf("%s UDP SOCKS IPv6 запрет дошёл до выхода", engine)
	}
	t.Logf("PASS %s UDP SOCKS IPv6: цель B exit=vpn payload=точно, запрет без ответа и без передачи", engine)

	// 6. IPv6 через TUN.
	if engine == "xray" {
		// Подтверждённое ограничение движка xray 26.11.9: socks-клиент
		// sing-box-моста передаёт в UDP ASSOCIATE адрес назначения (для IPv6 —
		// ATYP=4); xray отвечает rep=0, но датаграммы не релеит (локально:
		// zero-request OK, v6-address-request timeout, journal=0). IPv6 UDP
		// для xray проверен выше через SOCKS-вход (VPN + блок).
		t.Logf("SKIP %s UDP TUN IPv6 VPN/block: подтверждённое ограничение движка xray 26.11.9 (UDP ASSOCIATE request с IPv6-адресом назначения не релеит датаграммы; SOCKS UDP IPv6 VPN/block проверены выше)", engine)
	} else {
		labCheckUDPTunIPv6(t, engine, vpn, direct, p("tun-v6"))
	}
}

// labCheckUDPTunIPv6 — IPv6 через TUN для движка, который реально его
// проксирует (sing-box). Ограниченный warm-up: первый UDP6-пакет после
// поднятия TUN может потеряться до готовности IPv6-маршрута; каждая попытка
// имеет новый номер (без повтора данных), доставленный warm-up учитывается в
// журнале. Затем строгая серия из 3 нумерованных пакетов: точная нагрузка,
// без дублей и лишних ответов; запрет — без ответа и без записи на выходах.
func labCheckUDPTunIPv6(t *testing.T, engine string, vpn *labVRExit, direct *labDirectExit, prefix string) {
	t.Helper()
	target := net.JoinHostPort(labTargetV6B, "19221")
	dial := func() (net.Conn, error) {
		return net.DialTimeout("udp6", target, 3*time.Second)
	}
	conn, err := dial()
	// Windows can briefly withdraw the route when an address finishes DAD.
	// Only retry socket creation, never replay any payload.
	for limit := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(limit); {
		time.Sleep(200 * time.Millisecond)
		conn, err = dial()
	}
	if err != nil {
		t.Fatalf("%s UDP TUN IPv6 dial %s: %v", engine, target, err)
	}
	// Замыкание: при ошибке записи conn пересоздаётся, defer должен закрыть
	// актуальное (последнее) соединение, а не первоначальное.
	defer func() { _ = conn.Close() }()
	buf := make([]byte, 65535)
	directBefore := direct.udpHits()
	journalBefore := vpn.countUDPTarget(target)
	delivered := 0
	warm := 0
	deadline := time.Now().Add(8 * time.Second)
	for delivered == 0 && time.Now().Before(deadline) {
		warm++
		payload := fmt.Sprintf("%s:warmup:%d", prefix, warm)
		_ = conn.SetDeadline(time.Now().Add(1200 * time.Millisecond))
		if _, err := conn.Write([]byte(payload)); err != nil {
			_ = conn.Close()
			conn, err = dial()
			if err != nil {
				t.Fatalf("%s UDP TUN IPv6: dial после warm-up: %v", engine, err)
			}
			continue
		}
		n, rerr := conn.Read(buf)
		if rerr != nil {
			continue
		}
		want := "BM-LAB-VPN:" + payload
		if string(buf[:n]) != want {
			t.Fatalf("%s UDP TUN IPv6 warm-up %d: ответ %q != %q", engine, warm, buf[:n], want)
		}
		if c := vpn.countUDPPayload(payload); c != 1 {
			t.Fatalf("%s UDP TUN IPv6 warm-up %d: журнал %q x%d", engine, warm, payload, c)
		}
		delivered = 1
	}
	if delivered == 0 {
		t.Fatalf("%s UDP TUN IPv6 warm-up: нет ответа за 8с (%d попыток, журнал target=%d)", engine, warm, vpn.countUDPTarget(target))
	}
	t.Logf("%s UDP TUN IPv6 warm-up: %d попытка(и), первый доставленный пакет %q", engine, warm, fmt.Sprintf("%s:warmup:%d", prefix, warm))
	seen := map[string]bool{}
	for i := 1; i <= 3; i++ {
		payload := fmt.Sprintf("%s:%d", prefix, i)
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
		if _, err := conn.Write([]byte(payload)); err != nil {
			t.Fatalf("%s UDP TUN IPv6: запись %q: %v", engine, payload, err)
		}
		n, rerr := conn.Read(buf)
		if rerr != nil {
			t.Fatalf("%s UDP TUN IPv6: ответ на %q не получен: %v (журнал target=%d)", engine, payload, rerr, vpn.countUDPTarget(target))
		}
		want := "BM-LAB-VPN:" + payload
		if string(buf[:n]) != want {
			t.Fatalf("%s UDP TUN IPv6: ответ %q != %q", engine, buf[:n], want)
		}
		if seen[payload] {
			t.Fatalf("%s UDP TUN IPv6: дубль полезной нагрузки %q", engine, payload)
		}
		seen[payload] = true
		if c := vpn.countUDPPayload(payload); c != 1 {
			t.Fatalf("%s UDP TUN IPv6: журнал %q x%d", engine, payload, c)
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, rerr := conn.Read(buf); rerr == nil {
		t.Fatalf("%s UDP TUN IPv6: лишний ответ после серии: %q", engine, buf[:n])
	}
	if got := vpn.countUDPTarget(target) - journalBefore; got != delivered+3 {
		t.Fatalf("%s UDP TUN IPv6: журнал цели вырос на %d, ожидалось %d", engine, got, delivered+3)
	}
	if direct.udpHits() != directBefore {
		t.Fatalf("%s UDP TUN IPv6: direct-ответчик получил пакеты (%d -> %d)", engine, directBefore, direct.udpHits())
	}
	t.Logf("PASS %s UDP TUN IPv6 VPN: warm-up %d + серия 3 нумерованных пакетов, payload=точно, без дублей, exit=vpn", engine, warm)

	block6 := net.JoinHostPort(labTargetV6Block, "19223")
	c6b, err := net.DialTimeout("udp6", block6, 3*time.Second)
	if err != nil {
		t.Fatalf("%s UDP TUN IPv6 block dial %s: %v", engine, block6, err)
	}
	blockPayload := prefix + "-block:1"
	labUDPExpectBlocked(t, c6b, blockPayload, 1000*time.Millisecond)
	c6b.Close()
	if vpn.countUDPPayload(blockPayload) != 0 || direct.countUDPPayload(blockPayload) != 0 {
		t.Fatalf("%s UDP TUN IPv6 запрет дошёл до выхода", engine)
	}
	t.Logf("PASS %s UDP TUN IPv6 block: ответа нет и записи на выходах", engine)
}

func labCheckUDPForcedDown(t *testing.T, engine, listen string, vpn *labVRExit, direct *labDirectExit) {
	t.Helper()
	p := func(s string) string { return engine + "-" + s }
	directBefore := direct.udpHits()
	// TUN IPv4 цель B (правило proxy) при закрытом VPN: ответа нет, direct-ответчик не получает пакет.
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(labTargetB, "19130"), 4*time.Second)
	if err != nil {
		t.Fatalf("%s UDP forced VPN down: dial TUN-цели %s: %v", engine, labTargetB, err)
	}
	labUDPExpectBlocked(t, conn, p("tun-down:1"), 1200*time.Millisecond)
	conn.Close()
	if vpn.countUDPPayload(p("tun-down:1")) != 0 || direct.countUDPPayload(p("tun-down:1")) != 0 {
		t.Fatalf("%s UDP forced VPN down: пакет TUN дошёл до выхода (vpn=%d direct=%d)", engine, vpn.countUDPPayload(p("tun-down:1")), direct.countUDPPayload(p("tun-down:1")))
	}
	// SOCKS UDP на локальный direct-ответчик (правило routeB=proxy): не должен
	// провалиться в direct-ответчик.
	if got, err := labSocksUDPExchange(listen, netip.MustParseAddrPort(direct.udpAddr), []byte(p("socks-down:1")), 1500*time.Millisecond); err == nil {
		t.Fatalf("%s UDP forced VPN down: неожиданный ответ %q через вход политики", engine, got)
	}
	if direct.udpHits() != directBefore || direct.countUDPPayload(p("socks-down:1")) != 0 {
		t.Fatalf("%s UDP forced VPN down: fallback в direct-ответчик (%d -> %d)", engine, directBefore, direct.udpHits())
	}
	if vpn.countUDPPayload(p("socks-down:1")) != 0 {
		t.Fatalf("%s UDP forced VPN down: пакет дошёл до VPN-журнала", engine)
	}
	if c6, err := net.DialTimeout("udp6", net.JoinHostPort(labTargetV6B, "19230"), 2*time.Second); err != nil {
		t.Logf("SKIP %s UDP forced VPN down IPv6 dial: %v", engine, err)
	} else {
		labUDPExpectBlocked(t, c6, p("tun-v6-down:1"), 1000*time.Millisecond)
		c6.Close()
		if vpn.countUDPPayload(p("tun-v6-down:1")) != 0 || direct.countUDPPayload(p("tun-v6-down:1")) != 0 {
			t.Fatalf("%s UDP forced VPN down IPv6: пакет дошёл до выхода", engine)
		}
	}
	t.Logf("PASS %s UDP forced VPN down: ответа нет, direct-udp hits=%d без изменений", engine, direct.udpHits())
}

// labCheckUDPRestored — после подъёма VPN TUN UDP снова отвечает с маркером VPN.
func labCheckUDPRestored(t *testing.T, engine string, vpn *labVRExit) {
	t.Helper()
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(labTargetB, "19131"), 4*time.Second)
	if err != nil {
		t.Fatalf("%s UDP TUN restore dial: %v", engine, err)
	}
	defer conn.Close()
	series := labUDPClientSeries(t, conn, "BM-LAB-VPN:", engine+"-tun-restored", 2, 4*time.Second)
	for _, x := range series {
		if n := vpn.countUDPPayload(x); n != 1 {
			t.Fatalf("%s UDP TUN restore: пакет %q в журнале x%d", engine, x, n)
		}
	}
	t.Logf("PASS %s UDP TUN IPv4 восстановился после подъёма VPN", engine)
}

func labCheckUDPSwapped(t *testing.T, engine, listen string, vpn *labVRExit, direct *labDirectExit) {
	t.Helper()
	p := func(s string) string { return engine + "-" + s }
	directBefore := direct.udpHits()
	// Локальный direct-ответчик с routeB=direct: обычный SOCKS UDP клиент
	// получает маркер direct-ответчика, журнал direct растёт, VPN — нет.
	got, err := labSocksUDPExchange(listen, netip.MustParseAddrPort(direct.udpAddr), []byte(p("socks-swap:1")), 6*time.Second)
	if err != nil || string(got) != "BM-LAB-DIRECT:"+p("socks-swap:1") {
		t.Fatalf("%s UDP swapped direct: ответ %q err=%v", engine, got, err)
	}
	if direct.countUDPPayload(p("socks-swap:1")) != 1 || direct.udpHits() <= directBefore {
		t.Fatalf("%s UDP swapped direct: direct-ответчик не зафиксировал пакет (payload=%d hits=%d->%d)", engine,
			direct.countUDPPayload(p("socks-swap:1")), directBefore, direct.udpHits())
	}
	if vpn.countUDPPayload(p("socks-swap:1")) != 0 {
		t.Fatalf("%s UDP swapped direct: пакет попал в VPN-журнал", engine)
	}
	// TUN IPv4 цель A (после swap правило proxy) → VPN-маркер через обычный сокет.
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(labTargetA, "19111"), 5*time.Second)
	if err != nil {
		t.Fatalf("%s UDP TUN swapped A dial: %v", engine, err)
	}
	payloads := labUDPClientSeries(t, conn, "BM-LAB-VPN:", p("tun-a-swap"), 3, 4*time.Second)
	conn.Close()
	for _, p := range payloads {
		if n := vpn.countUDPPayload(p); n != 1 {
			t.Fatalf("%s UDP TUN swapped A: пакет %q в журнале x%d", engine, p, n)
		}
	}
	// TUN IPv4 цель B (после swap правило direct): не должна попадать в VPN.
	if bconn, err := net.DialTimeout("udp4", net.JoinHostPort(labTargetB, "19112"), 4*time.Second); err != nil {
		t.Logf("SKIP %s UDP TUN swapped B dial: %v", engine, err)
	} else {
		labUDPExpectBlocked(t, bconn, p("tun-b-swap:1"), 1200*time.Millisecond)
		bconn.Close()
	}
	if vpn.countUDPPayload(p("tun-b-swap:1")) != 0 || direct.countUDPPayload(p("tun-b-swap:1")) != 0 {
		t.Fatalf("%s UDP TUN swapped B: пакет дошёл до выхода", engine)
	}
	// IPv6-цель с routeB=direct через SOCKS UDP: VPN-маркера/записи нет.
	if got, err := labSocksUDPExchange(listen, netip.MustParseAddrPort(net.JoinHostPort(labTargetV6B, "19220")), []byte(p("socks-v6-swap:1")), 2*time.Second); err == nil {
		t.Fatalf("%s UDP swapped IPv6 direct: неожиданный ответ %q", engine, got)
	}
	if vpn.countUDPPayload(p("socks-v6-swap:1")) != 0 {
		t.Fatalf("%s UDP swapped IPv6 direct: пакет попал в VPN-журнал", engine)
	}
	t.Logf("PASS %s UDP swapped: direct-ответчик обслужил direct-цель, A через TUN ушёл в VPN, B direct не попал в VPN", engine)
}

func labCheckUDPCycle(t *testing.T, engine, label, listen string, vpn *labVRExit, direct *labDirectExit) {
	t.Helper()
	p := func(s string) string { return engine + "-" + label + "-" + s }
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(labTargetB, "19140"), 4*time.Second)
	if err != nil {
		t.Fatalf("%s UDP cycle dial: %v", engine, err)
	}
	payloads := labUDPClientSeries(t, conn, "BM-LAB-VPN:", p("tun"), 2, 4*time.Second)
	conn.Close()
	for _, p := range payloads {
		if vpn.countUDPPayload(p) != 1 {
			t.Fatalf("%s UDP cycle: пакет %q не зафиксирован в VPN-журнале", engine, p)
		}
	}
	directBefore := direct.udpHits()
	got, err := labSocksUDPExchange(listen, netip.MustParseAddrPort(direct.udpAddr), []byte(p("socks")), 5*time.Second)
	if err != nil || string(got) != "BM-LAB-VPN:"+p("socks") {
		t.Fatalf("%s UDP cycle SOCKS: ответ %q err=%v", engine, got, err)
	}
	if direct.udpHits() != directBefore {
		t.Fatalf("%s UDP cycle: proxy-правило попало в direct-ответчик", engine)
	}
}

func labWaitDirectA(t *testing.T, journal *labVRExit) {
	t.Helper()
	client := labHTTPClient(12 * time.Second)
	var lastErr error
	for i := 0; i < 3; i++ {
		if _, hdr, _, err := labGet(client, "http://"+labTargetA+"/"); err == nil && hdr.Get("X-BM-Lab-Exit") != "vpn" {
			journal.record("observe", "direct", labTargetA+":80")
			return
		} else if err != nil {
			lastErr = err
		}
		client.CloseIdleConnections()
		time.Sleep(time.Second)
	}
	t.Fatalf("direct target %s not reachable through engine direct outbound: %v", labTargetA, lastErr)
}

func labWaitVPNTarget(t *testing.T, journal *labVRExit, target, label string) {
	t.Helper()
	before := journal.countTarget(target + ":80")
	var last string
	for i := 0; i < 6; i++ {
		// Свежий клиент на каждую попытку: после возврата VPN-выхода не
		// переиспользуем возможное мёртвое соединение/транспорт.
		client := labHTTPClient(10 * time.Second)
		code, hdr, body, err := labGet(client, "http://"+target+"/")
		client.CloseIdleConnections()
		if err == nil && code == http.StatusOK && hdr.Get("X-BM-Lab-Exit") == "vpn" && strings.Contains(body, "BM-LAB-VPN") {
			if journal.countTarget(target+":80") <= before {
				time.Sleep(300 * time.Millisecond)
			}
			if journal.countTarget(target+":80") <= before {
				t.Fatalf("%s: VPN response seen but stand journal has no exit record for %s", label, target)
			}
			t.Logf("PASS %s: %s exit=vpn journal entries=%d (attempt %d)", label, target, journal.countTarget(target+":80"), i+1)
			return
		}
		if err != nil {
			last = fmt.Sprintf("err=%v", err)
		} else {
			last = fmt.Sprintf("code=%d exit=%q body=%q", code, hdr.Get("X-BM-Lab-Exit"), body)
		}
		time.Sleep(700 * time.Millisecond)
	}
	t.Fatalf("%s: %s did not exit through VPN (last: %s; journal entries=%d)", label, target, last, journal.countTarget(target+":80"))
}

func labExpectNoVPN(t *testing.T, journal *labVRExit, url, label string) {
	t.Helper()
	before := journal.countTarget(labTargetB + ":80")
	client := labHTTPClient(6 * time.Second)
	deadline := time.Now().Add(7 * time.Second)
	for time.Now().Before(deadline) {
		_, hdr, body, err := labGet(client, url)
		if err == nil && (hdr.Get("X-BM-Lab-Exit") == "vpn" || strings.Contains(body, "BM-LAB-VPN")) {
			t.Fatalf("%s: unexpected VPN response from %s", label, url)
		}
		if time.Now().After(deadline.Add(-500 * time.Millisecond)) {
			break
		}
		time.Sleep(time.Second)
	}
	if journal.countTarget(labTargetB+":80") != before {
		t.Fatalf("%s: VPN exit journal recorded %s while it must be unreachable", label, labTargetB)
	}
}

type labProc struct {
	PID, PPID int
	Name, Cmd string
}

func labProcs(t *testing.T) []labProc {
	t.Helper()
	script := `$ErrorActionPreference='SilentlyContinue'
Get-CimInstance Win32_Process -Filter "Name='sing-box.exe' OR Name='xray.exe' OR Name='bypass-manager.exe'" | ForEach-Object { [string]$_.ProcessId + '|' + [string]$_.ParentProcessId + '|' + $_.Name + '|' + $_.CommandLine }`
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		t.Fatalf("procs: %v", err)
	}
	var list []labProc
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 4)
		if len(parts) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
		ppid, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
		cmd := ""
		if len(parts) == 4 {
			cmd = parts[3]
		}
		list = append(list, labProc{PID: pid, PPID: ppid, Name: parts[2], Cmd: cmd})
	}
	return list
}

func labEnginePIDs(procs []labProc, daemonPID int, engine string) []int {
	var out []int
	for _, p := range procs {
		if strings.EqualFold(p.Name, engine+".exe") && p.PPID == daemonPID {
			out = append(out, p.PID)
		}
	}
	return out
}

func labHelperPIDs(procs []labProc) []int {
	var out []int
	for _, p := range procs {
		if strings.EqualFold(p.Name, "bypass-manager.exe") && strings.Contains(p.Cmd, " helper ") {
			out = append(out, p.PID)
		}
	}
	return out
}

func labBridgePIDs(procs []labProc, helperPIDs []int) []int {
	isHelper := map[int]bool{}
	for _, h := range helperPIDs {
		isHelper[h] = true
	}
	var out []int
	for _, p := range procs {
		if strings.EqualFold(p.Name, "sing-box.exe") && isHelper[p.PPID] {
			out = append(out, p.PID)
		}
	}
	return out
}

func labKillPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

func labHostIP(t *testing.T) string {
	t.Helper()
	c, err := (&net.Dialer{Timeout: 2 * time.Second}).Dial("udp", "192.0.2.1:9")
	if err != nil {
		t.Fatalf("host ip: %v", err)
	}
	defer c.Close()
	ip := c.LocalAddr().(*net.UDPAddr).IP.To4()
	if ip == nil {
		t.Fatal("host ip: no IPv4 default source")
	}
	return ip.String()
}

func labIsElevated(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)").Output()
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "True")
}

func labWriteNode(t *testing.T, dir, engine, hostIP string, vpnPort int, swap bool) {
	t.Helper()
	var outbound map[string]any
	if engine == "sing-box" {
		outbound = map[string]any{"type": "socks", "tag": "proxy", "server": hostIP, "server_port": vpnPort, "version": "5"}
	} else {
		outbound = map[string]any{"protocol": "socks", "tag": "proxy", "settings": map[string]any{"servers": []any{map[string]any{"address": hostIP, "port": vpnPort}}}}
	}
	routeA, routeB := "direct", "proxy"
	if swap {
		routeA, routeB = "proxy", "direct"
	}
	node := map[string]any{
		"engine":   engine,
		"outbound": outbound,
		"probe":    "http://" + labProbeTarget + "/probe",
		"policy": map[string]any{"rules": []any{
			map[string]any{"match": "ip", "value": labTargetA, "route": routeA, "priority": 10},
			map[string]any{"match": "ip", "value": labTargetB, "route": routeB, "priority": 10},
			// Цель hostIP (локальный direct-ответчик) получает то же правило,
			// что и B: routeB. Это позволяет наблюдать фактический direct-выход
			// движка и отсутствие fallback при закрытом VPN.
			map[string]any{"match": "ip", "value": hostIP, "route": routeB, "priority": 10},
			// §3 UDP: жёсткий запрет IPv4/IPv6 и IPv6-цель с правилом routeB.
			map[string]any{"match": "ip", "value": labTargetBlock, "route": "block", "priority": 10},
			map[string]any{"match": "ip", "value": labTargetV6B, "route": routeB, "priority": 10},
			map[string]any{"match": "ip", "value": labTargetV6Block, "route": "block", "priority": 10},
		}},
	}
	raw, err := json.Marshal(map[string]any{"lab": node})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

type labDaemon struct {
	cmd  *exec.Cmd
	done chan struct{}
	log  string
}

func labStartDaemon(t *testing.T, manager, components, dataDir string) *labDaemon {
	t.Helper()
	logPath := filepath.Join(os.TempDir(), fmt.Sprintf("bm-split-lab-%d.log", time.Now().UnixNano()))
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(manager, "serve", "-data-dir", dataDir, "-components", components)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("daemon start: %v", err)
	}
	d := &labDaemon{cmd: cmd, done: make(chan struct{}), log: logPath}
	labDaemonLogs.Store(dataDir, logPath)
	go func() {
		_ = cmd.Wait()
		_ = logFile.Close()
		close(d.done)
	}()
	t.Cleanup(func() { labCloseDaemon(d) })
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-d.done:
			raw, _ := os.ReadFile(logPath)
			t.Fatalf("daemon exited early:\n%s", raw)
		default:
		}
		if labCtlStatus(ctlPathForTests, dataDir) {
			return d
		}
		time.Sleep(150 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("daemon not ready; log %s:\n%s", logPath, raw)
	return d
}

// ctlPathForTests is assigned for the duration of TestWindowsSplitLab so
// labStartDaemon can poll status without threading the path through cleanup.
var ctlPathForTests string

// labDaemonLogs — dataDir → путь daemon-лога (labStartDaemon): нужен
// labStartDiagnostics, чтобы при отказе start показать хвост лога daemon
// (раньше он оставался в os.TempDir() и в CI-артефакт не попадал).
var labDaemonLogs sync.Map

func labCtlStatus(ctl, dataDir string) bool {
	out, err := exec.Command(ctl, "status", "-data-dir", dataDir, "-timeout", "2s").CombinedOutput()
	if err != nil {
		return false
	}
	var m map[string]any
	return json.Unmarshal(out, &m) == nil
}

func labCloseDaemon(d *labDaemon) {
	if d == nil || d.cmd == nil || d.cmd.Process == nil {
		return
	}
	select {
	case <-d.done:
		return
	default:
	}
	_ = d.cmd.Process.Kill()
	select {
	case <-d.done:
	case <-time.After(5 * time.Second):
	}
}

func labCtlTry(ctl string, args ...string) (map[string]any, string, error) {
	cmd := exec.Command(ctl, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, string(out), err
	}
	var m map[string]any
	if jerr := json.Unmarshal(out, &m); jerr != nil {
		return nil, string(out), jerr
	}
	return m, string(out), nil
}

func labStateRev(t *testing.T, ctl, dataDir string) int {
	t.Helper()
	st := ctlRun(t, ctl, "state", "-data-dir", dataDir)
	return intFromJSON(st["revision"])
}

func labConfigure(t *testing.T, ctl, dataDir string) int {
	t.Helper()
	return labConfigureCapture(t, ctl, dataDir, "tun_split")
}

// labConfigureCapture — конфигурация сеанса стенда с заданным режимом
// захвата (tun_split для split lab; tun_full — для §6-full сценария).
func labConfigureCapture(t *testing.T, ctl, dataDir, capture string) int {
	t.Helper()
	if capture == "" {
		capture = "tun_split"
	}
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	writeJSON(t, patchFile, map[string]any{
		// "mode" belongs to the UI profile. Set the engine default
		// independently. The explicit direct/VPN/block rules in nodes.json
		// still take precedence and are verified on both sides of the swap.
		"mode":         "all",
		"routing_mode": "all",
		"capture_mode": capture,
		"profiles": []any{
			map[string]any{"id": "default", "name": "Default"},
			map[string]any{"id": "swap", "name": "Swap"},
		},
		"catalog": map[string]any{
			"rev":   1,
			"nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}},
		},
	})
	setRes := ctlRun(t, ctl, "set", "-data-dir", dataDir, "-patch-file", patchFile, "-expected-rev", "0", "-operation-id", "split-set")
	rev := intFromJSON(setRes["config_rev"])
	if rev == 0 {
		rev = labStateRev(t, ctl, dataDir)
	}
	applyRes := ctlRun(t, ctl, "apply", "-data-dir", dataDir, "-profile-id", "default", "-expected-rev", strconv.Itoa(rev), "-operation-id", "split-apply")
	if r := intFromJSON(applyRes["config_rev"]); r != 0 {
		rev = r
	} else {
		rev = labStateRev(t, ctl, dataDir)
	}
	srcFile := filepath.Join(t.TempDir(), "catalog.json")
	writeJSON(t, srcFile, map[string]any{
		"rev": 2,
		"nodes": []any{map[string]any{
			"id": "node-a", "name": "Node A", "endpoint": "external:lab",
		}},
	})
	catOut := ctlRun(t, ctl, "catalog", "-data-dir", dataDir, "-source", srcFile, "-expected-rev", strconv.Itoa(rev), "-operation-id", "split-catalog")
	if jobID, _ := catOut["job_id"].(string); jobID != "" {
		waitJobState(t, ctl, dataDir, jobID)
	}
	rev = labStateRev(t, ctl, dataDir)
	selRes := ctlRun(t, ctl, "select", "-data-dir", dataDir, "-node-id", "node-a", "-expected-rev", strconv.Itoa(rev), "-catalog-rev", "2", "-operation-id", "split-select")
	if r := intFromJSON(selRes["config_rev"]); r != 0 {
		rev = r
	} else {
		rev = labStateRev(t, ctl, dataDir)
	}
	return rev
}

func labNextRev(res map[string]any, old int, t *testing.T, ctl, dir string) int {
	if r := intFromJSON(res["config_rev"]); r != 0 {
		return r
	}
	return labStateRev(t, ctl, dir)
}

// labTailLines — последние n строк файла (хвост daemon-лога для
// диагностики отказа); пустой результат, если файл недоступен/пуст.
func labTailLines(path string, n int) string {
	if path == "" || n <= 0 {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return strings.Join(lines, "\n")
}

// labStartDiagnostics — безопасная диагностика причины отказа start:
// status/state daemon (включая health.executor), результат операции
// operations.get (reason_code/reason/stage — безопасные поля) и хвост
// daemon-лога этого стенда (последние 50 строк; лог labStartDaemon пишет
// stdout/stderr daemon — событий observability и строк запуска исполнителя,
// без секретов: секреты в коды/лог не попадают).
func labStartDiagnostics(ctl, dataDir, op string) string {
	var parts []string
	add := func(prefix string, m map[string]any, keys ...string) {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				b, _ := json.Marshal(v)
				if len(b) > 700 {
					b = append(b[:700], "…"...)
				}
				parts = append(parts, fmt.Sprintf("%s.%s=%s", prefix, k, b))
			}
		}
	}
	if st, _, err := labCtlTry(ctl, "status", "-data-dir", dataDir, "-timeout", "2s"); err == nil {
		add("status", st, "connection", "session", "state", "health")
		if health, ok := st["health"].(map[string]any); ok {
			add("health", health, "executor", "session", "reason")
		}
	}
	if state, _, err := labCtlTry(ctl, "state", "-data-dir", dataDir); err == nil {
		add("state", state, "executor", "connection", "session", "status")
	}
	if op != "" {
		if rec, _, err := labCtlTry(ctl, "operation", "-data-dir", dataDir, "-operation-id", op); err == nil {
			add("operation", rec, "operation_id", "method", "status", "result")
			if result, ok := rec["result"].(map[string]any); ok {
				add("operation.result", result, "reason_code", "reason", "stage", "status", "generation")
			}
		}
	}
	if v, ok := labDaemonLogs.Load(dataDir); ok {
		if tail := labTailLines(v.(string), 50); tail != "" {
			parts = append(parts, fmt.Sprintf("daemon_log_tail(50)=\n%s", tail))
		} else {
			parts = append(parts, fmt.Sprintf("daemon_log_tail=%s (пуст/недоступен)", v.(string)))
		}
	}
	if len(parts) == 0 {
		return "нет данных (daemon не отвечает на status/state)"
	}
	return strings.Join(parts, "; ")
}

func labStartSession(t *testing.T, ctl, dataDir string, rev int, op string) (int, map[string]any) {
	t.Helper()
	res, raw, err := labCtlTry(ctl, "start", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", op)
	if err != nil {
		t.Fatalf("%s: bypass-ctl start: %v\n%s\nдиагностика daemon: %s", op, err, strings.TrimSpace(raw), labStartDiagnostics(ctl, dataDir, op))
	}
	if res["status"] != "running" {
		t.Fatalf("%s: start status=%v result=%v\nдиагностика daemon: %s", op, res["status"], res, labStartDiagnostics(ctl, dataDir, op))
	}
	return labNextRev(res, rev, t, ctl, dataDir), res
}

func labStopSession(t *testing.T, ctl, dataDir string, rev int, op string) int {
	t.Helper()
	res, raw, err := labCtlTry(ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", op, "-timeout", "45s")
	if err != nil {
		t.Fatalf("%s: stop: %v %s %s", op, err, raw, labStartDiagnostics(ctl, dataDir, op))
	}
	if res["status"] != "stopped" {
		t.Fatalf("%s: stop status=%v result=%v", op, res["status"], res)
	}
	return labNextRev(res, rev, t, ctl, dataDir)
}

func labExecutor(ctl, dataDir string) map[string]any {
	out, err := exec.Command(ctl, "status", "-data-dir", dataDir, "-timeout", "3s").Output()
	if err != nil {
		return nil
	}
	var st map[string]any
	if json.Unmarshal(out, &st) != nil {
		return nil
	}
	health, _ := st["health"].(map[string]any)
	ex, _ := health["executor"].(map[string]any)
	return ex
}

func labCheckSessionProcesses(t *testing.T, engine string, daemonPID int, label string) (helperPID, enginePID int) {
	t.Helper()
	var helpers, engines, bridges []int
	for deadline := time.Now().Add(6 * time.Second); ; {
		procs := labProcs(t)
		helpers = labHelperPIDs(procs)
		engines = labEnginePIDs(procs, daemonPID, engine)
		bridges = labBridgePIDs(procs, helpers)
		// CIM may be between process snapshots. Never tolerate duplicates.
		if len(helpers) > 1 || len(engines) > 1 || len(bridges) > 1 ||
			(len(helpers) == 1 && len(engines) == 1 && len(bridges) == 1) || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(helpers) != 1 {
		t.Fatalf("%s: expected one helper process, got %v", label, helpers)
	}
	if len(engines) != 1 {
		t.Fatalf("%s: expected one %s engine child of daemon %d, got %v", label, engine, daemonPID, engines)
	}
	if len(bridges) != 1 {
		t.Fatalf("%s: expected one sing-box bridge child of helper %v, got %v", label, helpers, bridges)
	}
	return helpers[0], engines[0]
}

func labCheckLoopbackRelay(t *testing.T, ex map[string]any, label string) {
	t.Helper()
	listen, _ := ex["listen"].(string)
	if listen == "" {
		t.Fatalf("%s: executor listen address is empty", label)
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("%s: policy entry %q is not a loopback relay", label, listen)
	}
	c, err := net.DialTimeout("tcp4", listen, 3*time.Second)
	if err != nil {
		t.Fatalf("%s: loopback relay %s unreachable: %v", label, listen, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		t.Fatalf("%s: relay write: %v", label, err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 5 {
		t.Fatalf("%s: relay did not answer SOCKS greeting: %v %v", label, reply, err)
	}
}

func TestWindowsSplitLab(t *testing.T) {
	if os.Getenv("BM_SPLIT_LAB") != "1" {
		t.Skip("requires disposable Windows host with admin rights: set BM_SPLIT_LAB=1")
	}
	base := os.Getenv("BM_COMPONENTS")
	if !filepath.IsAbs(base) {
		t.Fatal("BM_COMPONENTS must be an absolute path")
	}
	for _, name := range []string{"xray.exe", "sing-box.exe", "wintun.dll"} {
		if st, err := os.Stat(filepath.Join(base, name)); err != nil || !st.Mode().IsRegular() {
			t.Fatalf("BM_COMPONENTS missing %s", name)
		}
	}
	if !labIsElevated(t) {
		t.Fatal("BM_SPLIT_LAB requires an elevated disposable Windows host (UAC helper cannot be driven non-interactively)")
	}
	// The normal client runs without proxy variables.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	manager := buildManager(t)
	ctl := buildCtl(t)
	ctlPathForTests = ctl
	components := filepath.Dir(manager)
	for _, name := range []string{"xray.exe", "sing-box.exe", "wintun.dll"} {
		raw, err := os.ReadFile(filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(components, name), raw, 0755); err != nil {
			t.Fatal(err)
		}
	}
	hostIP := labHostIP(t)
	journalPath := os.Getenv("BM_SPLIT_LAB_JOURNAL")
	if journalPath == "" {
		journalPath = filepath.Join(t.TempDir(), "stand-journal.jsonl")
	}
	t.Logf("LAB hostIP=%s components=%s journal=%s", hostIP, components, journalPath)
	vpn := newLabVRExit(t, hostIP, journalPath)
	defer vpn.close()
	direct := newLabDirectExit(t, hostIP, journalPath)
	defer direct.close()

	baseSnap := labSnapshotNow(t)
	t.Logf("BASELINE adapters=%d routes=%d ipifs=%d dns=%d procs=%d", len(baseSnap.Adapter), len(baseSnap.Route), len(baseSnap.IPInterface), len(baseSnap.DNS), len(baseSnap.Procs))

	// --- Negative: helper protocol rejects foreign commands/fields/names ---
	labHelperProtocolNegatives(t, manager)
	// --- Negative: occupied adapter name is refused by the real helper ---
	labHelperNameConflict(t, manager)
	// --- Negative: missing component refuses before any capture ---
	labMissingComponent(t, manager, ctl, components, hostIP, vpn.port(), baseSnap)

	// --- Main scenarios per engine ---
	engineFailed := false
	for _, engine := range []string{"sing-box", "xray"} {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			// defer выполняется и при t.Fatal/Goexit подтеста: PASS пишем
			// только если все подтесты прошли (проверки не ослабляются).
			defer func() {
				if t.Failed() {
					engineFailed = true
				}
			}()
			labEngineScenario(t, manager, ctl, components, engine, hostIP, vpn, direct, baseSnap)
		})
	}

	vpn.close()
	labAssertBaseline(t, baseSnap, "after lab", 20*time.Second)
	raw, _ := os.ReadFile(journalPath)
	t.Logf("STAND JOURNAL %s:\n%s", journalPath, raw)
	if engineFailed || t.Failed() {
		t.Logf("FAIL Windows tun_split lab: есть упавшие подтесты/проверки, см. вывод выше")
		return
	}
	t.Logf("PASS Windows tun_split lab: sing-box+xray, A/B direct<->VPN swap, forced VPN/no fallback, helper/engine stop, profile change, 20 cycles each")
}

func labHelperProtocolNegatives(t *testing.T, manager string) {
	t.Helper()
	t.Log("NEGATIVE helper protocol: arbitrary command/config/name")
	frames := []string{
		`{"type":"exec","name":"whoami"}`,
		`{"type":"tun_create","name":"bypass-tun-pr0t","command":"calc.exe"}`,
		`{"type":"tun_create","name":"Tailscale Tunnel"}`,
		`{"type":"tun_create","name":"bypass-tun-pr0t","split":true,"port":1080,"exclude":["0.0.0.0/0"]}`,
		`{"type":"tun_create","name":"bypass-tun-pr0t","split":true,"port":1080,"target":"192.0.2.1"}`,
		`{"type":"tun_create","name":"bypass-tun-pr0t","full":true,"port":1080,"routes":["192.0.2.1/32"]}`,
		`{"type":"tun_remove","name":"bypass-tun-pr0t","port":1080}`,
		`{"type":"service_start","name":"bypass-manager","split":true}`,
	}
	cmd := exec.Command(manager, "helper")
	cmd.Stdin = strings.NewReader(strings.Join(frames, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper protocol process: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(frames) {
		t.Fatalf("helper replies=%d want=%d\n%s", len(lines), len(frames), out)
	}
	for i, line := range lines {
		var res map[string]any
		if err := json.Unmarshal([]byte(line), &res); err != nil {
			t.Fatalf("reply %d not JSON: %v\n%s", i, err, line)
		}
		if ok, _ := res["ok"].(bool); ok {
			t.Fatalf("helper accepted foreign frame %q: %v", frames[i], res)
		}
		if msg, _ := res["error"].(string); msg == "" {
			t.Fatalf("helper rejected frame %q without reason: %v", frames[i], res)
		}
	}
	if len(labTunInterfaces()) != 0 {
		t.Fatalf("helper created an adapter for a rejected frame: %v", labTunInterfaces())
	}
	t.Log("PASS helper rejected unknown type/field, foreign name, split+config, full+routes, remove+port, service+field")
}

func labHelperNameConflict(t *testing.T, manager string) {
	t.Helper()
	t.Log("NEGATIVE adapter name conflict: foreign adapter with the same name blocks split bridge")
	const name = "bypass-tun-c0de"
	frames := []string{
		`{"type":"tun_create","name":"` + name + `"}`,
		`{"type":"tun_create","name":"` + name + `","split":true,"port":18080}`,
		`{"type":"tun_remove","name":"` + name + `"}`,
	}
	cmd := exec.Command(manager, "helper")
	cmd.Stdin = strings.NewReader(strings.Join(frames, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper name conflict process: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		t.Fatalf("helper replies=%d want=3\n%s", len(lines), out)
	}
	var first, second, third map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[1]), &second)
	_ = json.Unmarshal([]byte(lines[2]), &third)
	if ok, _ := first["ok"].(bool); !ok {
		t.Fatalf("setup adapter not created: %v (wintun.dll next to exe? admin?)", first)
	}
	if ok, _ := second["ok"].(bool); ok {
		t.Fatalf("split bridge accepted an occupied adapter name: %v", second)
	}
	if msg, _ := second["error"].(string); !strings.Contains(strings.ToLower(msg), "exists") {
		t.Fatalf("name conflict error is not diagnostic: %v", second)
	}
	if ok, _ := third["ok"].(bool); !ok {
		t.Fatalf("cleanup tun_remove failed: %v", third)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		if ifs, err := net.Interfaces(); err == nil {
			for _, i := range ifs {
				if i.Name == name {
					found = true
				}
			}
		}
		if !found {
			t.Logf("PASS name conflict refused: %s", strings.TrimSpace(lines[1]))
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("setup adapter %s leaked after tun_remove", name)
}

func labMissingComponent(t *testing.T, manager, ctl, components, hostIP string, vpnPort int, base labSnapshot) {
	t.Helper()
	t.Log("NEGATIVE missing component: split capture without sing-box.exe refuses before any capture")
	missing := t.TempDir()
	raw, err := os.ReadFile(manager)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missing, "bypass-manager.exe"), raw, 0755); err != nil {
		t.Fatal(err)
	}
	// nodes.json asks for sing-box, but the components dir has no engine.
	labWriteNode(t, missing, "sing-box", hostIP, vpnPort, false)
	dataDir := t.TempDir()
	d := labStartDaemon(t, manager, missing, dataDir)
	rev := labConfigure(t, ctl, dataDir)
	_, rawOut, err := labCtlTry(ctl, "start", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", "missing-start")
	if err == nil {
		t.Fatalf("start without sing-box.exe unexpectedly succeeded:\n%s", rawOut)
	}
	t.Logf("PASS missing component refused: %s", strings.TrimSpace(rawOut))
	if names := labTunInterfaces(); len(names) != 0 {
		t.Fatalf("adapter created without component: %v", names)
	}
	labAssertBaseline(t, base, "after missing-component refusal", 10*time.Second)
	labCloseDaemon(d)
}

func labEngineScenario(t *testing.T, manager, ctl, components, engine, hostIP string, vpn *labVRExit, direct *labDirectExit, base labSnapshot) {
	t.Helper()
	// Start each engine with a fresh data dir and the original rules.
	labWriteNode(t, components, engine, hostIP, vpn.port(), false)
	dataDir := t.TempDir()
	d := labStartDaemon(t, manager, components, dataDir)
	rev := labConfigure(t, ctl, dataDir)
	opSeq := 0
	nextOp := func(prefix string) string {
		opSeq++
		return fmt.Sprintf("split-%s-%s-%d", engine, prefix, opSeq)
	}
	listen := ""
	start := func(label string) {
		t.Helper()
		var res map[string]any
		rev, res = labStartSession(t, ctl, dataDir, labStateRev(t, ctl, dataDir), nextOp("start-"+label))
		_ = res
		// Cross-check a single generation. A routing restart between
		// status and CIM enumeration invalidates BOTH observations.
		deadline := time.Now().Add(20 * time.Second)
		var before, after map[string]any
		for time.Now().Before(deadline) {
			before = labExecutor(ctl, dataDir)
			if before["tun"] != true || before["engine"] != engine || before["ready"] != true || before["path"] != "verified" || len(labTunInterfaces()) != 1 {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			helperPID, enginePID := labCheckSessionProcesses(t, engine, d.cmd.Process.Pid, label)
			after = labExecutor(ctl, dataDir)
			if after["ready"] != true || after["engine"] != engine || after["tun"] != true || before["generation"] != after["generation"] || before["listen"] != after["listen"] {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			labCheckLoopbackRelay(t, after, label)
			listen, _ = after["listen"].(string)
			t.Logf("%s: adapter=%s listen=%v helperPID=%d enginePID=%d generation=%v", label, labWaitTun(t, true, 5*time.Second), listen, helperPID, enginePID, after["generation"])
			return
		}
		t.Fatalf("%s: no stable verified session: %v -> %v %s", label, before, after, labStartDiagnostics(ctl, dataDir, ""))
	}
	stop := func(label string) {
		t.Helper()
		rev = labStopSession(t, ctl, dataDir, labStateRev(t, ctl, dataDir), nextOp("stop-"+label))
		labWaitTun(t, false, 15*time.Second)
		// The daemon process is not matched by the snapshot's process filter
		// (only engines and helper); helper/engines are gone after stop.
		labAssertBaseline(t, base, label, 15*time.Second)
	}
	// captureAlive — захват и процессы сеанса живы (не зависит от ответа
	// VPN-выхода): TUN с обоими адресами, один helper/engine/bridge и
	// исполнитель по-прежнему сообщает TUN. Без этого проверки «forced VPN»
	// могли бы пройти на уже упавшем сеансе.
	captureAlive := func(label string) {
		t.Helper()
		tunName := labWaitTun(t, true, 5*time.Second)
		ex := labExecutor(ctl, dataDir)
		procs := labProcs(t)
		helpers := labHelperPIDs(procs)
		engines := labEnginePIDs(procs, d.cmd.Process.Pid, engine)
		bridges := labBridgePIDs(procs, helpers)
		routeScript := fmt.Sprintf("$ErrorActionPreference='Stop'; Get-NetRoute -InterfaceAlias '%s' -PolicyStore ActiveStore -ErrorAction Stop | ForEach-Object { $_.DestinationPrefix }", tunName)
		var routes string
		var routeErr error
		deadline := time.Now().Add(8 * time.Second)
		for {
			out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", routeScript).CombinedOutput()
			routes = strings.TrimSpace(string(out))
			routeErr = err
			if err == nil {
				routeErr = checkSplitRoutes(routes)
			}
			if routeErr == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		state := fmt.Sprintf("tun=%s executor=%v engines=%v helpers=%v bridges=%v routes=%q", tunName, ex, engines, helpers, bridges, routes)
		if ex == nil || ex["tun"] != true || ex["engine"] != engine {
			t.Fatalf("%s: исполнитель не подтверждает TUN: %s", label, state)
		}
		if len(engines) != 1 || len(helpers) != 1 || len(bridges) != 1 {
			t.Fatalf("%s: процессы сеанса не в норме: %s", label, state)
		}
		if routeErr != nil {
			t.Fatalf("%s routing: %v: %s", label, routeErr, state)
		}
		// Network recovery can legitimately rotate the SOCKS listener.
		// Validate the current endpoint before every local-path assertion.
		if current, _ := ex["listen"].(string); current != listen {
			labCheckLoopbackRelay(t, ex, label)
			t.Logf("%s updated relay %s -> %s", label, listen, current)
			listen = current
		}
		t.Logf("PASS %s capture alive: %s", label, state)
	}

	// 1. Normal rules: A direct, B VPN. Local target hostIP mirrors B's rule
	// and is reachable only through the engine's direct outbound.
	start("original")
	// Allow initial interface/DNS notifications and their debounced rebuild
	// to settle before starting the numbered UDP series.
	time.Sleep(6 * time.Second)
	captureAlive(engine + " original")
	labWaitDirectA(t, vpn)
	labWaitVPNTarget(t, vpn, labTargetB, engine+" original")
	labWaitVPNLocal(t, vpn, direct, listen, engine+" original-L")
	labCheckUDPOriginal(t, engine, listen, vpn, direct)
	// 2. Forced VPN / no fallback: VPN exit down -> B fails, never direct;
	// direct responder must not be hit; A direct still works.
	vpn.down()
	captureAlive(engine + " vpn-down")
	labExpectNoVPN(t, vpn, "http://"+labTargetB+"/", engine+" forced-vpn")
	captureAlive(engine + " forced-vpn after HTTP")
	labExpectNoFallbackLocal(t, direct, listen, engine+" forced-vpn")
	labCheckUDPForcedDown(t, engine, listen, vpn, direct)
	labWaitDirectA(t, vpn)
	captureAlive(engine + " forced-vpn end")
	vpn.up(t)
	vpn.selfCheck(t, "203.0.113.99:80")
	captureAlive(engine + " after vpn.up")
	labWaitVPNTarget(t, vpn, labTargetB, engine+" vpn-restored")
	labWaitVPNLocal(t, vpn, direct, listen, engine+" vpn-restored-L")
	labCheckUDPRestored(t, engine, vpn)
	stop("original")

	// 3. Swap rules in nodes.json (no code change): A VPN, B direct.
	labWriteNode(t, components, engine, hostIP, vpn.port(), true)
	start("swapped")
	time.Sleep(6 * time.Second)
	captureAlive(engine + " swapped")
	// A now goes to the VPN exit and gets the stand marker.
	labWaitVPNTarget(t, vpn, labTargetA, engine+" swapped-A")
	// B is direct now: must not reach the VPN marker / journal.
	beforeB := vpn.countTarget(labTargetB + ":80")
	labExpectNoVPN(t, vpn, "http://"+labTargetB+"/", engine+" swapped-B-direct")
	if vpn.countTarget(labTargetB+":80") != beforeB {
		t.Fatalf("%s swapped: B still recorded at VPN exit", engine)
	}
	// Positive proof of the direct path: the local target with B's rule is
	// served by the direct responder (journal/counter) and NOT by VPN.
	beforeL := vpn.countTarget(direct.addr)
	labWaitDirectLocal(t, direct, listen, engine+" swapped-L")
	if vpn.countTarget(direct.addr) != beforeL {
		t.Fatalf("%s swapped: local direct target still recorded at VPN exit", engine)
	}
	t.Logf("PASS %s swapped: %s exit=vpn; %s and %s exit=direct (direct-responder journal confirms)", engine, labTargetA, labTargetB, direct.addr)
	labCheckUDPSwapped(t, engine, listen, vpn, direct)
	stop("swapped")

	// 4. Profile change through the normal contract, then back to original rules.
	// (Profiles change only active_profile; the swapped rules stay from nodes.json.)
	applyRes := ctlRun(t, ctl, "apply", "-data-dir", dataDir, "-profile-id", "swap", "-expected-rev", strconv.Itoa(labStateRev(t, ctl, dataDir)), "-operation-id", nextOp("profile-swap"))
	rev = labNextRev(applyRes, rev, t, ctl, dataDir)
	start("profile-swap")
	labWaitVPNTarget(t, vpn, labTargetA, engine+" profile-swap-A")
	labWaitDirectLocal(t, direct, listen, engine+" profile-swap-L")
	stop("profile-swap")
	applyBack := ctlRun(t, ctl, "apply", "-data-dir", dataDir, "-profile-id", "default", "-expected-rev", strconv.Itoa(labStateRev(t, ctl, dataDir)), "-operation-id", nextOp("profile-default"))
	rev = labNextRev(applyBack, rev, t, ctl, dataDir)
	labWriteNode(t, components, engine, hostIP, vpn.port(), false)

	// 5. Engine stop: TUN bridge released, host state restored, session can restart.
	start("kill-engine")
	procs := labProcs(t)
	engines := labEnginePIDs(procs, d.cmd.Process.Pid, engine)
	if len(engines) != 1 {
		t.Fatalf("kill-engine: engine pids=%v", engines)
	}
	if err := labKillPID(engines[0]); err != nil {
		t.Fatalf("kill engine %d: %v", engines[0], err)
	}
	labWaitTun(t, false, 25*time.Second)
	labAssertBaseline(t, base, engine+" after engine stop", 20*time.Second)
	res := ctlRun(t, ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(labStateRev(t, ctl, dataDir)), "-operation-id", nextOp("stop-kill-engine"))
	if res["status"] != "stopped" {
		t.Fatalf("stop after engine kill: %v", res)
	}
	rev = labNextRev(res, rev, t, ctl, dataDir)
	t.Logf("PASS %s engine stop released bridge and restored host state", engine)

	// 6. 20 start/stop cycles: routes, DNS, interfaces and processes match baseline each time.
	for i := 1; i <= 20; i++ {
		start(fmt.Sprintf("cycle-%02d", i))
		if i == 1 || i == 20 {
			labWaitDirectA(t, vpn)
			labWaitVPNTarget(t, vpn, labTargetB, fmt.Sprintf("%s cycle %d", engine, i))
			labWaitVPNLocal(t, vpn, direct, listen, fmt.Sprintf("%s cycle %d L", engine, i))
			labCheckUDPCycle(t, engine, fmt.Sprintf("c%02d", i), listen, vpn, direct)
		}
		stop(fmt.Sprintf("cycle-%02d", i))
	}
	t.Logf("PASS %s 20 start/stop cycles: host snapshot (adapters/routes/ipinterfaces/DNS/processes) matches baseline after every cycle", engine)

	// 7. Helper stop last: TUN bridge and engine must be released. ReleaseAll
	// reports the dead helper channel as a cleanup error, so stop may return an
	// error; the observable postcondition is host baseline + non-running executor.
	start("kill-helper")
	procs = labProcs(t)
	helpers := labHelperPIDs(procs)
	if len(helpers) != 1 {
		t.Fatalf("kill-helper: helpers=%v", helpers)
	}
	if err := labKillPID(helpers[0]); err != nil {
		t.Fatalf("kill helper %d: %v", helpers[0], err)
	}
	labWaitTun(t, false, 25*time.Second)
	labAssertBaseline(t, base, engine+" after helper stop", 20*time.Second)
	if ex := labExecutor(ctl, dataDir); ex != nil {
		if running, _ := ex["running"].(bool); running {
			t.Fatalf("executor still running after helper stop: %v", ex)
		}
		if path, _ := ex["path"].(string); path == "verified" {
			t.Fatalf("executor path still verified after helper stop: %v", ex)
		}
	}
	if _, rawStop, stopErr := labCtlTry(ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(labStateRev(t, ctl, dataDir)), "-operation-id", nextOp("stop-kill-helper")); stopErr != nil {
		t.Logf("%s stop after helper kill reported cleanup error (dead helper channel): %s", engine, strings.TrimSpace(rawStop))
	}
	t.Logf("PASS %s helper stop released bridge and restored host state", engine)

	labCloseDaemon(d)
	labAssertBaseline(t, base, engine+" after daemon", 15*time.Second)
}
