// Типизированная диагностика worker'а (карточка Q4-R02).
//
// Worker принимает только типизированные задания: проверка версии задания,
// вида команды, цели и лимитов. Произвольные команды ОС не принимаются:
// probe — это HTTP GET на цель http/https с пределом времени и объёма.
// Отчёт маскирует секреты цели и не возвращает тело ответа.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/secrets"
)

const (
	diagTaskVersion = 1                // версия схемы задания
	diagKindProbe   = "probe"          // единственный вид команды
	maxProbeTimeout = 10 * time.Second // предел времени proбы
	maxProbeBody    = 4096             // предел учитываемого тела ответа
)

// diagTask — типизированное задание диагностики.
type diagTask struct {
	V         int    `json:"v"`
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	TimeoutMs int    `json:"timeout_ms"`
}

// diagHandler обрабатывает задание worker'а: валидирует схему, выполняет
// пробу и возвращает различимый исход. Ошибки схемы не содержат значений
// цели (секреты не возвращаются).
func diagHandler(task map[string]any) (map[string]any, error) {
	t, err := parseDiagTask(task)
	if err != nil {
		return nil, err
	}
	return runProbe(t)
}

func parseDiagTask(task map[string]any) (diagTask, error) {
	if len(task) == 0 {
		return diagTask{}, fmt.Errorf("пустое задание")
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return diagTask{}, fmt.Errorf("формат задания")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var t diagTask
	if err := dec.Decode(&t); err != nil {
		return diagTask{}, fmt.Errorf("формат задания: неизвестные поля или неверные типы")
	}
	if t.V != diagTaskVersion {
		return diagTask{}, fmt.Errorf("версия задания %d, ожидается %d", t.V, diagTaskVersion)
	}
	if t.Kind != diagKindProbe {
		return diagTask{}, fmt.Errorf("неизвестный вид задания %q, ожидается %q", t.Kind, diagKindProbe)
	}
	u, perr := url.Parse(t.Target)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return diagTask{}, fmt.Errorf("цель: разрешены только URL http/https с хостом")
	}
	if t.TimeoutMs <= 0 || time.Duration(t.TimeoutMs)*time.Millisecond > maxProbeTimeout {
		return diagTask{}, fmt.Errorf("timeout_ms: диапазон 1..%d", maxProbeTimeout.Milliseconds())
	}
	return t, nil
}

// runProbe выполняет HTTP GET с пределом времени. Исходы различимы:
// ok (ответ получен, статус в status_code), timeout (истёк предел),
// unreachable (соединение не установлено). Тело не возвращается, только
// объём; цель маскируется.
func runProbe(t diagTask) (map[string]any, error) {
	client := &http.Client{Timeout: time.Duration(t.TimeoutMs) * time.Millisecond}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, t.Target, nil)
	if err != nil {
		return nil, fmt.Errorf("формат цели")
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return map[string]any{"outcome": "timeout", "target": secrets.RedactURL(t.Target)}, nil
		}
		return map[string]any{"outcome": "unreachable", "target": secrets.RedactURL(t.Target)}, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody+1))
	truncated := len(body) > maxProbeBody
	if truncated {
		body = body[:maxProbeBody]
	}
	return map[string]any{
		"outcome":        "ok",
		"target":         secrets.RedactURL(t.Target),
		"status_code":    resp.StatusCode,
		"body_bytes":     len(body),
		"body_truncated": truncated,
		"latency_ms":     time.Since(start).Milliseconds(),
	}, nil
}
