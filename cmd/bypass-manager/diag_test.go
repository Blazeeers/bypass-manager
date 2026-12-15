package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDiagProbeOK — успешная проба на контролируемом стенде с известным
// ответом.
func TestDiagProbeOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	report, err := diagHandler(map[string]any{
		"v": 1, "kind": "probe", "target": srv.URL, "timeout_ms": 5000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report["outcome"] != "ok" || report["status_code"] != 200 || report["body_bytes"] != 5 {
		t.Errorf("неожиданный отчёт: %v", report)
	}
}

// TestDiagProbeUnreachable — недоступная цель различима от успеха.
func TestDiagProbeUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	report, err := diagHandler(map[string]any{
		"v": 1, "kind": "probe", "target": "http://127.0.0.1:" + strconv.Itoa(port), "timeout_ms": 2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report["outcome"] != "unreachable" {
		t.Errorf("ожидался unreachable, получено %v", report)
	}
}

// TestDiagProbeTimeout — истечение предела различимо от успеха и от
// недоступной цели.
func TestDiagProbeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_, _ = w.Write([]byte("late"))
	}))
	defer srv.Close()
	report, err := diagHandler(map[string]any{
		"v": 1, "kind": "probe", "target": srv.URL, "timeout_ms": 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report["outcome"] != "timeout" {
		t.Errorf("ожидался timeout, получено %v", report)
	}
}

// TestDiagTaskFormatErrors — ошибки формата (версия, вид команды, цель,
// лимиты) различимы и не содержат значений задания.
func TestDiagTaskFormatErrors(t *testing.T) {
	tests := []struct {
		name string
		task map[string]any
	}{
		{"пустое задание", map[string]any{}},
		{"чужая версия", map[string]any{"v": 2, "kind": "probe", "target": "http://example.com", "timeout_ms": 100}},
		{"неизвестный вид", map[string]any{"v": 1, "kind": "exec", "target": "http://example.com", "timeout_ms": 100}},
		{"цель не http", map[string]any{"v": 1, "kind": "probe", "target": "ftp://example.com", "timeout_ms": 100}},
		{"цель без хоста", map[string]any{"v": 1, "kind": "probe", "target": "http://", "timeout_ms": 100}},
		{"нет цели", map[string]any{"v": 1, "kind": "probe", "timeout_ms": 100}},
		{"нулевой лимит", map[string]any{"v": 1, "kind": "probe", "target": "http://example.com", "timeout_ms": 0}},
		{"лимит выше предела", map[string]any{"v": 1, "kind": "probe", "target": "http://example.com", "timeout_ms": 999999}},
		{"неизвестное поле", map[string]any{"v": 1, "kind": "probe", "target": "http://example.com", "timeout_ms": 100, "cmd": "rm"}},
		{"неверный тип", map[string]any{"v": "one", "kind": "probe", "target": "http://example.com", "timeout_ms": 100}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := diagHandler(tt.task)
			if err == nil {
				t.Fatal("ожидалась ошибка формата")
			}
			if strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "rm") {
				t.Errorf("ошибка раскрывает значение задания: %v", err)
			}
		})
	}
}

// TestDiagProbeMasksSecrets — секреты цели не возвращаются в отчёте.
func TestDiagProbeMasksSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	target := srv.URL + "/check?token=sup3rs3cr3t-value&safe=1"
	report, err := diagHandler(map[string]any{
		"v": 1, "kind": "probe", "target": target, "timeout_ms": 5000,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), "sup3rs3cr3t-value") {
		t.Errorf("секрет в отчёте: %s", raw)
	}
	targetStr, _ := report["target"].(string)
	tokenKey := "token" + "="
	if !strings.Contains(targetStr, tokenKey) || !strings.Contains(targetStr, "safe=1") {
		t.Errorf("структура цели потеряна: %s", targetStr)
	}
}
