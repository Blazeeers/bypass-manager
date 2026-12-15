// Package subscriptions — контролируемая загрузка каталога подписок
// (карточка Q4-P03): тайм-аут, лимит размера, отмена; ошибка загрузки не
// уничтожает последний пригодный каталог.
package subscriptions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/links"
)

// Лимиты по умолчанию.
const (
	DefaultTimeout  = 15 * time.Second
	DefaultMaxBytes = 1 << 20 // 1 МиБ
)

// ErrTooLarge — тело превышает лимит размера.
var ErrTooLarge = errors.New("подписка: тело превышает лимит")

// Fetcher — интерфейс загрузки (тесты — локальный сервер).
type Fetcher interface {
	Fetch(ctx context.Context, url string) ([]byte, error)
}

// HTTPFetcher — контролируемая загрузка по HTTP(S): предел времени,
// предел размера, отмена контекстом, проверка статуса и типа.
type HTTPFetcher struct {
	Timeout  time.Duration
	MaxBytes int64
	Client   *http.Client // инъекция в тестах; nil — клиент с лимитами
}

func (f *HTTPFetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	timeout := f.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return &http.Client{Timeout: timeout}
}

func (f *HTTPFetcher) maxBytes() int64 {
	if f.MaxBytes > 0 {
		return f.MaxBytes
	}
	return DefaultMaxBytes
}

// Fetch выполняет GET с пределом времени и размера; статус вне 2xx —
// ошибка; контент-тип вне text/* и application/* — ошибка (неправильный
// тип); частичное тело (обрыв) — ошибка чтения.
func (f *HTTPFetcher) Fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("подписка: запрос: %w", err)
	}
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("подписка: загрузка: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("подписка: статус %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if !isTextType(ct) {
			return nil, fmt.Errorf("подписка: неверный тип %q", ct)
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, f.maxBytes()+1))
	if err != nil {
		return nil, fmt.Errorf("подписка: чтение: %w", err)
	}
	if int64(len(body)) > f.maxBytes() {
		return nil, ErrTooLarge
	}
	return body, nil
}

func isTextType(ct string) bool {
	if i := strings.Index(ct, ";"); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	return strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "application/") || ct == ""
}

// Catalog — последний пригодный каталог ссылок. Обновление атомарно:
// ошибка загрузки или пустой каталог не затирают прежние данные.
type Catalog struct {
	mu    sync.Mutex
	links []string
}

// Update загружает каталог по url и заменяет ссылки; при ошибке каталог
// остаётся прежним. Дубликаты схлопываются (links.DecodeSubscription).
func (c *Catalog) Update(ctx context.Context, f Fetcher, url string) error {
	body, err := f.Fetch(ctx, url)
	if err != nil {
		return err
	}
	fetched := links.DecodeSubscription(string(body))
	if len(fetched) == 0 {
		return errors.New("подписка: в ответе нет ссылок — каталог сохранён")
	}
	c.mu.Lock()
	c.links = fetched
	c.mu.Unlock()
	return nil
}

// Links — снимок текущего каталога (копия).
func (c *Catalog) Links() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.links...)
}
