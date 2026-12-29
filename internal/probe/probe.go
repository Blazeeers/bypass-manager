// Package probe — health-пробы (P0.5): проверка VPN и потоковых сервисов.
// Пакет ОС-независимый: только stdlib (сеть — через инъектируемый адрес
// прокси; env-прокси игнорируется намеренно).
package probe

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Result — результат одной пробы. State: "ok" | "warn" | "bad".
type Result struct {
	ID     string
	Path   string
	State  string
	Detail string
	MS     int
	AtMS   int64
}

// Config — окружение проб: адрес локального SOCKS5-прокси и эффективные
// флаги маршрутизации потоковых сервисов.
type Config struct {
	ProxyAddr        string
	YouTubeViaProxy  bool
	DiscordViaProxy  bool
	TelegramViaProxy bool
	// DirectAllowed/ProxyAllowed are optional per-probe policy permissions;
	// absence means allowed (backward compatible). When false, the probe must
	// not dial that path.
	DirectAllowed map[string]bool
	ProxyAllowed  map[string]bool
	// HostAllowed authorizes follow-up hosts (redirects/media) for the chosen
	// path when the probe can enforce routing policy.
	HostAllowed func(host string, viaProxy bool) bool
	// AddressAllowed authorizes a resolved numeric address in the context of
	// its original hostname for direct dialing. When nil, HostAllowed is
	// applied to the numeric address itself.
	AddressAllowed func(host, addr string, viaProxy bool) bool
}

// vpnCheckURL — цель проверки данных VPN (256 КиБ, speed.cloudflare.com;
// см. config.VerifyHost). Переменная — тесты подменяют на офлайн-стенд.
var vpnCheckURL = "https://speed.cloudflare.com/__down?bytes=262144"

// vpnMinBytes — минимальный объём прочитанных байт для «ok» (128 КиБ).
const vpnMinBytes = 131072

// Socks5Dialer — диалер SOCKS5 (RFC 1928): CONNECT, ATYP ipv4/domain,
// без авторизации. Пустой proxyAddr — прямой диал (не вызывается так).
func Socks5Dialer(proxyAddr string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, proxyAddr)
		if err != nil {
			return nil, err
		}
		if err := socks5Connect(conn, addr); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
}

// socks5Connect — рукопожатие и CONNECT через уже открытый conn.
func socks5Connect(conn net.Conn, addr string) error {
	// Приветствие: версия 5, один метод — «без авторизации» (0x00).
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	hello := make([]byte, 2)
	if _, err := io.ReadFull(conn, hello); err != nil {
		return err
	}
	if hello[0] != 0x05 || hello[1] != 0x00 {
		return fmt.Errorf("socks5: рукопожатие: вер=%#x метод=%#x", hello[0], hello[1])
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("socks5: порт %q", portStr)
	}
	req := []byte{0x05, 0x01, 0x00} // VER, CONNECT, RSV
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		req = append(req, 0x01)
		req = append(req, ip.To4()...)
	} else {
		if len(host) == 0 || len(host) > 255 {
			return fmt.Errorf("socks5: домен %q", host)
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	if _, err := conn.Write(req); err != nil {
		return err
	}
	head := make([]byte, 4) // VER, REP, RSV, ATYP
	if _, err := io.ReadFull(conn, head); err != nil {
		return err
	}
	if head[0] != 0x05 || head[1] != 0x00 {
		return fmt.Errorf("socks5: CONNECT отказ: REP=%#x", head[1])
	}
	tail := make([]byte, 6) // BND.ADDR (4 или 16) + BND.PORT (2) — не важны
	switch head[3] {
	case 0x01:
		if _, err := io.ReadFull(conn, tail[:6]); err != nil {
			return err
		}
	case 0x03:
		n := make([]byte, 1)
		if _, err := io.ReadFull(conn, n); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, make([]byte, int(n[0])+6)); err != nil {
			return err
		}
	case 0x04:
		if _, err := io.ReadFull(conn, make([]byte, 18)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("socks5: ATYP=%#x", head[3])
	}
	return nil
}

var probeLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

var probeDirectDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func resolveProbeAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if len(h) >= 2 && h[0] == '[' && h[len(h)-1] == ']' {
		h = h[1 : len(h)-1]
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return []netip.Addr{addr.Unmap()}, nil
	}
	ips, err := probeLookupIPAddr(ctx, h)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, addr := range ips {
		if addr.IsValid() {
			out = append(out, addr.Unmap())
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("probe: нет адресов для %s", host)
	}
	return out, nil
}

// policyDirectDialer authorizes the resolved numeric address before a direct
// dial and pins the approved address; TLS keeps the original hostname.
func policyDirectDialer(allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		addrs, err := resolveProbeAddrs(ctx, host)
		if err != nil {
			return nil, err
		}
		var approved netip.Addr
		for _, ip := range addrs {
			ip = ip.Unmap()
			if !ip.IsValid() {
				continue
			}
			allowed := false
			if allowAddr != nil {
				allowed = allowAddr(host, ip.String(), false)
			} else if allowHost != nil {
				allowed = allowHost(ip.String(), false)
			}
			if !allowed {
				continue
			}
			if !approved.IsValid() || ip.Is4() && !approved.Is4() {
				approved = ip
			}
		}
		if !approved.IsValid() {
			return nil, fmt.Errorf("probe: прямой адрес %s запрещён политикой", host)
		}
		return probeDirectDial(ctx, network, net.JoinHostPort(approved.String(), port))
	}
}

