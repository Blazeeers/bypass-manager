// Package observability — структурированные события и маскирование секретов
// (карточка B04).
//
// Событие содержит operation_id, module_id, generation, длительность и код
// результата; произвольный вход (параметры запроса, тела, сообщения ошибок
// зависимостей) в журнал не выводится. Ошибки переводятся в стабильные
// машинные коды до логирования. Отказ записи журнала не прерывает
// обслуживание.
package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
)

// Event — событие с ограниченным набором атрибутов.
type Event struct {
	OperationID string
	ModuleID    string
	Generation  int64
	DurationMS  int64
	ResultCode  string
}

// Logger — журнал с ограниченным набором атрибутов и устойчивостью к отказу
// записи.
type Logger struct {
	log         *slog.Logger
	mu          sync.Mutex
	writeErrors int
}

// errorCountingWriter считает отказы записи; slog ошибки записи не
// возвращает, поэтому счёт живёт на границе с io.Writer.
type errorCountingWriter struct {
	w     io.Writer
	owner *Logger
}

func (c *errorCountingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if err != nil {
		c.owner.mu.Lock()
		c.owner.writeErrors++
		c.owner.mu.Unlock()
	}
	return n, err
}

// New создаёт журнал: JSON-строки в w; ошибки записи считаются, но не
// прерывают обслуживание.
func New(w io.Writer) *Logger {
	l := &Logger{}
	handler := slog.NewJSONHandler(&errorCountingWriter{w: w, owner: l},
		&slog.HandlerOptions{Level: slog.LevelInfo})
	l.log = slog.New(handler)
	return l
}

// WriteErrors возвращает число отказов записи (для диагностики и тестов).
func (l *Logger) WriteErrors() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writeErrors
}

// Log выводит событие. Допустимы только атрибуты Event и msg: произвольный
// вход (params, тела, тексты ошибок зависимостей) сюда не передаётся.
func (l *Logger) Log(_ context.Context, ev Event, msg string) {
	l.log.Info(msg,
		"operation_id", ev.OperationID,
		"module_id", ev.ModuleID,
		"generation", ev.Generation,
		"duration_ms", ev.DurationMS,
		"result_code", ev.ResultCode,
	)
}

// secretKeyPattern — ключи, значения которых скрываются.
var secretKeyPattern = regexp.MustCompile(`(?i)(secret|token|password|passwd|api[_-]?key|access[_-]?key|credential|pbk|authorization)`)

// MaskKey сообщает, является ли ключ чувствительным.
func MaskKey(key string) bool { return secretKeyPattern.MatchString(key) }

const maskedValue = "[скрыто]"

// MaskDTO рекурсивно скрывает значения чувствительных ключей в map/slice и
// в строковых URL скрывает параметры с чувствительными именами.
func MaskDTO(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if MaskKey(k) {
				out[k] = maskedValue
				continue
			}
			out[k] = MaskDTO(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = MaskDTO(item)
		}
		return out
	case string:
		return maskURLQuery(val)
	default:
		return v
	}
}

var queryPair = regexp.MustCompile(`([?&])([^=&]+)=([^&]*)`)

// maskURLQuery скрывает значения параметров URL с чувствительными именами.
func maskURLQuery(s string) string {
	if !strings.Contains(s, "=") {
		return s
	}
	return queryPair.ReplaceAllStringFunc(s, func(m string) string {
		parts := queryPair.FindStringSubmatch(m)
		if parts == nil {
			return m
		}
		if MaskKey(parts[2]) {
			return parts[1] + parts[2] + "=" + maskedValue
		}
		return m
	})
}

// Stable codes результатов (машинные коды, не тексты ошибок зависимостей).
const (
	CodeOK       = "ok"
	CodeInternal = "internal"
	CodeDenied   = "denied"
	CodeConflict = "conflict"
	CodeTimeout  = "timeout"
)

// ErrDenied/ErrConflict/ErrTimeout — типизированные причины для SafeCode.
var (
	ErrDenied   = errors.New("denied")
	ErrConflict = errors.New("conflict")
	ErrTimeout  = errors.New("timeout")
)

// SafeCode переводит ошибку в стабильный машинный код. Текст ошибки
// зависимости в код не попадает.
func SafeCode(err error) string {
	switch {
	case err == nil:
		return CodeOK
	case errors.Is(err, ErrDenied):
		return CodeDenied
	case errors.Is(err, ErrConflict):
		return CodeConflict
	case errors.Is(err, context.DeadlineExceeded):
		return CodeTimeout
	default:
		return CodeInternal
	}
}

// secretMarkerPattern — маркеры для проверки отсутствия секретов в выводе.
// Значение — алфавитно-цифровое с base64-символами длиной 6+; замаскированные
// значения ([скрыто]) под паттерн не попадают.
var secretMarkerPattern = regexp.MustCompile(`(?i)(secret|token|password|api[_-]?key|access[_-]?key|credential)["']?\s*[=:]\s*["']?[A-Za-z0-9+/=_.-]{6,}`)

// ScanSecrets ищет в тексте присваивания чувствительных полей (проверка
// stdout/stderr/файлов/архивов на отсутствие секретов).
func ScanSecrets(text string) []string {
	return secretMarkerPattern.FindAllString(text, -1)
}

// EventLine — разбор одной строки журнала для тестов.
func EventLine(line string) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return nil, fmt.Errorf("observability: разбор строки журнала: %w", err)
	}
	return m, nil
}

// AllowedAttrs — допустимый набор атрибутов события.
var AllowedAttrs = map[string]bool{
	"time": true, "level": true, "msg": true,
	"operation_id": true, "module_id": true, "generation": true,
	"duration_ms": true, "result_code": true,
}
