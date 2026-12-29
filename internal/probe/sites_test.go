package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"
)

// TestCheckYouTubeOK — watch-страница с playability OK и googlevideo-URL;
// поток ≥ 64 КиБ → ok.
func TestCheckYouTubeOK(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 65536))
	}))
	defer media.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"captions":{"playerCaptionsTracklistRenderer":{}},` +
			`"streamingData":{"formats":[{"url":"` + media.URL + `/media?x=1\u0026y=2"}]}}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://127\.0\.0\.1:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })

	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "ok" {
		t.Errorf("State = %q (%s), хотим ok", res.State, res.Detail)
	}
	if res.Path != "direct" {
		t.Errorf("Path = %q, хотим direct", res.Path)
	}
}

// TestCheckYouTubeNoVideo — страница без видео-URL → warn (не ok).
func TestCheckYouTubeNoVideo(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"text":"нет видео"}`))
	}))
	defer page.Close()
	oldURL := youtubeWatchURL
	youtubeWatchURL = page.URL
	t.Cleanup(func() { youtubeWatchURL = oldURL })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "warn" {
		t.Errorf("State = %q (%s), хотим warn", res.State, res.Detail)
	}
}

// TestCheckYouTube404 — 4xx страницы → warn.
func TestCheckYouTube404(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer page.Close()
	oldURL := youtubeWatchURL
	youtubeWatchURL = page.URL
	t.Cleanup(func() { youtubeWatchURL = oldURL })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "warn" {
		t.Errorf("State = %q (%s), хотим warn", res.State, res.Detail)
	}
}

// TestCheckYouTubeShortVideo — googlevideo отдаёт 10 КиБ → bad.
func TestCheckYouTubeShortVideo(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 10240))
	}))
	defer media.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"url":"` + media.URL + `/media"}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://127\.0\.0\.1:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "bad" {
		t.Errorf("State = %q (%s), хотим bad", res.State, res.Detail)
	}
}

// TestCheckYouTubeUnplayable — playability ERROR → bad.
func TestCheckYouTubeUnplayable(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"ERROR","reason":"Unavailable"}}`))
	}))
	defer page.Close()
	oldURL := youtubeWatchURL
	youtubeWatchURL = page.URL
	t.Cleanup(func() { youtubeWatchURL = oldURL })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "bad" {
		t.Errorf("State = %q (%s), хотим bad", res.State, res.Detail)
	}
}

// TestCheckDiscordOK — gateway 200 и TCP-connect (адрес подменён).
func TestCheckDiscordOK(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer gw.Close()
	oldURL, oldAddr := discordGateway, discordTCPAddr
	discordGateway = gw.URL
	discordTCPAddr = gw.Listener.Addr().String()
	t.Cleanup(func() { discordGateway, discordTCPAddr = oldURL, oldAddr })
	res := CheckDiscord(context.Background(), "", false, 3*time.Second)
	if res.State != "ok" {
		t.Errorf("State = %q (%s), хотим ok", res.State, res.Detail)
	}
}

// TestCheckDeepSeek503 — deepseek 503 → bad.
func TestCheckDeepSeek503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	oldURL := deepSeekURL
	deepSeekURL = srv.URL
	t.Cleanup(func() { deepSeekURL = oldURL })
	res := CheckDeepSeek(context.Background(), "", 3*time.Second)
	if res.State != "bad" {
		t.Errorf("State = %q (%s), хотим bad", res.State, res.Detail)
	}
}

// TestCheckDeepSeekProxyFallback — прямой путь мёртв, прокси есть:
// запрос уходит через прокси → ok.
func TestCheckDeepSeekProxyFallback(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`ok`))
	}))
	defer live.Close()
	socks := newFakeSocks5(t, func(f *fakeSocks5) { f.redirect = live.Listener.Addr().String() })
	oldURL := deepSeekURL
	deepSeekURL = "http://127.0.0.1:1/" // мёртвый прямой путь
	t.Cleanup(func() { deepSeekURL = oldURL })
	res := CheckDeepSeek(context.Background(), socks.addr, 3*time.Second)
	if res.State != "ok" {
		t.Errorf("State = %q (%s), хотим ok (через прокси)", res.State, res.Detail)
	}
}

// TestCheckTelegram — ответ < 500 → ok; 500 → bad.
func TestCheckTelegram(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`ok`))
	}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	oldURL := telegramURL
	t.Cleanup(func() { telegramURL = oldURL })
	telegramURL = ok.URL
	if res := CheckTelegram(context.Background(), "", 3*time.Second); res.State != "ok" {
		t.Errorf("200: State = %q (%s)", res.State, res.Detail)
	}
	telegramURL = bad.URL
	if res := CheckTelegram(context.Background(), "", 3*time.Second); res.State != "bad" {
		t.Errorf("500: State = %q (%s)", res.State, res.Detail)
	}
}

// TestRunDispatch — Run диспетчеризирует все пробы P0.5.2.
func TestRunDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`ok`))
	}))
	defer srv.Close()
	oldURL := telegramURL
	telegramURL = srv.URL
	t.Cleanup(func() { telegramURL = oldURL })
	res := Run(context.Background(), Config{}, []string{"telegram", "unknown"})
	if len(res) != 2 {
		t.Fatalf("Run = %+v", res)
	}
	if res[0].ID != "telegram" || res[0].State != "ok" {
		t.Errorf("telegram: %+v", res[0])
	}
	if res[1].State != "warn" {
		t.Errorf("unknown: %+v", res[1])
	}
}

func TestCheckYouTubeMediaForbidden(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer media.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"url":"` + media.URL + `/media"}`))
	}))
	defer page.Close()
	oldURL, oldRe := youtubeWatchURL, googleVideoRe
	youtubeWatchURL = page.URL
	googleVideoRe = regexp.MustCompile(`"url":"(http://127\.0\.0\.1:[0-9]+/media[^"]*)"`)
	t.Cleanup(func() { youtubeWatchURL, googleVideoRe = oldURL, oldRe })
	res := CheckYouTube(context.Background(), "", false, 3*time.Second)
	if res.State != "warn" {
		t.Errorf("State = %q (%s), хотим warn", res.State, res.Detail)
	}
}
