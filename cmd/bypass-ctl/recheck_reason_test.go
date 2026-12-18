package main

// TestRecheckReason — INV-005: строка reason из подставленной записи
// (недоверенная или старая) попадает в JSON и пояснение explain. Текст
// объяснения формируется из локального словаря кодов; для
// journal_error/state_error возвращаются безопасные категории; тип и
// значения полей ограничены.

import (
	"encoding/json"
	"strings"
	"testing"
)

const recheckCanary = "PRIVATE_CANARY"

func marshalExplain(t *testing.T, out map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestRecheckReasonKnownCode — известный код с чужой строкой reason:
// маркер отсутствует, понятное объяснение тайм-аута присутствует.
func TestRecheckReasonKnownCode(t *testing.T) {
	out := explainOperation(map[string]any{
		"operation_id": "op-recheck", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code": "WORKER_READY_TIMEOUT",
			"reason":      recheckCanary,
		},
	})
	raw := marshalExplain(t, out)
	if strings.Contains(raw, recheckCanary) {
		t.Errorf("маркер попал в вывод: %s", raw)
	}
	exp, next := explainText(out)
	if !strings.Contains(exp, "WORKER_READY_TIMEOUT") || !strings.Contains(exp, "Ready") {
		t.Errorf("объяснение тайм-аута отсутствует: %q", exp)
	}
	if next == "" {
		t.Error("пустое next_action")
	}
	// Публичное поле reason_code сохранено (совместимость).
	res, _ := out["result"].(map[string]any)
	if res["reason_code"] != "WORKER_READY_TIMEOUT" {
		t.Errorf("reason_code не сохранён: %v", out["result"])
	}
	if _, has := res["reason"]; has {
		t.Errorf("небезопасный reason скопирован в result: %v", out["result"])
	}
}

// TestRecheckReasonUnknownCode — неизвестный код: маркер отсутствует,
// пояснение о неизвестной причине.
func TestRecheckReasonUnknownCode(t *testing.T) {
	out := explainOperation(map[string]any{
		"operation_id": "op-recheck-u", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code": "SOME_UNKNOWN_CODE",
			"reason":      recheckCanary,
		},
	})
	raw := marshalExplain(t, out)
	if strings.Contains(raw, recheckCanary) {
		t.Errorf("маркер попал в вывод: %s", raw)
	}
	exp, _ := explainText(out)
	if !strings.Contains(exp, "неизвестна") {
		t.Errorf("пояснение о неизвестной причине отсутствует: %q", exp)
	}
}

// TestRecheckReasonSafeReasonKept — безопасный текст из словаря кодов
// сохраняется (совместимость публичных полей).
func TestRecheckReasonSafeReasonKept(t *testing.T) {
	out := explainOperation(map[string]any{
		"operation_id": "op-recheck-s", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code": "WORKER_READY_TIMEOUT",
			"reason":      "worker не подтвердил готовность за отведённое время",
		},
	})
	res, _ := out["result"].(map[string]any)
	if res["reason"] != "worker не подтвердил готовность за отведённое время" {
		t.Errorf("безопасный reason не сохранён: %v", out["result"])
	}
}

// TestRecheckReasonCategories — journal_error/state_error: безопасные
// категории вместо сырых строк; вложенные массивы с объектами не копируются.
func TestRecheckReasonCategories(t *testing.T) {
	out := explainOperation(map[string]any{
		"operation_id": "op-recheck-d", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code":   "WORKER_RESTART_FAILED",
			"journal_error": recheckCanary + ": сырой текст журнала",
			"state_error":   recheckCanary + ": сырой текст состояния",
			"completed":     []any{map[string]any{"detail": recheckCanary}},
		},
	})
	raw := marshalExplain(t, out)
	if strings.Contains(raw, recheckCanary) {
		t.Errorf("маркер попал в вывод: %s", raw)
	}
	exp, next := explainText(out)
	if !strings.Contains(exp, "двойной сбой") {
		t.Errorf("категория двойного сбоя отсутствует: %q", exp)
	}
	if strings.Contains(exp, "сырой текст") || strings.Contains(next, "сырой текст") {
		t.Errorf("сырые строки в текстах: %q %q", exp, next)
	}
	res, _ := out["result"].(map[string]any)
	if _, has := res["completed"]; has {
		t.Errorf("вложенный массив с объектами скопирован: %v", out["result"])
	}
}

// TestRecheckReasonRawTypes — нестроковые значения полей не попадают в вывод.
func TestRecheckReasonRawTypes(t *testing.T) {
	out := explainOperation(map[string]any{
		"operation_id": "op-recheck-t", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code":   map[string]any{"x": recheckCanary},
			"journal_error": []any{recheckCanary},
			"state_error":   42,
		},
	})
	raw := marshalExplain(t, out)
	if strings.Contains(raw, recheckCanary) {
		t.Errorf("маркер попал в вывод: %s", raw)
	}
}