// HTTPClient — клиент без env-прокси: Proxy=nil, DialContext — SOCKS5
// (proxyAddr != "") или прямой диал. Timeout applies ко всему запросу.
func HTTPClient(proxyAddr string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy:                 nil, // env-прокси игнорируется намеренно
		DialContext:           probeDirectDial,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	if proxyAddr != "" {
		transport.DialContext = Socks5Dialer(proxyAddr)
	}
	client := &http.Client{Timeout: timeout, Transport: transport}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("probe: слишком много перенаправлений")
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[len(via)-1].URL.Host) {
			return fmt.Errorf("probe: перенаправление на другой хост запрещено")
		}
		return nil
	}
	return client
}

func httpClientWithPolicy(proxyAddr string, timeout time.Duration, viaProxy bool, allowHost func(string, bool) bool, allowAddr ...func(string, string, bool) bool) *http.Client {
	var addrAuth func(string, string, bool) bool
	if len(allowAddr) > 0 {
		addrAuth = allowAddr[0]
	}
	client := HTTPClient(proxyAddr, timeout)
	if !viaProxy && (allowHost != nil || addrAuth != nil) {
		if tr, ok := client.Transport.(*http.Transport); ok {
			tr.DialContext = policyDirectDialer(allowHost, addrAuth)
		}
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
	return client
}

// HTTPClientWithPolicy creates a policy-aware probe client. Direct dials
// authorize and pin resolved addresses via allowHost/allowAddr.
func HTTPClientWithPolicy(proxyAddr string, timeout time.Duration, viaProxy bool, allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) *http.Client {
	return httpClientWithPolicy(proxyAddr, timeout, viaProxy, allowHost, allowAddr)
}

func urlHostname(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	}
	return ""
}

func hostOnly(raw string) string {
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return strings.ToLower(strings.TrimSuffix(host, "."))
	}
	return strings.ToLower(strings.TrimSuffix(raw, "."))
}

func sameHostname(a, b string) bool {
	return hostOnly(a) != "" && strings.EqualFold(hostOnly(a), hostOnly(b))
}

// CheckVPN — проверка данных VPN: GET через SOCKS5, прочитать ≥ 131072
// байт, две попытки. Пустой ProxyAddr — «bad» (VPN не работает).
func CheckVPN(ctx context.Context, proxyAddr string, timeout time.Duration) Result {
	return checkVPNWithPolicy(ctx, proxyAddr, timeout, nil)
}

// CheckVPNWithHostPolicy reauthorizes the VPN check hostname before every
// attempt so health retries respect live policy changes.
func CheckVPNWithHostPolicy(ctx context.Context, proxyAddr string, timeout time.Duration, allowHost func(string, bool) bool) Result {
	return checkVPNWithPolicy(ctx, proxyAddr, timeout, allowHost)
}

func checkVPNWithPolicy(ctx context.Context, proxyAddr string, timeout time.Duration, allowHost func(string, bool) bool) Result {
	start := time.Now()
	at := start.UnixMilli()
	if proxyAddr == "" {
		return Result{ID: "vpn", Path: "direct", State: "bad", Detail: "VPN не работает: прокси не задан", MS: msSince(start), AtMS: at}
	}
	host := urlHostname(vpnCheckURL)
	allowed := func() bool {
		return allowHost == nil || allowHost(host, true)
	}
	client := HTTPClient(proxyAddr, timeout)
	detail := ""
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Result{ID: "vpn", Path: "vpn", State: "bad", Detail: ctx.Err().Error(), MS: msSince(start), AtMS: at}
			case <-time.After(500 * time.Millisecond):
			}
		}
		if !allowed() {
			return Result{ID: "vpn", Path: "proxy", State: "bad", Detail: "хост проверки запрещён политикой", MS: msSince(start), AtMS: at}
		}
		n, err := readVPNBytes(ctx, client)
		detail = fmt.Sprintf("прочитано %d из %d байт", n, vpnMinBytes)
		if err != nil {
			switch {
			case os.IsTimeout(err):
				detail = "таймаут проверки VPN"
			case strings.HasPrefix(err.Error(), "HTTP "):
				detail = err.Error()
			case err == io.EOF || err == io.ErrUnexpectedEOF:
				detail += ": поток прерван"
			default:
				detail += ": ошибка соединения через прокси"
			}
		}
		if err == nil && n >= vpnMinBytes {
			return Result{ID: "vpn", Path: "vpn", State: "ok", Detail: fmt.Sprintf("прочитано %d байт", n), MS: msSince(start), AtMS: at}
		}
	}
	return Result{ID: "vpn", Path: "vpn", State: "bad", Detail: detail, MS: msSince(start), AtMS: at}
}

