package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestCheckDomainSelfSigned — самоподписанный сертификат (httptest) —
// tls_local, ok=false.
func TestCheckDomainSelfSigned(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	ok, detail := CheckDomain(context.Background(), addr, "", false, 3*time.Second)
	if ok {
		t.Errorf("self-signed: ok=%v, хотим false", ok)
	}
	if detail != "tls_local" {
		t.Errorf("detail = %q, хотим tls_local", detail)
	}
}

// TestCheckDomainRefused — отказ соединения: ok=false, detail непустой.
func TestCheckDomainRefused(t *testing.T) {
	ok, detail := CheckDomain(context.Background(), "127.0.0.1:1", "", false, 2*time.Second)
	if ok {
		t.Error("отказ: ok=true")
	}
	if detail == "" {
		t.Error("отказ: detail пуст")
	}
}

func TestDomainMissingProxyNeverUsesDirect(t *testing.T) {
	for _, addr := range []string{"", "localhost", ":80"} {
		if ok, detail := CheckDomain(context.Background(), "example.invalid", addr, true, time.Second); ok || detail != "invalid_proxy" {
			t.Fatal(addr, ok, detail)
		}
	}
}
