package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPOL103TelegramProbePathMatchesTransportRegression11(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	oldURL := telegramURL
	telegramURL = srv.URL
	t.Cleanup(func() { telegramURL = oldURL })

	t.Run("direct-only-with-proxy-configured", func(t *testing.T) {
		socks := newFakeSocks5(t)
		cfg := Config{
			ProxyAddr:        socks.addr,
			TelegramViaProxy: true,
			DirectAllowed:    map[string]bool{"telegram": true},
			ProxyAllowed:     map[string]bool{"telegram": false},
		}
		out := Run(context.Background(), cfg, []string{"telegram"})
		if len(out) != 1 || out[0].State != "ok" || out[0].Path != "direct" {
			t.Fatalf("direct-only telegram result=%+v", out)
		}
	})

	t.Run("proxy-only", func(t *testing.T) {
		socks := newFakeSocks5(t)
		cfg := Config{
			ProxyAddr:        socks.addr,
			TelegramViaProxy: true,
			DirectAllowed:    map[string]bool{"telegram": false},
			ProxyAllowed:     map[string]bool{"telegram": true},
		}
		out := Run(context.Background(), cfg, []string{"telegram"})
		if len(out) != 1 || out[0].State != "ok" || out[0].Path != "proxy" {
			t.Fatalf("proxy-only telegram result=%+v", out)
		}
	})

	t.Run("direct-error-path", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		telegramURL = deadURL
		cfg := Config{
			TelegramViaProxy: false,
			DirectAllowed:    map[string]bool{"telegram": true},
			ProxyAllowed:     map[string]bool{"telegram": false},
		}
		out := Run(context.Background(), cfg, []string{"telegram"})
		if len(out) != 1 || out[0].State != "bad" || out[0].Path != "direct" {
			t.Fatalf("direct-error telegram result=%+v", out)
		}
		telegramURL = srv.URL
		_ = time.Second
	})
}
