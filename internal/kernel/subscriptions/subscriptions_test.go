package subscriptions

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testLink1 = "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a1"
	testLink2 = "vless://22222222-3333-4444-5555-666666666666@example.invalid:443?security=none#a2"
)

func body(links ...string) string { return strings.Join(links, "\n") }

// TestCatalogUpdate — успешная загрузка: каталог заменён, дубликаты
// схлопнуты (Q4-P03).
func TestCatalogUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body(testLink1, testLink1, testLink2)))
	}))
	defer srv.Close()
	var cat Catalog
	if err := cat.Update(context.Background(), &HTTPFetcher{}, srv.URL); err != nil {
		t.Fatal(err)
	}
	got := cat.Links()
	if len(got) != 2 || got[0] != testLink1 || got[1] != testLink2 {
		t.Errorf("каталог = %v", got)
	}
}

// TestCatalogErrorKeepsLast — ошибка загрузки не уничтожает последний
// пригодный каталог: статус, обрыв тела, лимит размера, пустой ответ,
// неверный тип (Q4-P03).
func TestCatalogErrorKeepsLast(t *testing.T) {
	var cat Catalog
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body(testLink1)))
	}))
	defer good.Close()
	if err := cat.Update(context.Background(), &HTTPFetcher{}, good.URL); err != nil {
		t.Fatal(err)
	}

	cases := map[string]http.HandlerFunc{
		"статус 500": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"обрыв тела": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(testLink1 + "\n"))
			panic("обрыв соединения") // сервер закрывает соединение без конца тела
		},
		"пустой ответ": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("мусор без ссылок"))
		},
		"неверный тип": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte(body(testLink1)))
		},
	}
	for name, handler := range cases {
		srv := httptest.NewServer(handler)
		err := cat.Update(context.Background(), &HTTPFetcher{}, srv.URL)
		srv.Close()
		if err == nil {
			t.Errorf("%s: ожидалась ошибка", name)
			continue
		}
		got := cat.Links()
		if len(got) != 1 || got[0] != testLink1 {
			t.Errorf("%s: каталог уничтожен: %v", name, got)
		}
	}
}

// TestFetchSizeLimit — превышение лимита размера: ErrTooLarge,
// каталог сохранён (Q4-P03).
func TestFetchSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
	}))
	defer srv.Close()
	var cat Catalog
	err := cat.Update(context.Background(), &HTTPFetcher{MaxBytes: 1024}, srv.URL)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("ожидался ErrTooLarge: %v", err)
	}
	if len(cat.Links()) != 0 {
		t.Errorf("каталог должен быть пуст: %v", cat.Links())
	}
}

// TestFetchCancel — отмена контекстом (Q4-P03).
func TestFetchCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := (&HTTPFetcher{}).Fetch(ctx, srv.URL)
	if err == nil {
		t.Fatal("ожидалась ошибка отмены/тайм-аута")
	}
}

// TestCatalogConcurrentUpdate — одновременные обновления: состояние
// консистентно (один из каталогов), без гонок (Q4-P03).
func TestCatalogConcurrentUpdate(t *testing.T) {
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body(testLink1)))
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body(testLink2)))
	}))
	defer srvB.Close()
	var cat Catalog
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() { defer wg.Done(); _ = cat.Update(context.Background(), &HTTPFetcher{}, srvA.URL) }()
		go func() { defer wg.Done(); _ = cat.Update(context.Background(), &HTTPFetcher{}, srvB.URL) }()
	}
	wg.Wait()
	got := cat.Links()
	if len(got) != 1 || (got[0] != testLink1 && got[0] != testLink2) {
		t.Errorf("состояние после конкурентных обновлений: %v", got)
	}
}
