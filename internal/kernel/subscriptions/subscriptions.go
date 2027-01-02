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
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/links"
)

// Лимиты по умолчанию.
const (
	DefaultTimeout  = 15 * time.Second
	DefaultMaxBytes = 1 << 20 // 1 МиБ
	// UserAgent — стандартный заголовок клиента (совместимость с
	// фильтрацией поставщиков подписок по User-Agent).
	UserAgent = "v2rayN/6.45"
	// maxRedirects — предел числа перенаправлений (счётчик в CheckRedirect;
	// сверх предела — ErrUseLastResponse, статус 3xx уходит в класс ошибки).
	maxRedirects = 3
)

// ErrTooLarge — тело превышает лимит размера.
var ErrTooLarge = errors.New("подписка: тело превышает лимит")

// Классы ошибок загрузки: текст понятен пользователю и не содержит адрес
// подписки (URL может нести токен в query/fragment).
var (
	errHTML         = errors.New("подписка: HTML вместо подписки")
	errTimeout      = errors.New("подписка: тайм-аут загрузки")
	errCanceled     = errors.New("подписка: загрузка отменена")
	errNetwork      = errors.New("подписка: загрузка не удалась")
	errUnauthorized = errors.New("подписка: доступ запрещён (401)")
	errRateLimited  = errors.New("подписка: превышен лимит запросов (429)")
)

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
	return &http.Client{
		Timeout: timeout,
		// Предел перенаправлений: сверх предела последний ответ
		// (статус 3xx) становится ошибкой статуса.
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func (f *HTTPFetcher) maxBytes() int64 {
	if f.MaxBytes > 0 {
		return f.MaxBytes
	}
	return DefaultMaxBytes
}

// Fetch выполняет GET с пределом времени и размера; статус вне 2xx —
// ошибка; контент-тип вне text/* и application/* — ошибка (неправильный
// тип); HTML вместо подписки — отдельный класс; частичное тело (обрыв) —
// ошибка чтения. Тексты ошибок не содержат адрес подписки (URL может
// нести токен): сетевые ошибки классифицируются без раскрытия URL.
func (f *HTTPFetcher) Fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("подписка: неверный адрес подписки")
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, classifyTransportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, statusError(resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if strings.Contains(strings.ToLower(ct), "text/html") {
			return nil, errHTML
		}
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
	if isHTMLBody(body) {
		return nil, errHTML
	}
	return body, nil
}

// classifyTransportError — класс ошибки транспорта без раскрытия URL:
// тайм-аут (в т.ч. дедлайн контекста), отмена, прочее — «загрузка не
// удалась». *url.Error и обёртки контекста разбираются по типу, а не
// по тексту (текст url.Error содержит адрес).
func classifyTransportError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Timeout() {
		return errTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errTimeout
	}
	if errors.Is(err, context.Canceled) {
		return errCanceled
	}
	return errNetwork
}

// statusError — класс ошибки статуса: 401 и 429 — отдельные тексты,
// прочие не-2xx — статус числом.
func statusError(code int) error {
	switch code {
	case http.StatusUnauthorized:
		return errUnauthorized
	case http.StatusTooManyRequests:
		return errRateLimited
	}
	return fmt.Errorf("подписка: сервер вернул статус %d", code)
}

// isHTMLBody — тело похоже на HTML-страницу (doctype/html в начале);
// поставщик может отдать страницу вместо списка без content-type.
func isHTMLBody(body []byte) bool {
	trimmed := strings.TrimLeft(strings.ToLower(string(body)), " \t\r\n")
	return strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html")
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
