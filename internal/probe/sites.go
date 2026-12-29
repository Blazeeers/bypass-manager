package probe

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

//go:embed targets.json
var targetsJSON []byte

// probeTarget — строка таблицы целей проб (id → url/адрес/минимум байт).
type probeTarget struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	TCPAddr  string `json:"tcp_addr,omitempty"`
	MinBytes int    `json:"min_bytes,omitempty"`
}

// targetTable — встроенная таблица целей; цели проб берутся из неё.
var targetTable = func() map[string]probeTarget {
	var rows []probeTarget
	if err := json.Unmarshal(targetsJSON, &rows); err != nil {
		panic("probe: targets.json: " + err.Error())
	}
	out := make(map[string]probeTarget, len(rows))
	for _, row := range rows {
		out[row.ID] = row
	}
	return out
}()

func probeTargetByID(key string) probeTarget {
	row, ok := targetTable[key]
	if !ok {
		panic("probe: нет цели " + key + " в targets.json")
	}
	return row
}

// TargetDomains returns the actual hostnames a built-in health probe may
// contact, derived from targets.json (plus the VPN check target).
func TargetDomains(id string) []string {
	if id == "vpn" {
		return []string{"speed.cloudflare.com"}
	}
	row, ok := targetTable[id]
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(host string) {
		host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if host != "" && !seen[host] {
			seen[host] = true
			out = append(out, host)
		}
	}
	if row.URL != "" {
		if u, err := url.Parse(row.URL); err == nil {
			add(u.Hostname())
		}
	}
	if row.TCPAddr != "" {
		if host, _, err := net.SplitHostPort(row.TCPAddr); err == nil {
			add(host)
		} else {
			add(row.TCPAddr)
		}
	}
	return out
}

// Цели проб (переменные — тесты подменяют на офлайн-стенд; значения по
// умолчанию — из targets.json).
var (
	youtubeWatchURL = probeTargetByID("youtube").URL
	youtubeUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	discordGateway  = probeTargetByID("discord").URL
	discordTCPAddr  = probeTargetByID("discord").TCPAddr
	deepSeekURL     = probeTargetByID("deepseek").URL
	telegramURL     = probeTargetByID("telegram").URL
)

// googleVideoRe — URL видео-потока в теле watch-страницы (тесты подменяют).
var googleVideoRe = regexp.MustCompile(`"url":"(https://[^"]*googlevideo\.com[^"]*)"`)

// playabilityRe — статус воспроизведения в теле watch-страницы.
var playabilityRe = regexp.MustCompile(`"playabilityStatus"\s*:\s*\{\s*"status"\s*:\s*"([^"]+)"`)

// youtubeMinBytes — минимум байт видео-потока для «ok» (64 КиБ), из таблицы.
var youtubeMinBytes = probeTargetByID("youtube").MinBytes

// CheckYouTube — watch-страница + Range-GET видео-потока тем же путём.
// 4xx страницы — warn; не-200 — bad; playability ERROR/UNPLAYABLE — bad;
// нет URL видео — warn; поток < 64 КиБ или ошибка — bad.
func CheckYouTube(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration) Result {
	return checkYouTubePaths(ctx, proxyAddr, viaProxy, timeout, nil, nil)
}

// CheckYouTubeWithHostPolicy is CheckYouTube with explicit follow-up host
// authorization (redirects and media URLs).
func CheckYouTubeWithHostPolicy(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool) Result {
	return checkYouTubePaths(ctx, proxyAddr, viaProxy, timeout, allowHost, nil)
}

// CheckYouTubeWithPolicy is CheckYouTube with host and resolved address
// authorization callbacks.
func CheckYouTubeWithPolicy(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) Result {
	return checkYouTubePaths(ctx, proxyAddr, viaProxy, timeout, allowHost, allowAddr)
}

