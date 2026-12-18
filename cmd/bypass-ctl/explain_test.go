package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func explainText(out map[string]any) (string, string) {
	exp, _ := out["explanation"].(string)
	next, _ := out["next_action"].(string)
	return exp, next
}

func TestExplainUnknownAndPending(t *testing.T) {
	u := explainOperation(map[string]any{"operation_id": "op-unknown", "status": "unknown", "result": nil})
	if u["auto_retry"] != false || u["status"] != "unknown" {
		t.Fatalf("unknown result = %v", u)
	}
	exp, next := explainText(u)
	if !strings.Contains(exp, "не найдена") || next == "" || !strings.Contains(next, "не предлагается") {
		t.Errorf("unknown explanation=%q next=%q", exp, next)
	}
	if _, has := u["method"]; has {
		t.Errorf("method не должен добавляться без записи: %v", u)
	}

	p := explainOperation(map[string]any{"operation_id": "op-pending", "method": "connection.start", "status": "pending", "result": nil})
	if p["auto_retry"] != false || p["status"] != "pending" || p["result"] != nil {
		t.Fatalf("pending result = %v", p)
	}
	exp, next = explainText(p)
	if !strings.Contains(exp, "неизвест") || !strings.Contains(exp, "UNKNOWN") || !strings.Contains(next, "не повторяйте") {
		t.Errorf("pending explanation=%q next=%q", exp, next)
	}
}

func TestExplainFailedReasons(t *testing.T) {
	codes := []struct {
		code     string
		expPart  string
		nextPart string
	}{
		{"WORKER_RESTART_FAILED", "перезапустить", "worker"},
		{"WORKER_READY_TIMEOUT", "Ready", "ресурсы"},
		{"WORKER_START_CANCELLED", "отменён", "connection.start"},
		{"EXECUTOR_START_FAILED", "исполнитель", "компоненты"},
		{"EXECUTOR_STOP_FAILED", "остановку", "не повторяйте"},
		{"PANIC_DISABLED", "аварийная остановка", "panic.resume"},
	}
	nextByCode := map[string]string{}
	for _, tc := range codes {
		rec := map[string]any{
			"operation_id": "op-" + tc.code,
			"method":       "connection.start",
			"status":       "failed",
			"result": map[string]any{
				"reason_code": tc.code,
				// Сырая строка записи не должна попадать в вывод (INV-005).
				"reason": "безопасная причина " + tc.code,
			},
		}
		out := explainOperation(rec)
		if out["auto_retry"] != false {
			t.Errorf("%s: auto_retry = %v", tc.code, out["auto_retry"])
		}
		exp, next := explainText(out)
		if !strings.Contains(exp, tc.code) || !strings.Contains(exp, tc.expPart) {
			t.Errorf("%s: explanation=%q", tc.code, exp)
		}
		if !strings.Contains(next, tc.nextPart) {
			t.Errorf("%s: next_action=%q", tc.code, next)
		}
		if strings.Contains(exp, "безопасная причина "+tc.code) {
			t.Errorf("%s: сырой reason попал в пояснение: %q", tc.code, exp)
		}
		nextByCode[tc.code] = next
	}
	if nextByCode["WORKER_RESTART_FAILED"] == nextByCode["WORKER_READY_TIMEOUT"] {
		t.Errorf("next_action для WORKER_RESTART_FAILED и WORKER_READY_TIMEOUT должны различаться: %q", nextByCode["WORKER_RESTART_FAILED"])
	}
	if nextByCode["WORKER_RESTART_FAILED"] == "" || nextByCode["WORKER_READY_TIMEOUT"] == "" {
		t.Error("пустой next_action")
	}
}

