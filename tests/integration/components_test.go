//go:build integration && components

package integration

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Run only on a disposable Windows machine when BM_LIVE_TUN=1.
// The test destination is TEST-NET-1. Xray maps it to the local HTTP server.
func TestExternalComponents(t *testing.T) {
	manager := buildManager(t)
	ctl := buildCtl(t)
	base := os.Getenv("BM_COMPONENTS")
	if !filepath.IsAbs(base) {
		t.Fatal("BM_COMPONENTS must be an absolute path")
	}
	components := filepath.Dir(manager)
	for _, engine := range []string{"xray", "sing-box"} {
		file := engine
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		data, err := os.ReadFile(filepath.Join(base, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(components, file), data, 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Geo-данные (geoip.dat/geosite.dat) нужны правилам geoip:/geosite:
	// в рабочем каталоге движка. Копируются, если присутствуют в BM_COMPONENTS.
	for _, geo := range []string{"geoip.dat", "geosite.dat"} {
		data, err := os.ReadFile(filepath.Join(base, geo))
		if err != nil {
			continue // нет в комплекте — движок стартует без geo-правил
		}
		if err := os.WriteFile(filepath.Join(components, geo), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) { exerciseExternal(t, manager, ctl, components, engine, false, false) })
		t.Run(engine+"-managed", func(t *testing.T) { exerciseExternal(t, manager, ctl, components, engine, false, true) })
	}
	if os.Getenv("BM_LIVE_TUN") == "1" {
		t.Run("WindowsTUN", func(t *testing.T) {
			if runtime.GOOS != "windows" {
				t.Fatal("Windows only")
			}
			exerciseExternal(t, manager, ctl, components, "xray", true, false)
		})
	}
}

func exerciseExternal(t *testing.T, manager, ctl, components, engine string, tun, managed bool) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/probe" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "component-round-trip")
	}))
	defer srv.Close()
	probe := srv.URL + "/probe"
	outbound := map[string]any{"type": "direct"}
	if !tun && !managed {
		outbound = gameTestOutbound(t, engine, srv.Listener.Addr().String())
	} else if engine == "xray" && managed {
		outbound = map[string]any{"protocol": "freedom", "settings": map[string]any{}}
	} else if engine == "xray" {
		outbound = map[string]any{"protocol": "freedom", "settings": map[string]any{"redirect": srv.Listener.Addr().String()}}
		probe = "http://192.0.2.1:18080/probe"
	}
	node := map[string]any{"engine": engine, "outbound": outbound, "probe": probe, "tun": tun}
	if tun {
		node["routes"] = []string{"192.0.2.2"}
	}
	source := components
	if managed {
		components = t.TempDir() // No legacy engine here.
		node["policy"] = map[string]any{"rules": []any{map[string]any{"match": "exact", "value": "blocked.invalid", "priority": 10, "route": "block"}}}
	}
	writeJSON(t, filepath.Join(components, "nodes.json"), map[string]any{"lab": node})
	dir := t.TempDir()
	args := []string{"serve", "-data-dir", dir, "-components", components}
	if managed {
		args = append(args, "-managed-engines")
	}
	daemon := exec.Command(manager, args...)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	waitDaemonReady(t, ctl, dir)
	if managed {
		kit := t.TempDir()
		file := engine
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		raw, err := os.ReadFile(filepath.Join(source, file))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(kit, file), raw, 0700); err != nil {
			t.Fatal(err)
		}
		sign := testkit.ModulePublisher(t, dir)
		for i, version := range []string{"1.0.0", "1.0.1"} {
			m := mod.Manifest{Schema: 1, ID: engine, Version: version, Kind: mod.KindService, OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1}, ModuleAPI: 1, Entry: file, Provides: []string{engine + ".feat"}, Files: []mod.FileEntry{{Path: file, Size: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}}}
			writeJSON(t, filepath.Join(kit, "manifest.json"), m)
			sign(kit, version)
			installed := ctlRun(t, ctl, "modules", "apply", "-data-dir", dir, engine, kit, fmt.Sprintf("apply-%d", i))
			if installed["version"] != version {
				t.Fatal(installed)
			}
			if i == 1 {
				restored := ctlRun(t, ctl, "modules", "rollback", "-data-dir", dir, engine, installed["transaction_id"].(string), "rollback-live")
				if restored["version"] != "1.0.0" {
					t.Fatal(restored)
				}
			}
		}
	}
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	patch := map[string]any{
		"mode":     "all",
		"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
		"catalog": map[string]any{
			"rev":   1,
			"nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}},
		},
	}
	gamePort := 0
	if !tun {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		gamePort = ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		// The game profile must be evaluated independently of full-tunnel mode.
		patch["mode"] = "blocked"
		patch["routing_active"] = "games"
		if managed {
			patch["reachability"] = map[string]any{"mode": "profiles", "active_checks": "off"}
		}
		path := "vpn"
		if managed {
			path = "auto"
		}
		patch["routing_profiles"] = map[string]any{"games": map[string]any{"rules": []any{
			map[string]any{"path": path, "game_port": gamePort},
			map[string]any{"path": "direct", "process": "sample-game.exe"},
			map[string]any{"path": "block", "domains": []string{"denied.invalid"}},
		}}}
	}
	writeJSON(t, patchFile, patch)
	ctlRun(t, ctl, "set", "-data-dir", dir, "-patch-file", patchFile, "-expected-rev", "0", "-operation-id", "qr07-set")
	ctlRun(t, ctl, "apply", "-data-dir", dir, "-profile-id", "default", "-expected-rev", "1", "-operation-id", "qr07-apply")

	srcFile := filepath.Join(t.TempDir(), "catalog.json")
	writeJSON(t, srcFile, map[string]any{
		"rev": 2,
		"nodes": []any{map[string]any{
			"id": "node-a", "name": "Node A", "endpoint": "external:lab",
		}},
	})
	catOut := ctlRun(t, ctl, "catalog", "-data-dir", dir, "-source", srcFile, "-expected-rev", "2", "-operation-id", "qr07-cat")
	jobID, _ := catOut["job_id"].(string)
	waitJobState(t, ctl, dir, jobID)
	rev := 3
	ctlRun(t, ctl, "select", "-data-dir", dir, "-node-id", "node-a", "-expected-rev", fmt.Sprint(rev), "-catalog-rev", "2", "-operation-id", "qr07-select")

	start := ctlRun(t, ctl, "start", "-data-dir", dir, "-expected-rev", "4", "-operation-id", "live-start")
	if start["status"] != "running" {
		t.Fatal(start)
	}
	health := ctlRun(t, ctl, "status", "-data-dir", dir)["health"].(map[string]any)
	ex := health["executor"].(map[string]any)
	if ex["engine"] != engine || ex["tun"] != tun || ex["path"] != "verified" {
		t.Fatal(ex)
	}
	if managed {
		info := ctlRun(t, ctl, "modules", "get", "-data-dir", dir, engine)
		if info["process_status"] != "running" || info["version"] != "1.0.0" {
			t.Fatal(info)
		}
		if err := exec.Command(ctl, "modules", "disable", "-data-dir", dir, engine).Run(); err == nil {
			t.Fatal("disabled live engine")
		}
	}
	listen := ex["listen"].(string)
	tr := &http.Transport{DisableKeepAlives: true}
	if !tun {
		tr.Proxy = http.ProxyURL(&url.URL{Scheme: "socks5", Host: listen})
	} else {
		if !tunnelPresent(t) {
			t.Fatal("missing TUN")
		}
	}
	client := http.Client{Transport: tr, Timeout: 5 * time.Second}
	targets := []string{probe}
	if tun {
		targets = append(targets, "http://192.0.2.2:18080/probe")
	}
	for _, target := range targets {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(raw) != "component-round-trip" {
			t.Fatal("unexpected response", err)
		}
		t.Logf("HTTP payload verified: %s tun=%v target=%s", engine, tun, target)
	}
	if gamePort != 0 {
		gameProxy := &url.URL{Scheme: "socks5", Host: fmt.Sprintf("127.0.0.1:%d", gamePort)}
		gameClient := http.Client{Transport: &http.Transport{DisableKeepAlives: true, Proxy: http.ProxyURL(gameProxy)}, Timeout: 5 * time.Second}
		// Only the dedicated SOCKS upstream maps TEST-NET to the HTTP fixture.
		gameTarget := "http://192.0.2.1:18080/probe"
		if managed {
			gameTarget = srv.URL + "/probe"
		}
		response, err := gameClient.Get(gameTarget)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || string(payload) != "component-round-trip" {
			t.Fatal("game route", err)
		}
		if managed {
			verifyGameUDP(t, gameProxy.Host)
			status := ctlRun(t, ctl, "reachability", "status", "-data-dir", dir)
			if status["effective_mode"] != "profiles" || intFromJSON(status["cache_size"]) < 2 {
				t.Fatal("relay not used", status)
			}
		}
		t.Log("Dedicated game SOCKS payload verified")
	}
	stop := ctlRun(t, ctl, "stop", "-data-dir", dir, "-expected-rev", fmt.Sprint(intFromJSON(start["config_rev"])), "-operation-id", "live-stop")
	if stop["status"] != "stopped" {
		t.Fatal(stop)
	}
	if conn, err := net.DialTimeout("tcp", listen, time.Second); err == nil {
		conn.Close()
		t.Fatal("SOCKS still listening")
	}
	if tun && tunnelPresent(t) {
		t.Fatal("TUN still present")
	}
	if managed {
		ctlRun(t, ctl, "modules", "disable", "-data-dir", dir, engine)
		info := ctlRun(t, ctl, "modules", "get", "-data-dir", dir, engine)
		if info["status"] != "disabled" || info["process_status"] != "idle" {
			t.Fatal(info)
		}
	}
	t.Log("stopped, listener and owned TUN absent")
	if tun {
		again := ctlRun(t, ctl, "start", "-data-dir", dir, "-expected-rev", fmt.Sprint(intFromJSON(stop["config_rev"])), "-operation-id", "live-restart")
		if again["status"] != "running" || !tunnelPresent(t) {
			t.Fatal("TUN restart failed", again)
		}
		result := ctlRun(t, ctl, "panic", "-data-dir", dir, "-operation-id", "live-panic", "-timeout", "45s")
		if result["panic_disabled"] != true || tunnelPresent(t) {
			t.Fatal("incomplete panic cleanup", result)
		}
		t.Log("PASS restarted TUN and panic cleanup")
	}
}
func tunnelPresent(t *testing.T) bool {
	ifs, e := net.Interfaces()
	if e != nil {
		t.Fatal(e)
	}
	for _, i := range ifs {
		if strings.HasPrefix(i.Name, "bypass-tun-") {
			return true
		}
	}
	return false
}