func checkYouTubePaths(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) Result {
	start := time.Now()
	at := start.UnixMilli()
	path := "direct"
	if viaProxy {
		path = "proxy"
		if proxyAddr == "" {
			return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "bad", Detail: "прокси не задан", MS: msSince(start), AtMS: at}
		}
	} else {
		proxyAddr = ""
	}
	bad := func(detail string) Result {
		return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "bad", Detail: detail, MS: msSince(start), AtMS: at}
	}
	pageHost := urlHostname(youtubeWatchURL)
	if allowHost != nil && !allowHost(pageHost, viaProxy) {
		return bad("хост watch-страницы запрещён политикой")
	}
	client := httpClientWithPolicy(proxyAddr, timeout, viaProxy, allowHost, allowAddr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, youtubeWatchURL, nil)
	if err != nil {
		return bad(err.Error())
	}
	req.Header.Set("User-Agent", youtubeUA)
	resp, err := client.Do(req)
	if err != nil {
		return bad("страница недоступна: " + err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "warn", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
	}
	if resp.StatusCode != http.StatusOK {
		return bad(fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	if m := playabilityRe.FindSubmatch(body); m != nil {
		status := string(m[1])
		if status != "OK" {
			return bad("playability: " + status)
		}
	}
	m := googleVideoRe.FindSubmatch(body)
	if m == nil {
		return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "warn", Detail: "видео не найдено в ответе", MS: msSince(start), AtMS: at}
	}
	mediaURL := strings.ReplaceAll(string(m[1]), `\u0026`, "&")
	mediaHost := urlHostname(mediaURL)
	if allowHost != nil {
		if !allowHost(mediaHost, viaProxy) {
			return bad("медиа-хост запрещён политикой")
		}
	}
	rreq, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return bad(err.Error())
	}
	rreq.Header.Set("Range", "bytes=0-65535")
	rreq.Header.Set("User-Agent", youtubeUA)
	rresp, err := client.Do(rreq)
	if err != nil {
		return bad("видео-поток недоступен: " + err.Error())
	}
	defer rresp.Body.Close()
	if rresp.StatusCode == http.StatusForbidden {
		return Result{ID: "youtube", Path: path, State: "warn", Detail: "видео-поток: HTTP 403, доступность не определена", MS: msSince(start), AtMS: at}
	}
	if rresp.StatusCode != http.StatusOK && rresp.StatusCode != http.StatusPartialContent {
		return bad(fmt.Sprintf("видео-поток: HTTP %d", rresp.StatusCode))
	}
	buf := make([]byte, youtubeMinBytes)
	n, _ := io.ReadFull(rresp.Body, buf)
	if n < youtubeMinBytes {
		return bad(fmt.Sprintf("прочитано %d байт (< %d)", n, youtubeMinBytes))
	}
	return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "ok", Detail: fmt.Sprintf("прочитано %d байт", n), MS: msSince(start), AtMS: at}
}

// CheckDiscord — gateway HTTP (200) и TCP-connect через тот же путь;
// оба ok → ok; HTTP-ошибка или TCP не установлен → bad.
func CheckDiscord(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration) Result {
	return checkDiscordPaths(ctx, proxyAddr, viaProxy, timeout, nil, nil)
}

// CheckDiscordWithHostPolicy is CheckDiscord with follow-up host checks.
func CheckDiscordWithHostPolicy(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool) Result {
	return checkDiscordPaths(ctx, proxyAddr, viaProxy, timeout, allowHost, nil)
}

// CheckDiscordWithPolicy is CheckDiscord with host and resolved address
// authorization callbacks.
func CheckDiscordWithPolicy(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) Result {
	return checkDiscordPaths(ctx, proxyAddr, viaProxy, timeout, allowHost, allowAddr)
}

func checkDiscordPaths(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr func(string, string, bool) bool) Result {
	start := time.Now()
	at := start.UnixMilli()
	path := "direct"
	if viaProxy {
		path = "proxy"
		if proxyAddr == "" {
			return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "прокси не задан", MS: msSince(start), AtMS: at}
		}
	} else {
		proxyAddr = ""
	}
	if allowHost != nil && !allowHost(urlHostname(discordGateway), viaProxy) {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "хост gateway запрещён политикой", MS: msSince(start), AtMS: at}
	}
	if allowHost != nil && !allowHost(hostOnly(discordTCPAddr), viaProxy) {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "TCP-хост запрещён политикой", MS: msSince(start), AtMS: at}
	}
	client := httpClientWithPolicy(proxyAddr, timeout, viaProxy, allowHost, allowAddr)
	resp, err := client.Do(mustRequest(ctx, discordGateway))
	if err != nil {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "gateway недоступен: " + err.Error(), MS: msSince(start), AtMS: at}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
	}
	dial := probeDirectDial
	if proxyAddr != "" {
		dial = Socks5Dialer(proxyAddr)
	} else if allowHost != nil || allowAddr != nil {
		dial = policyDirectDialer(allowHost, allowAddr)
	}
	conn, err := dial(ctx, "tcp", discordTCPAddr)
	if err != nil {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "TCP не установлен: " + err.Error(), MS: msSince(start), AtMS: at}
	}
	conn.Close()
	return Result{ID: probeTargetByID("discord").ID, Path: path, State: "ok", Detail: "gateway и TCP доступны", MS: msSince(start), AtMS: at}
}

