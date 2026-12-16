//go:build integration && components

package integration

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) { exerciseExternal(t, manager, ctl, components, engine, false) })
	}
	if os.Getenv("BM_LIVE_TUN") == "1" {
		t.Run("WindowsTUN", func(t *testing.T) {
			if runtime.GOOS != "windows" {
				t.Fatal("Windows only")
			}
			exerciseExternal(t, manager, ctl, components, "xray", true)
		})
	}
}

func exerciseExternal(t *testing.T, manager, ctl, components, engine string, tun bool) {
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
	if engine == "xray" {
		outbound = map[string]any{"protocol": "freedom", "settings": map[string]any{"redirect": srv.Listener.Addr().String()}}
		probe = "http://192.0.2.1:18080/probe"
	}
	node := map[string]any{"engine": engine, "outbound": outbound, "probe": probe, "tun": tun}
	if tun {
		node["routes"] = []string{"192.0.2.2"}
	}
	writeJSON(t, filepath.Join(components, "nodes.json"), map[string]any{"lab": node})
	dir := t.TempDir()
	daemon := exec.Command(manager, "serve", "-data-dir", dir, "-components", components)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	waitDaemonReady(t, ctl, dir)
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	writeJSON(t, patchFile, map[string]any{
		"mode":     "all",
		"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
		"catalog": map[string]any{
			"rev":   1,
			"nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}},
		},
	})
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