func TestExplainDoubleFailure(t *testing.T) {
	// journal_error/state_error — безопасные категории; сырые строки записи
	// (включая недоверенные) в вывод не попадают (INV-005).
	out := explainOperation(map[string]any{
		"operation_id": "op-double", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code":   "WORKER_RESTART_FAILED",
			"reason":        "не удалось перезапустить worker",
			"journal_error": "сырой текст журнала: SECRET",
			"state_error":   "сырой текст состояния: SECRET",
		},
	})
	if out["auto_retry"] != false {
		t.Errorf("auto_retry = %v", out["auto_retry"])
	}
	exp, next := explainText(out)
	for _, want := range []string{"двойной сбой", "WORKER_RESTART_FAILED", "отказ записи журнала", "отказ записи состояния"} {
		if !strings.Contains(exp, want) {
			t.Errorf("explanation не содержит %q: %q", want, exp)
		}
	}
	for _, want := range []string{"отказ записи журнала", "отказ записи состояния", "OUTCOME_UNKNOWN", "новый operation_id"} {
		if !strings.Contains(next, want) {
			t.Errorf("next_action не содержит %q: %q", want, next)
		}
	}
	if strings.Contains(exp, "SECRET") || strings.Contains(next, "SECRET") {
		t.Errorf("сырые строки журнала/состояния в текстах: %q %q", exp, next)
	}
	if !strings.Contains(next, "после сверки") {
		t.Errorf("next_action без указания сверки: %q", next)
	}
}

func TestExplainCompletedAndOldFailed(t *testing.T) {
	done := explainOperation(map[string]any{
		"operation_id": "op-start", "method": "connection.start", "status": "completed",
		"result": map[string]any{"status": "running", "generation": 1},
	})
	if done["auto_retry"] != false {
		t.Errorf("auto_retry = %v", done["auto_retry"])
	}
	exp, next := explainText(done)
	if !strings.Contains(exp, "завершена") || !strings.Contains(next, "readiness.session") {
		t.Errorf("completed explanation=%q next=%q", exp, next)
	}

	old := explainOperation(map[string]any{
		"operation_id": "op-old", "method": "connection.start", "status": "failed",
		"result": map[string]any{"status": "degraded", "reason": "старый текст"},
	})
	if old["auto_retry"] != false {
		t.Errorf("auto_retry = %v", old["auto_retry"])
	}
	exp, next = explainText(old)
	if !strings.Contains(exp, "неизвестна") || strings.Contains(next, "повторите") {
		t.Errorf("old failed explanation=%q next=%q", exp, next)
	}
}

func TestExplainNoSecretsInTexts(t *testing.T) {
	const secret = "SEC" + "RET-RAW-TOKEN-DO-NOT-PRINT"
	out := explainOperation(map[string]any{
		"operation_id": "op-secret", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"reason_code": "WORKER_RESTART_FAILED",
			"reason":      "не удалось перезапустить worker",
			"raw_error":   "spawn failed: " + secret,
			"nested":      map[string]any{"detail": secret},
		},
	})
	exp, next := explainText(out)
	if strings.Contains(exp, secret) || strings.Contains(next, secret) {
		t.Errorf("секрет попал в тексты: explanation=%q next_action=%q", exp, next)
	}
	// A4: result формируется по списку полей метода — системные строки и
	// вложенные произвольные объекты не копируются.
	res, _ := out["result"].(map[string]any)
	if _, has := res["raw_error"]; has {
		t.Errorf("raw_error скопирован в result: %v", out["result"])
	}
	if _, has := res["nested"]; has {
		t.Errorf("nested скопирован в result: %v", out["result"])
	}
	if res["reason_code"] != "WORKER_RESTART_FAILED" {
		t.Errorf("в result нет безопасного поля reason_code: %v", out["result"])
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("секрет попал в вывод: %s", raw)
	}
}

func TestExplainArgsAndDaemonDown(t *testing.T) {
	for _, args := range [][]string{
		{"explain"},
		{"explain", "-data-dir", "x"},
		{"explain", "-operation-id", "op"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitArgs {
			t.Errorf("args=%v: код %d, хотим %d (stderr %q)", args, code, exitArgs, errb.String())
		}
	}
	var out, errb bytes.Buffer
	code := run([]string{"explain", "-data-dir", t.TempDir(), "-operation-id", "op"}, &out, &errb)
	if code != exitDaemonDown {
		t.Fatalf("explain при недоступном демоне: код %d, хотим %d (stderr %q)", code, exitDaemonDown, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("машинный результат при отказе должен быть пуст: %q", out.String())
	}
}
