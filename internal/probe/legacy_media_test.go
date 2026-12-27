package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPOL87LegacyYouTubeMediaAllowsDifferentHostWithoutHostPolicy(t *testing.T) {
	var mediaRequests atomic.Int64
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaRequests.Add(1)
		_, _ = w.Write(make([]byte, 65536))
	}))
	defer media.Close()
	mediaURL := strings.Replace(media.URL, "127.0.0.1", "localhost", 1) + "/media"
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"` + mediaURL + `"}]}}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://localhost:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })

	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "ok" {
		t.Fatalf("legacy CheckYouTube rejected real-shape media host: %+v", res)
	}
	if mediaRequests.Load() != 1 {
		t.Fatalf("legacy media request count = %d, want 1", mediaRequests.Load())
	}
}

func TestPOL84AddressAllowedCallbackControlsPinnedDial(t *testing.T) {
	oldLookup := probeLookupIPAddr
	oldDial := probeDirectDial
	t.Cleanup(func() {
		probeLookupIPAddr = oldLookup
		probeDirectDial = oldDial
	})
	probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	var dials atomic.Int64
	probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		c1, c2 := net.Pipe()
		c2.Close()
		return c1, nil
	}
	allowHost := func(host string, via bool) bool { return true }
	deny := policyDirectDialer(allowHost, func(host, addr string, via bool) bool { return false })
	if conn, err := deny(context.Background(), "tcp", "example.com:443"); err == nil || conn != nil || dials.Load() != 0 {
		t.Fatalf("address-denied dial reached network: conn=%v err=%v dials=%d", conn, err, dials.Load())
	}
	allow := policyDirectDialer(allowHost, func(host, addr string, via bool) bool { return addr == "93.184.216.34" })
	conn, err := allow(context.Background(), "tcp", "example.com:443")
	if err != nil || conn == nil {
		t.Fatalf("allowed address dial failed: conn=%v err=%v", conn, err)
	}
	conn.Close()
	if dials.Load() != 1 {
		t.Fatalf("pinned dial count=%d want 1", dials.Load())
	}
}
