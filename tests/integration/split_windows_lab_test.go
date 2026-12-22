//go:build windows && integration && components

package integration

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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

// labWaitTun waits for no adapter (present=false) or exactly one adapter of
// this session with both documented split addresses.
func labWaitTun(t *testing.T, present bool, timeout time.Duration) string {
	t.Helper()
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
			if ok, _ := regexp.MatchString(`^bypass-tun-[0-9a-f]{4}$`, name); ok {
				if i, err := net.InterfaceByName(name); err == nil {
					var v4, v6 bool
					if addrs, err := i.Addrs(); err == nil {
						for _, a := range addrs {
							ip, _, _ := net.ParseCIDR(a.String())
							if ip != nil && ip.String() == "198.18.0.1" {
								v4 = true
							}
							if ip != nil && ip.String() == "fdfe:dcba:9876::1" {
								v6 = true
							}
						}
					}
					if v4 && v6 {
						return name
					}
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("TUN adapter present=%v not confirmed; observed=%v", present, saw)
		}
		time.Sleep(200 * time.Millisecond)
	}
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
}

func newLabVRExit(t *testing.T, hostIP, journal string) *labVRExit {
	t.Helper()
	x := &labVRExit{hostIP: hostIP, journal: journal}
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
	line, _ := json.Marshal(map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "kind": kind, "exit": exit, "target": target})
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
	defer x.mu.Unlock()
	if x.socksLn != nil {
		_ = x.socksLn.Close()
		x.socksLn = nil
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
	x.socksLn = ln
	go x.accept(ln)
}

func (x *labVRExit) close() {
	x.mu.Lock()
	x.closed = true
	if x.socksLn != nil {
		_ = x.socksLn.Close()
		x.socksLn = nil
	}
	x.mu.Unlock()
	if x.httpSrv != nil {
		_ = x.httpSrv.Close()
	}
}

