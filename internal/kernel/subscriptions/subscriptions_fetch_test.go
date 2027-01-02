package subscriptions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFetchUserAgent — стандартный User-Agent ставится в запрос.
func TestFetchUserAgent(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(body(testLink1)))
	}))
	defer srv.Close()
	if _, err := (&HTTPFetcher{}).Fetch(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
	if got != UserAgent {
		t.Errorf("User-Agent = %q, хотим %q", got, UserAgent)
	}
}

// TestFetchHTMLClass — HTML вместо подписки: content-type text/html и
// тело-страница без корректного типа — класс «HTML вместо подписки».
func TestFetchHTMLClass(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"content-type html": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>Вход</body></html>"))
		},
		"тело-страница": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("<!DOCTYPE html>\n<html><body>Страница поставщика</body></html>"))
		},
	}
	for name, handler := range cases {
		srv := httptest.NewServer(handler)
		_, err := (&HTTPFetcher{}).Fetch(context.Background(), srv.URL)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "HTML") {
			t.Errorf("%s: ожидался класс HTML, получено %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%s: ошибка содержит URL: %v", name, err)
		}
	}
}

// TestFetchStatusClasses — 401/429 — отдельные понятные тексты, прочие
// не-2xx — статус числом; URL в тексте нет.
func TestFetchStatusClasses(t *testing.T) {
	cases := []struct {
		code int
		want string
	}{
		{http.StatusUnauthorized, "401"},
		{http.StatusTooManyRequests, "429"},
		{http.StatusInternalServerError, "500"},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
		}))
		_, err := (&HTTPFetcher{}).Fetch(context.Background(), srv.URL)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("статус %d: ожидался текст с %q, получено %v", c.code, c.want, err)
		}
		if err != nil && strings.Contains(err.Error(), srv.URL) {
			t.Errorf("статус %d: ошибка содержит URL: %v", c.code, err)
		}
	}
}

// TestFetchTimeoutClass — тайм-аут клиента — класс «тайм-аут загрузки»,
// без URL.
func TestFetchTimeoutClass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	_, err := (&HTTPFetcher{Timeout: 100 * time.Millisecond}).Fetch(context.Background(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "тайм-аут") {
		t.Fatalf("ожидался класс тайм-аута, получено %v", err)
	}
	if strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("ошибка содержит URL: %v", err)
	}
}

// TestFetchRedirectLimit — предел перенаправлений: короткая цепочка
// проходит, длинная — отказ (статус 3xx), без бесконечного опроса.
// /r/N — «N переходов до /final».
func TestFetchRedirectLimit(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/r/") {
			_, _ = w.Write([]byte(body(testLink1)))
			return
		}
		n := 0
		for _, c := range strings.TrimPrefix(r.URL.Path, "/r/") {
			if c >= '0' && c <= '9' {
				n = n*10 + int(c-'0')
			}
		}
		if n > 1 {
			http.Redirect(w, r, "/r/"+strconv.Itoa(n-1), http.StatusFound)
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}
	srv := httptest.NewServer(http.HandlerFunc(handler))
	defer srv.Close()
	// Цепочка из двух переходов (/r/2 → /r/1 → /final) проходит.
	if _, err := (&HTTPFetcher{}).Fetch(context.Background(), srv.URL+"/r/2"); err != nil {
		t.Errorf("двойной редирект: %v", err)
	}
	// Цепочка из шести переходов — отказ по пределу.
	if _, err := (&HTTPFetcher{}).Fetch(context.Background(), srv.URL+"/r/6"); err == nil {
		t.Error("ожидался отказ по пределу перенаправлений")
	}
}
