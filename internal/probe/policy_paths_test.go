package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunDeepSeekDirectForbiddenSkipsDirectDial(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	oldURL := deepSeekURL
	deepSeekURL = srv.URL
	t.Cleanup(func() { deepSeekURL = oldURL })

	cfg := Config{
		DirectAllowed: map[string]bool{"deepseek": false},
		ProxyAllowed:  map[string]bool{"deepseek": true},
	}
	out := Run(context.Background(), cfg, []string{"deepseek"})
	if requests.Load() != 0 {
		t.Fatalf("deepseek dialed directly despite policy: %d requests", requests.Load())
	}
	if len(out) != 1 || out[0].ID != "deepseek" {
		t.Fatalf("unexpected result: %+v", out)
	}
}

func TestRunYouTubeDirectForbiddenWithProxyChosen(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	oldURL := youtubeWatchURL
	youtubeWatchURL = srv.URL
	t.Cleanup(func() { youtubeWatchURL = oldURL })

	cfg := Config{
		YouTubeViaProxy: true,
		ProxyAddr:       "",
		DirectAllowed:   map[string]bool{"youtube": false},
		ProxyAllowed:    map[string]bool{"youtube": true},
	}
	out := Run(context.Background(), cfg, []string{"youtube"})
	if requests.Load() != 0 {
		t.Fatalf("youtube dialed directly when proxy path was required: %d requests", requests.Load())
	}
	if len(out) != 1 || out[0].Path != "none" {
		t.Fatalf("expected skipped path result, got %+v", out)
	}
	_ = time.Second
}

func TestRunVPNProxyForbiddenSkipsWithoutDial(t *testing.T) {
	var accepts atomic.Int64
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			c.Close()
		}
	}()
	cfg := Config{
		ProxyAddr:     ln.Addr().String(),
		DirectAllowed: map[string]bool{"vpn": true},
		ProxyAllowed:  map[string]bool{"vpn": false},
	}
	out := Run(context.Background(), cfg, []string{"vpn"})
	if len(out) != 1 || out[0].Path != "none" || out[0].State != "warn" {
		t.Fatalf("vpn probe not skipped: %+v", out)
	}
	time.Sleep(20 * time.Millisecond)
	if accepts.Load() != 0 {
		t.Fatalf("vpn probe dialed forbidden proxy: %d", accepts.Load())
	}
}

func TestCheckYouTubeProtectedMediaHostNotContacted(t *testing.T) {
	var mediaRequests atomic.Int64
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaRequests.Add(1)
		w.Write(make([]byte, 65536))
	}))
	defer media.Close()
	mediaURL := strings.Replace(media.URL, "127.0.0.1", "localhost", 1) + "/media"
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"` + mediaURL + `"}]}}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://localhost:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })

	cfg := Config{
		DirectAllowed: map[string]bool{"youtube": true},
		ProxyAllowed:  map[string]bool{"youtube": false},
		HostAllowed: func(host string, viaProxy bool) bool {
			return host != "localhost"
		},
	}
	out := Run(context.Background(), cfg, []string{"youtube"})
	if len(out) != 1 || out[0].State != "bad" {
		t.Fatalf("protected media host not rejected: %+v", out)
	}
	if mediaRequests.Load() != 0 {
		t.Fatalf("direct request to protected media host: %d", mediaRequests.Load())
	}
}

func TestCheckYouTubeRejectsCrossHostRedirect(t *testing.T) {
	var targetRequests atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests.Add(1)
		w.Write([]byte("ok"))
	}))
	defer target.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/protected", http.StatusFound)
	}))
	defer page.Close()
	oldURL := youtubeWatchURL
	youtubeWatchURL = page.URL
	t.Cleanup(func() { youtubeWatchURL = oldURL })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "bad" {
		t.Fatalf("cross-host redirect not rejected: %+v", res)
	}
	if targetRequests.Load() != 0 {
		t.Fatalf("redirect target contacted directly: %d", targetRequests.Load())
	}
}

func TestCheckYouTubeMediaHostAuthorizationAllowsAndBlocks(t *testing.T) {
	var mediaRequests atomic.Int64
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaRequests.Add(1)
		w.Write(make([]byte, 65536))
	}))
	defer media.Close()
	mediaURL := strings.Replace(media.URL, "127.0.0.1", "localhost", 1) + "/media"
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"` + mediaURL + `"}]}}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://localhost:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })

	allowed := Config{
		DirectAllowed: map[string]bool{"youtube": true},
		HostAllowed: func(host string, viaProxy bool) bool {
			return host == "127.0.0.1" || host == "localhost"
		},
	}
	out := Run(context.Background(), allowed, []string{"youtube"})
	if len(out) != 1 || out[0].State != "ok" || mediaRequests.Load() != 1 {
		t.Fatalf("allowed media host failed: out=%+v requests=%d", out, mediaRequests.Load())
	}
	mediaRequests.Store(0)
	blocked := Config{
		DirectAllowed: map[string]bool{"youtube": true},
		HostAllowed: func(host string, viaProxy bool) bool {
			return host != "localhost"
		},
	}
	out = Run(context.Background(), blocked, []string{"youtube"})
	if len(out) != 1 || out[0].State != "bad" || mediaRequests.Load() != 0 {
		t.Fatalf("blocked media host contacted: out=%+v requests=%d", out, mediaRequests.Load())
	}
}

func TestCheckVPNReauthorizesHostBeforeEveryAttempt(t *testing.T) {
	oldURL := vpnCheckURL
	vpnCheckURL = "http://127.0.0.1:1/__down?bytes=262144"
	t.Cleanup(func() { vpnCheckURL = oldURL })

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepts atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			c.Close()
		}
	}()
	var checks atomic.Int64
	allow := func(host string, viaProxy bool) bool {
		if host != "127.0.0.1" || !viaProxy {
			return false
		}
		return checks.Add(1) == 1
	}
	res := CheckVPNWithHostPolicy(context.Background(), ln.Addr().String(), 2*time.Second, allow)
	if res.State != "bad" {
		t.Fatalf("state=%q detail=%q want bad", res.State, res.Detail)
	}
	if checks.Load() != 2 {
		t.Fatalf("host policy checks=%d want 2 (before each attempt)", checks.Load())
	}
	if accepts.Load() != 1 {
		t.Fatalf("SOCKS attempts=%d want 1; second attempt was not reauthorized", accepts.Load())
	}
	// Run must route through the same reauthorization path.
	checks.Store(0)
	var runAccepts atomic.Int64
	ln2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	go func() {
		for {
			c, err := ln2.Accept()
			if err != nil {
				return
			}
			runAccepts.Add(1)
			c.Close()
		}
	}()
	var runChecks atomic.Int64
	out := Run(context.Background(), Config{
		ProxyAddr: ln2.Addr().String(),
		HostAllowed: func(host string, viaProxy bool) bool {
			return host == "127.0.0.1" && viaProxy && runChecks.Add(1) == 1
		},
	}, []string{"vpn"})
	if len(out) != 1 || out[0].State != "bad" {
		t.Fatalf("Run result=%+v want one bad result", out)
	}
	if runChecks.Load() != 2 || runAccepts.Load() != 1 {
		t.Fatalf("Run checks=%d accepts=%d want 2/1", runChecks.Load(), runAccepts.Load())
	}
}
