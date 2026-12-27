package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPOL76PolicyDirectDialAuthorizesAndPinsAddress(t *testing.T) {
	oldLookup := probeLookupIPAddr
	oldDial := probeDirectDial
	t.Cleanup(func() {
		probeLookupIPAddr = oldLookup
		probeDirectDial = oldDial
	})
	ctx := context.Background()
	isIP := func(host string) bool {
		_, err := netip.ParseAddr(host)
		return err == nil
	}
	for _, tc := range []struct {
		name string
		addr netip.Addr
	}{
		{"blocked_ipv4", netip.MustParseAddr("192.0.2.10")},
		{"blocked_mapped_ipv4", netip.MustParseAddr("::ffff:192.0.2.10")},
		{"blocked_ipv6", netip.MustParseAddr("2001:db8::10")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return []netip.Addr{tc.addr}, nil
			}
			var mu sync.Mutex
			var dials []string
			probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				mu.Lock()
				dials = append(dials, addr)
				mu.Unlock()
				c1, c2 := net.Pipe()
				c2.Close()
				return c1, nil
			}
			dial := policyDirectDialer(func(host string, viaProxy bool) bool {
				return !isIP(host)
			}, nil)
			conn, err := dial(ctx, "tcp", "private.example:443")
			if err == nil || conn != nil {
				t.Fatalf("protected address dialed: conn=%v err=%v", conn, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(dials) != 0 {
				t.Fatalf("direct dial reached protected address: %v", dials)
			}
		})
	}

	t.Run("allowed_control_pins_approved_address", func(t *testing.T) {
		probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		var mu sync.Mutex
		var dials []string
		probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dials = append(dials, addr)
			mu.Unlock()
			c1, c2 := net.Pipe()
			c2.Close()
			return c1, nil
		}
		dial := policyDirectDialer(func(host string, viaProxy bool) bool { return true }, nil)
		conn, err := dial(ctx, "tcp", "private.example:443")
		if err != nil || conn == nil {
			t.Fatalf("allowed control failed: conn=%v err=%v", conn, err)
		}
		conn.Close()
		mu.Lock()
		defer mu.Unlock()
		if len(dials) != 1 || dials[0] != "93.184.216.34:443" {
			t.Fatalf("approved address not pinned: dials=%v", dials)
		}
	})
}

func TestPOL76DirectHealthAndAuditClientsBlockResolvedAddress(t *testing.T) {
	oldLookup := probeLookupIPAddr
	oldDial := probeDirectDial
	t.Cleanup(func() {
		probeLookupIPAddr = oldLookup
		probeDirectDial = oldDial
	})
	for _, tc := range []struct {
		name string
		addr netip.Addr
	}{
		{"ipv4", netip.MustParseAddr("192.0.2.10")},
		{"mapped", netip.MustParseAddr("::ffff:192.0.2.10")},
		{"ipv6", netip.MustParseAddr("2001:db8::10")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()
			parsed, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			target := "http://private.example:" + parsed.Port() + "/probe"
			oldDeepSeek := deepSeekURL
			deepSeekURL = target
			t.Cleanup(func() { deepSeekURL = oldDeepSeek })
			probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return []netip.Addr{tc.addr}, nil
			}
			var dials atomic.Int64
			probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}
			allow := func(host string, viaProxy bool) bool {
				if _, err := netip.ParseAddr(host); err == nil {
					return false
				}
				return host == "private.example"
			}
			res := checkDeepSeekPaths(context.Background(), "", true, true, 2*time.Second, allow)
			if res.State != "bad" {
				t.Fatalf("blocked deepseek probe result: %+v", res)
			}
			if hits.Load() != 0 || dials.Load() != 0 {
				t.Fatalf("blocked direct probe contacted address: hits=%d dials=%d", hits.Load(), dials.Load())
			}
			// The same policy dialer is used by audit/domain checks.
			ok, _ := CheckDomainWithHostPolicy(context.Background(), "private.example", "", false, 2*time.Second, allow)
			if ok || hits.Load() != 0 || dials.Load() != 0 {
				t.Fatalf("blocked audit probe contacted address: ok=%v hits=%d dials=%d", ok, hits.Load(), dials.Load())
			}
		})
	}

	t.Run("allowed_control_one_pinned_request", func(t *testing.T) {
		var hits atomic.Int64
		var gotHost string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			mu.Lock()
			gotHost = r.Host
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		parsed, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		target := "http://private.example:" + parsed.Port() + "/probe"
		probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		var muDial sync.Mutex
		var dials []string
		probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			muDial.Lock()
			dials = append(dials, addr)
			muDial.Unlock()
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		allow := func(host string, viaProxy bool) bool {
			return host == "private.example" || host == "127.0.0.1"
		}
		client := httpClientWithPolicy("", 2*time.Second, false, allow)
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if hits.Load() != 1 {
			t.Fatalf("allowed request hits=%d want 1", hits.Load())
		}
		muDial.Lock()
		defer muDial.Unlock()
		if len(dials) != 1 || dials[0] != "127.0.0.1:"+parsed.Port() {
			t.Fatalf("allowed request not pinned: dials=%v", dials)
		}
		mu.Lock()
		if gotHost != "private.example:"+parsed.Port() {
			t.Fatalf("original hostname not preserved: Host=%q", gotHost)
		}
		mu.Unlock()
	})
}
