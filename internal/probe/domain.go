package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"

	"strings"
	"time"
)

// CheckDomain — HTTPS GET https://<domain>/ напрямую (viaProxy=false)
// или через прокси (viaProxy=true, proxyAddr). Свой Transport: env-прокси
// игнорируются. Невалидный прокси не должен приводить к прямой пробе.
func CheckDomain(ctx context.Context, domain string, proxyAddr string, viaProxy bool, timeout time.Duration) (ok bool, detail string) {
	return CheckDomainWithHostPolicy(ctx, domain, proxyAddr, viaProxy, timeout, nil)
}

func CheckDomainWithHostPolicy(ctx context.Context, domain string, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(host string, viaProxy bool) bool) (ok bool, detail string) {
	return CheckDomainWithPolicy(ctx, domain, proxyAddr, viaProxy, timeout, allowHost, nil)
}

// CheckDomainWithPolicy is CheckDomain with hostname and resolved-address
// authorization for direct audit probes.
func CheckDomainWithPolicy(ctx context.Context, domain string, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(host string, viaProxy bool) bool, allowAddr func(host, addr string, viaProxy bool) bool) (ok bool, detail string) {
	if allowHost != nil && !allowHost(domain, viaProxy) {
		return false, "хост запрещён политикой"
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	if viaProxy {
		host, port, err := net.SplitHostPort(proxyAddr)
		if err != nil || host == "" || port == "" {
			return false, "invalid_proxy"
		}
		// Source-specific engine rule isolates VPN checks from current direct rules.
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}, Timeout: timeout}
			conn, err := dialer.DialContext(ctx, "tcp4", proxyAddr)
			if err != nil {
				return nil, err
			}
			_ = conn.SetDeadline(time.Now().Add(timeout))
			if err = socks5Connect(conn, addr); err != nil {
				conn.Close()
				return nil, err
			}
			_ = conn.SetDeadline(time.Time{})
			return conn, nil
		}
	} else if allowHost != nil || allowAddr != nil {
		transport.DialContext = policyDirectDialer(allowHost, allowAddr)
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("probe: слишком много перенаправлений")
		}
		if allowHost != nil {
			if !allowHost(req.URL.Hostname(), viaProxy) {
				return fmt.Errorf("probe: перенаправление на запрещённый хост")
			}
			return nil
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[len(via)-1].URL.Host) {
			return fmt.Errorf("probe: перенаправление на другой хост запрещено")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/", nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) && len(verify.UnverifiedCertificates) > 0 && localCert(verify.UnverifiedCertificates[0]) {
			return false, "tls_local"
		}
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
	if resp.StatusCode < 500 && resp.StatusCode != http.StatusUnavailableForLegalReasons && resp.StatusCode != http.StatusProxyAuthRequired {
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
