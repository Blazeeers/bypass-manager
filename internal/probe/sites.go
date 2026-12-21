package probe

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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
	start := time.Now()
	at := start.UnixMilli()
	path := "direct"
	if viaProxy {
		path = "proxy"
	} else {
		proxyAddr = ""
	}
	bad := func(detail string) Result {
		return Result{ID: probeTargetByID("youtube").ID, Path: path, State: "bad", Detail: detail, MS: msSince(start), AtMS: at}
	}
	client := HTTPClient(proxyAddr, timeout)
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
	start := time.Now()
	at := start.UnixMilli()
	path := "direct"
	if viaProxy {
		path = "proxy"
	} else {
		proxyAddr = ""
	}
	client := HTTPClient(proxyAddr, timeout)
	resp, err := client.Do(mustRequest(ctx, discordGateway))
	if err != nil {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: "gateway недоступен: " + err.Error(), MS: msSince(start), AtMS: at}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{ID: probeTargetByID("discord").ID, Path: path, State: "bad", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
	}
	dial := (&net.Dialer{}).DialContext
	if proxyAddr != "" {
		dial = Socks5Dialer(proxyAddr)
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
	start := time.Now()
	at := start.UnixMilli()
	res := func(state, detail string) Result {
		return Result{ID: "deepseek", Path: "auto", State: state, Detail: detail, MS: msSince(start), AtMS: at}
	}
	client := HTTPClient("", timeout)
	resp, err := client.Do(mustRequest(ctx, deepSeekURL))
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode < 500 {
			return res("ok", fmt.Sprintf("HTTP %d", resp.StatusCode))
		}
		return res("bad", fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	if proxyAddr != "" {
		client = HTTPClient(proxyAddr, timeout)
		if resp, err := client.Do(mustRequest(ctx, deepSeekURL)); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode < 500 {
				return res("ok", fmt.Sprintf("через прокси: HTTP %d", resp.StatusCode))
			}
			return res("bad", fmt.Sprintf("через прокси: HTTP %d", resp.StatusCode))
		}
	}
	return res("bad", "сервис недоступен: "+err.Error())
}

// CheckTelegram — через прокси (если прокси пуст — напрямую); ответ < 500 → ok.
func CheckTelegram(ctx context.Context, proxyAddr string, timeout time.Duration) Result {
	start := time.Now()
	at := start.UnixMilli()
	client := HTTPClient(proxyAddr, timeout)
	resp, err := client.Do(mustRequest(ctx, telegramURL))
	if err != nil {
		return Result{ID: probeTargetByID("telegram").ID, Path: "vpn", State: "bad", Detail: "недоступен: " + err.Error(), MS: msSince(start), AtMS: at}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 500 {
		return Result{ID: probeTargetByID("telegram").ID, Path: "vpn", State: "ok", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
	}
	return Result{ID: probeTargetByID("telegram").ID, Path: "vpn", State: "bad", Detail: fmt.Sprintf("HTTP %d", resp.StatusCode), MS: msSince(start), AtMS: at}
}

func mustRequest(ctx context.Context, url string) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	return req
}