// CheckDeepSeek — напрямую; при ошибке/таймауте и наличии прокси — через
// прокси. HTTP < 500 → ok, иначе bad. Path — "auto".
func CheckDeepSeek(ctx context.Context, proxyAddr string, timeout time.Duration) Result {
	return checkDeepSeekPaths(ctx, proxyAddr, true, true, timeout, nil, nil)
}

func checkDeepSeekPaths(ctx context.Context, proxyAddr string, directAllowed, proxyAllowed bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr ...func(string, string, bool) bool) Result {
	var addrAuth func(string, string, bool) bool
	if len(allowAddr) > 0 {
		addrAuth = allowAddr[0]
	}
	start := time.Now()
	at := start.UnixMilli()
	res := func(state, detail string) Result {
		return Result{ID: "deepseek", Path: "auto", State: state, Detail: detail, MS: msSince(start), AtMS: at}
	}
	host := urlHostname(deepSeekURL)
	if allowHost != nil {
		if directAllowed && !allowHost(host, false) {
			directAllowed = false
		}
		if proxyAllowed && !allowHost(host, true) {
			proxyAllowed = false
		}
	}
	var err error
	if directAllowed {
		client := httpClientWithPolicy("", timeout, false, allowHost, addrAuth)
		resp, derr := client.Do(mustRequest(ctx, deepSeekURL))
		if derr == nil {
			defer resp.Body.Close()
			if resp.StatusCode < 500 {
				return res("ok", fmt.Sprintf("HTTP %d", resp.StatusCode))
			}
			return res("bad", fmt.Sprintf("HTTP %d", resp.StatusCode))
		}
		err = derr
	} else {
		err = fmt.Errorf("прямой путь запрещён политикой")
	}
	if proxyAddr != "" && proxyAllowed {
		client := httpClientWithPolicy(proxyAddr, timeout, true, allowHost, addrAuth)
		if resp, perr := client.Do(mustRequest(ctx, deepSeekURL)); perr == nil {
			defer resp.Body.Close()
			if resp.StatusCode < 500 {
				return res("ok", fmt.Sprintf("через прокси: HTTP %d", resp.StatusCode))
			}
			return res("bad", fmt.Sprintf("через прокси: HTTP %d", resp.StatusCode))
		} else {
			err = perr
		}
	}
	if err == nil {
		err = fmt.Errorf("прокси недоступен")
	}
	return res("bad", "сервис недоступен: "+err.Error())
}

// CheckTelegram — через прокси (если прокси пуст — напрямую); ответ < 500 → ok.
func CheckTelegram(ctx context.Context, proxyAddr string, timeout time.Duration) Result {
	return checkTelegramPath(ctx, proxyAddr, proxyAddr != "", timeout, nil, nil)
}

func checkTelegramPath(ctx context.Context, proxyAddr string, viaProxy bool, timeout time.Duration, allowHost func(string, bool) bool, allowAddr ...func(string, string, bool) bool) Result {
	var addrAuth func(string, string, bool) bool
	if len(allowAddr) > 0 {
		addrAuth = allowAddr[0]
	}
	start := time.Now()
	at := start.UnixMilli()
	path := "direct"
	if viaProxy {
		path = "proxy"
	}
	if viaProxy && proxyAddr == "" {
		return Result{ID: probeTargetByID("telegram").ID, Path: path, State: "bad", Detail: "прокси не задан", MS: msSince(start), AtMS: at}
	}
	if !viaProxy {
		proxyAddr = ""
	}
	if allowHost != nil && !allowHost(urlHostname(telegramURL), viaProxy) {
		return Result{ID: probeTargetByID("telegram").ID, Path: path, State: "bad", Detail: "хост запрещён политикой", MS: msSince(start), AtMS: at}
	}
	client := httpClientWithPolicy(proxyAddr, timeout, viaProxy, allowHost, addrAuth)
	resp, err := client.Do(mustRequest(ctx, telegramURL))
	if err != nil {
		return Result{ID: probeTargetByID("telegram").ID, Path: path, State: "bad", Detail: "недоступен: " + err.Error(), MS: msSince(start), AtMS: at}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 500 {
		return Result{ID: probeTargetByID("telegram").ID, Path: path, State: "ok", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
	}
	return Result{ID: probeTargetByID("telegram").ID, Path: path, State: "bad", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
}

func mustRequest(ctx context.Context, url string) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	return req
}