// readVPNBytes — GET vpnCheckURL и чтение ≥ vpnMinBytes байт тела.
func readVPNBytes(ctx context.Context, client *http.Client) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, vpnCheckURL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	buf := make([]byte, vpnMinBytes)
	n, err := io.ReadFull(resp.Body, buf)
	if err != nil && n < vpnMinBytes {
		return n, err
	}
	return n, nil
}

func probeAllowed(m map[string]bool, id string) bool {
	if m == nil {
		return true
	}
	if v, ok := m[id]; ok {
		return v
	}
	return true
}

func skippedPath(item, detail string) Result {
	return Result{ID: item, Path: "none", State: "warn", Detail: detail, AtMS: time.Now().UnixMilli()}
}

func chooseProbePath(item string, desiredProxy bool, proxyAddr string, cfg Config) (viaProxy bool, skip bool) {
	directOK := probeAllowed(cfg.DirectAllowed, item)
	proxyOK := probeAllowed(cfg.ProxyAllowed, item)
	if desiredProxy {
		if proxyOK && proxyAddr != "" {
			return true, false
		}
		if directOK {
			return false, false
		}
		return false, true
	}
	if directOK {
		return false, false
	}
	if proxyOK && proxyAddr != "" {
		return true, false
	}
	return false, true
}

// Run — прогон проб по списку идентификаторов; общий дедлайн цикла — 60 с,
// у каждой пробы свой таймаут. Неизвестная проба — «warn» (не ok, не ложная
// проверка).
func Run(ctx context.Context, cfg Config, items []string) []Result {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out := make([]Result, 0, len(items))
	for _, item := range items {
		switch item {
		case "vpn":
			if !probeAllowed(cfg.ProxyAllowed, item) {
				out = append(out, skippedPath(item, "прокси-путь запрещён политикой"))
				continue
			}
			out = append(out, CheckVPNWithHostPolicy(ctx, cfg.ProxyAddr, 10*time.Second, cfg.HostAllowed))
		case "youtube":
			via, skip := chooseProbePath(item, cfg.YouTubeViaProxy, cfg.ProxyAddr, cfg)
			if skip {
				out = append(out, skippedPath(item, "путь пробы запрещён политикой"))
				continue
			}
			out = append(out, checkYouTubePaths(ctx, cfg.ProxyAddr, via, 10*time.Second, cfg.HostAllowed, cfg.AddressAllowed))
		case "discord":
			via, skip := chooseProbePath(item, cfg.DiscordViaProxy, cfg.ProxyAddr, cfg)
			if skip {
				out = append(out, skippedPath(item, "путь пробы запрещён политикой"))
				continue
			}
			out = append(out, checkDiscordPaths(ctx, cfg.ProxyAddr, via, 10*time.Second, cfg.HostAllowed, cfg.AddressAllowed))
		case "deepseek":
			directOK := probeAllowed(cfg.DirectAllowed, item)
			proxyOK := probeAllowed(cfg.ProxyAllowed, item)
			if !directOK && (cfg.ProxyAddr == "" || !proxyOK) {
				out = append(out, skippedPath(item, "прямой путь запрещён политикой"))
				continue
			}
			out = append(out, checkDeepSeekPaths(ctx, cfg.ProxyAddr, directOK, proxyOK, 7*time.Second, cfg.HostAllowed, cfg.AddressAllowed))
		case "telegram":
			via, skip := chooseProbePath(item, cfg.TelegramViaProxy, cfg.ProxyAddr, cfg)
			if skip {
				out = append(out, skippedPath(item, "путь пробы запрещён политикой"))
				continue
			}
			out = append(out, checkTelegramPath(ctx, cfg.ProxyAddr, via, 7*time.Second, cfg.HostAllowed, cfg.AddressAllowed))
		default:
			out = append(out, Result{ID: item, State: "warn", Detail: "проба не реализована", AtMS: time.Now().UnixMilli()})
		}
	}
	return out
}

func msSince(start time.Time) int {
	return int(time.Since(start).Milliseconds())
}