// Cross the actual engine twice, with a SOCKS5 ASSOCIATE on each side of the relay.
func verifyGameUDP(t *testing.T, addr string) {
	t.Helper()
	local := netip.MustParseAddr("127.0.0.1")
	target, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	until := time.Now().Add(6 * time.Second)
	c.SetDeadline(until)
	target.SetDeadline(until)
	if _, err = c.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	var reply [2]byte
	if _, err = io.ReadFull(c, reply[:]); err != nil || reply != [2]byte{5, 0} {
		t.Fatal("UDP greeting", reply, err)
	}
	if _, err = c.Write(flowproxy.WriteRequestBytes(3, netip.AddrPortFrom(netip.IPv4Unspecified(), 0))); err != nil {
		t.Fatal(err)
	}
	rep, bound, err := flowproxy.ReadResponse(c)
	if err != nil || rep != 0 || bound.Port() == 0 {
		t.Fatal("UDP associate", rep, bound, err)
	}
	sock, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, bound.Port())))
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	sock.SetDeadline(until)
	packet := binary.BigEndian.AppendUint16([]byte{0, 0, 0, 1, 127, 0, 0, 1}, uint16(target.LocalAddr().(*net.UDPAddr).Port))
	var peer netip.AddrPort
	for i := 0; i < 2; i++ {
		payload := fmt.Sprintf("game-%d", i)
		if _, err = sock.Write(append(packet, payload...)); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 512)
		n, from, err := target.ReadFromUDPAddrPort(b)
		if err != nil || string(b[:n]) != payload {
			t.Fatal("game UDP forward", err)
		}
		if i > 0 && peer != from {
			t.Fatal("UDP source changed within association")
		}
		peer = from
		if _, err = target.WriteToUDPAddrPort([]byte("ack-"+payload), from); err != nil {
			t.Fatal(err)
		}
		n, err = sock.Read(b)
		if err != nil || n < 10 || string(b[10:n]) != "ack-"+payload {
			t.Fatal("game UDP response", n, err)
		}
	}
	t.Log("Game UDP round trips verified with stable source")
}

