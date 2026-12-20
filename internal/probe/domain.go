package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CheckDomain — HTTPS GET https://<domain>/ напрямую (viaProxy=false)
// или через прокси (viaProxy=true, proxyAddr). Свой Transport: env-прокси
// игнорируются (как в HTTPClient). TLS-верификация отключена только чтобы
// отличить локальный сертификат от сетевой ошибки: издатель==субъект или
// CN с «local»/«mitm» — tls_local; ошибка хендшейка — tls:<err>;
// таймаут/отказ — ok=false; HTTP-статус получен — ok=true.
func CheckDomain(ctx context.Context, domain string, proxyAddr string, viaProxy bool, timeout time.Duration) (ok bool, detail string) {
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	if viaProxy && proxyAddr != "" {
		if u, err := url.Parse("http://" + proxyAddr); err == nil {
			transport.Proxy = http.ProxyURL(u)
		}
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/", nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "handshake") {
			return false, "tls:" + err.Error()
		}
		var tlsErr *tls.RecordHeaderError
		if errors.As(err, &tlsErr) {
			return false, "tls:" + err.Error()
		}
		return false, err.Error()
	}
	defer resp.Body.Close()
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 && localCert(resp.TLS.PeerCertificates[0]) {
		return false, "tls_local"
	}
	if resp.StatusCode < 600 {
		return true, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

// localCert — локальный/самоподписанный издатель: issuer==subject или CN
// с «local»/«mitm».
func localCert(leaf *x509.Certificate) bool {
	if leaf.Issuer.String() == leaf.Subject.String() {
		return true
	}
	cn := strings.ToLower(leaf.Subject.CommonName)
	return strings.Contains(cn, "local") || strings.Contains(cn, "mitm")
}
