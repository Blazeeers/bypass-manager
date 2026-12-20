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
	"strconv"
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

// HTTPClient — клиент без env-прокси: Proxy=nil, DialContext — SOCKS5
// (proxyAddr != "") или прямой диал. Timeout applies ко всему запросу.
func HTTPClient(proxyAddr string, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy:                 nil, // env-прокси игнорируется намеренно
		DialContext:           (&net.Dialer{}).DialContext,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	if proxyAddr != "" {
		transport.DialContext = Socks5Dialer(proxyAddr)
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

// CheckVPN — проверка данных VPN: GET через SOCKS5, прочитать ≥ 131072
// байт, две попытки. Пустой ProxyAddr — «bad» (VPN не работает).
func CheckVPN(ctx context.Context, proxyAddr string, timeout time.Duration) Result {
	start := time.Now()
	at := start.UnixMilli()
	if proxyAddr == "" {
		return Result{ID: "vpn", Path: "direct", State: "bad", Detail: "VPN не работает: прокси не задан", MS: msSince(start), AtMS: at}
	}
	client := HTTPClient(proxyAddr, timeout)
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Result{ID: "vpn", Path: "vpn", State: "bad", Detail: "данные VPN не подтверждены", MS: msSince(start), AtMS: at}
			case <-time.After(500 * time.Millisecond):
			}
		}
		n, err := readVPNBytes(ctx, client)
		if err == nil && n >= vpnMinBytes {
			return Result{ID: "vpn", Path: "vpn", State: "ok", Detail: fmt.Sprintf("прочитано %d байт", n), MS: msSince(start), AtMS: at}
		}
	}
	return Result{ID: "vpn", Path: "vpn", State: "bad", Detail: "данные VPN не подтверждены", MS: msSince(start), AtMS: at}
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
			out = append(out, CheckVPN(ctx, cfg.ProxyAddr, 10*time.Second))
		case "youtube":
			out = append(out, CheckYouTube(ctx, cfg.ProxyAddr, cfg.YouTubeViaProxy, 10*time.Second))
		case "discord":
			out = append(out, CheckDiscord(ctx, cfg.ProxyAddr, cfg.DiscordViaProxy, 10*time.Second))
		case "deepseek":
			out = append(out, CheckDeepSeek(ctx, cfg.ProxyAddr, 7*time.Second))
		case "telegram":
			out = append(out, CheckTelegram(ctx, cfg.ProxyAddr, 7*time.Second))
		default:
			out = append(out, Result{ID: item, State: "warn", Detail: "проба не реализована", AtMS: time.Now().UnixMilli()})
		}
	}
	return out
}

func msSince(start time.Time) int {
	return int(time.Since(start).Milliseconds())
}