// A direct-only outbound is intentionally blocked for a VPN-only game rule.
// Serve just the local probe and its TEST-NET alias, never arbitrary targets.
func gameTestOutbound(t *testing.T, engine, destination string) map[string]any {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveGameProbe(c, destination)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	if engine == "xray" {
		return map[string]any{"protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": port}}}}
	}
	return map[string]any{"type": "socks", "server": "127.0.0.1", "server_port": port, "version": "5"}
}

func serveGameProbe(c net.Conn, destination string) {
	defer c.Close()
	deadline := time.Now().Add(10 * time.Second)
	c.SetDeadline(deadline)
	if method, err := flowproxy.ReadGreeting(c, false); err != nil || method != 0 {
		return
	}
	req, err := flowproxy.ReadRequest(c)
	if err != nil || req.CMD != 1 || req.Domain != "" || (req.Addr.String() != destination && req.Addr.String() != "192.0.2.1:18080") {
		return
	}
	upstream, err := net.DialTimeout("tcp4", destination, time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	upstream.SetDeadline(deadline)
	if flowproxy.WriteResponse(c, 0, upstream.LocalAddr().(*net.TCPAddr).AddrPort()) != nil {
		return
	}
	go func() { io.Copy(upstream, c); upstream.Close() }()
	io.Copy(c, upstream)
}

func TestGameProbeUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	cfg := gameTestOutbound(t, "sing-box", srv.Listener.Addr().String())
	proxyURL := &url.URL{Scheme: "socks5", Host: fmt.Sprintf("127.0.0.1:%d", cfg["server_port"])}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}, Timeout: 3 * time.Second}
	for _, target := range []string{srv.URL, "http://192.0.2.1:18080"} {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatal(resp.Status)
		}
	}
	if resp, err := client.Get("http://192.0.2.2:18080"); err == nil {
		resp.Body.Close()
		t.Fatal("unexpected forwarding outside the fixture")
	}
}