// handle is a minimal SOCKS5 CONNECT exit: it records the requested target
// and forwards the stream to the stand's "VPN exit" HTTP responder.
func (x *labVRExit) handle(c net.Conn) {
	defer c.Close()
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
	if _, err := io.ReadFull(c, req[:]); err != nil || req[0] != 5 || req[1] != 1 {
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
	d := &labDirectExit{addr: ln.Addr().String(), journal: journal, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		d.record(r.Host)
		w.Header().Set("X-BM-Lab-Exit", "direct")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "BM-LAB-DIRECT")
	})
	d.srv = &http.Server{Handler: mux}
	go func() { _ = d.srv.Serve(ln) }()
	return d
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
	client := labHTTPClient(10 * time.Second)
	before := journal.countTarget(target + ":80")
	for i := 0; i < 4; i++ {
		code, hdr, body, err := labGet(client, "http://"+target+"/")
		if err == nil && code == http.StatusOK && hdr.Get("X-BM-Lab-Exit") == "vpn" && strings.Contains(body, "BM-LAB-VPN") {
			if journal.countTarget(target+":80") <= before {
				time.Sleep(300 * time.Millisecond)
			}
			if journal.countTarget(target+":80") <= before {
				t.Fatalf("%s: VPN response seen but stand journal has no exit record for %s", label, target)
			}
			t.Logf("PASS %s: %s exit=vpn journal entries=%d", label, target, journal.countTarget(target+":80"))
			return
		}
		time.Sleep(700 * time.Millisecond)
	}
	t.Fatalf("%s: %s did not exit through VPN", label, target)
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
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	writeJSON(t, patchFile, map[string]any{
		"mode":         "all",
		"capture_mode": "tun_split",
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

func labStartSession(t *testing.T, ctl, dataDir string, rev int, op string) (int, map[string]any) {
	t.Helper()
	res := ctlRun(t, ctl, "start", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", op)
	if res["status"] != "running" {
		t.Fatalf("%s: start status=%v result=%v", op, res["status"], res)
	}
	return labNextRev(res, rev, t, ctl, dataDir), res
}

func labStopSession(t *testing.T, ctl, dataDir string, rev int, op string) int {
	t.Helper()
	res := ctlRun(t, ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", op)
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
	procs := labProcs(t)
	helpers := labHelperPIDs(procs)
	engines := labEnginePIDs(procs, daemonPID, engine)
	bridges := labBridgePIDs(procs, helpers)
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
	for _, engine := range []string{"sing-box", "xray"} {
		t.Run(engine, func(t *testing.T) {
			labEngineScenario(t, manager, ctl, components, engine, hostIP, vpn, direct, baseSnap)
		})
	}

	vpn.close()
	labAssertBaseline(t, baseSnap, "after lab", 20*time.Second)
	raw, _ := os.ReadFile(journalPath)
	t.Logf("STAND JOURNAL %s:\n%s", journalPath, raw)
	t.Logf("PASS Windows tun_split lab: sing-box+xray, A/B direct<->VPN swap, forced VPN/no fallback, helper/engine stop, profile change, 20 cycles each")
}

func labHelperProtocolNegatives(t *testing.T, manager string) {
	t.Helper()
	t.Log("NEGATIVE helper protocol: arbitrary command/config/name")
	frames := []string{
		`{"type":"exec","name":"whoami"}`,
		`{"type":"tun_create","name":"bypass-tun-proto","command":"calc.exe"}`,
		`{"type":"tun_create","name":"Tailscale Tunnel"}`,
		`{"type":"tun_create","name":"bypass-tun-proto","split":true,"port":1080,"exclude":["0.0.0.0/0"]}`,
		`{"type":"tun_create","name":"bypass-tun-proto","split":true,"port":1080,"target":"192.0.2.1"}`,
		`{"type":"tun_create","name":"bypass-tun-proto","full":true,"port":1080,"routes":["192.0.2.1/32"]}`,
		`{"type":"tun_remove","name":"bypass-tun-proto","port":1080}`,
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
	const name = "bypass-tun-conflict"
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
		rev, res = labStartSession(t, ctl, dataDir, rev, nextOp("start-"+label))
		_ = res
		labWaitTun(t, true, 15*time.Second)
		ex := labExecutor(ctl, dataDir)
		if ex == nil || ex["tun"] != true || ex["engine"] != engine {
			t.Fatalf("%s: executor not confirmed: %v", label, ex)
		}
		listen, _ = ex["listen"].(string)
		labCheckLoopbackRelay(t, ex, label)
		helperPID, enginePID := labCheckSessionProcesses(t, engine, d.cmd.Process.Pid, label)
		t.Logf("%s: adapter=%s listen=%v helperPID=%d enginePID=%d", label, labWaitTun(t, true, 5*time.Second), listen, helperPID, enginePID)
	}
	stop := func(label string) {
		t.Helper()
		rev = labStopSession(t, ctl, dataDir, rev, nextOp("stop-"+label))
		labWaitTun(t, false, 15*time.Second)
		// The daemon process is not matched by the snapshot's process filter
		// (only engines and helper); helper/engines are gone after stop.
		labAssertBaseline(t, base, label, 15*time.Second)
	}

	// 1. Normal rules: A direct, B VPN. Local target hostIP mirrors B's rule
	// and is reachable only through the engine's direct outbound.
	start("original")
	labWaitDirectA(t, vpn)
	labWaitVPNTarget(t, vpn, labTargetB, engine+" original")
	labWaitVPNLocal(t, vpn, direct, listen, engine+" original-L")
	// 2. Forced VPN / no fallback: VPN exit down -> B fails, never direct;
	// direct responder must not be hit; A direct still works.
	vpn.down()
	labExpectNoVPN(t, vpn, "http://"+labTargetB+"/", engine+" forced-vpn")
	labExpectNoFallbackLocal(t, direct, listen, engine+" forced-vpn")
	labWaitDirectA(t, vpn)
	vpn.up(t)
	labWaitVPNTarget(t, vpn, labTargetB, engine+" vpn-restored")
	labWaitVPNLocal(t, vpn, direct, listen, engine+" vpn-restored-L")
	stop("original")

	// 3. Swap rules in nodes.json (no code change): A VPN, B direct.
	labWriteNode(t, components, engine, hostIP, vpn.port(), true)
	start("swapped")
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
	stop("swapped")

	// 4. Profile change through the normal contract, then back to original rules.
	// (Profiles change only active_profile; the swapped rules stay from nodes.json.)
	applyRes := ctlRun(t, ctl, "apply", "-data-dir", dataDir, "-profile-id", "swap", "-expected-rev", strconv.Itoa(rev), "-operation-id", nextOp("profile-swap"))
	rev = labNextRev(applyRes, rev, t, ctl, dataDir)
	start("profile-swap")
	labWaitVPNTarget(t, vpn, labTargetA, engine+" profile-swap-A")
	labWaitDirectLocal(t, direct, listen, engine+" profile-swap-L")
	stop("profile-swap")
	applyBack := ctlRun(t, ctl, "apply", "-data-dir", dataDir, "-profile-id", "default", "-expected-rev", strconv.Itoa(rev), "-operation-id", nextOp("profile-default"))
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
	res := ctlRun(t, ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", nextOp("stop-kill-engine"))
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
	if _, rawStop, stopErr := labCtlTry(ctl, "stop", "-data-dir", dataDir, "-expected-rev", strconv.Itoa(rev), "-operation-id", nextOp("stop-kill-helper")); stopErr != nil {
		t.Logf("%s stop after helper kill reported cleanup error (dead helper channel): %s", engine, strings.TrimSpace(rawStop))
	}
	t.Logf("PASS %s helper stop released bridge and restored host state", engine)

	labCloseDaemon(d)
	labAssertBaseline(t, base, engine+" after daemon", 15*time.Second)
}
