package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestEvent_AttributeSet(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf)
	l.Log(context.Background(), Event{
		OperationID: "op-1", ModuleID: "mod-x", Generation: 7,
		DurationMS: 12, ResultCode: CodeOK,
	}, "diagnostics done")
	m, err := EventLine(strings.TrimSpace(buf.String()))
	if err != nil {
		t.Fatal(err)
	}
	for key := range m {
		if !AllowedAttrs[key] {
			t.Errorf("недопустимый атрибут в событии: %s", key)
		}
	}
	if m["operation_id"] != "op-1" || m["module_id"] != "mod-x" {
		t.Errorf("атрибуты события не совпадают: %v", m)
	}
	if m["result_code"] != CodeOK {
		t.Errorf("код результата: %v", m["result_code"])
	}
}

func TestMask_NestedAndURL(t *testing.T) {
	const marker = "SECRETMARKER-9f3a1c"
	dto := map[string]any{
		"name": "profile-1",
		"subscription": map[string]any{
			"url":      fmt.Sprintf("https://example.invalid/sub?token=%s&rev=2", marker),
			"password": marker,
		},
		"servers": []any{
			map[string]any{"host": "h1", "api_key": marker},
		},
	}
	masked := MaskDTO(dto).(map[string]any)
	if ScanSecrets(mustJSON(t, masked)) != nil {
		t.Errorf("секрет остался после маскирования: %s", mustJSON(t, masked))
	}
	if ScanSecrets(mustJSON(t, dto)) == nil {
		t.Error("до маскирования секрет не обнаружен")
	}
	sub := masked["subscription"].(map[string]any)
	if sub["password"] != maskedValue {
		t.Errorf("вложенное значение не скрыто: %v", sub["password"])
	}
	url := sub["url"].(string)
	if !strings.Contains(url, "token="+maskedValue) || strings.Contains(url, marker) {
		t.Errorf("URL не замаскирован: %s", url)
	}
}

func TestSafeCode_StableCodes(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, CodeOK},
		{ErrDenied, CodeDenied},
		{ErrConflict, CodeConflict},
		{context.DeadlineExceeded, CodeTimeout},
		{errors.New("внутренняя деталь зависимости: secret=abc123"), CodeInternal},
	}
	for _, c := range cases {
		if got := SafeCode(c.err); got != c.want {
			t.Errorf("SafeCode(%v) = %s, ожидалось %s", c.err, got, c.want)
		}
	}
	// Текст ошибки зависимости не должен становиться кодом.
	code := SafeCode(errors.New("secret=abc123"))
	if strings.Contains(code, "secret") || strings.Contains(code, "abc123") {
		t.Errorf("код содержит детали ошибки: %s", code)
	}
}

func TestScan_JSONAndStderr(t *testing.T) {
	const marker = "SECRETMARKER-77aa"
	jsonText := `{"error":"connection failed: password=` + marker + `"}`
	found := ScanSecrets(jsonText)
	if len(found) == 0 {
		t.Fatal("секрет в JSON не обнаружен")
	}
	// stderr дочерней программы (симуляция) — тот же скан.
	stderr := fmt.Sprintf("xray: fatal: token=%s expired\n", marker)
	if len(ScanSecrets(stderr)) == 0 {
		t.Fatal("секрет в stderr не обнаружен")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("диск заполнен") }

func TestWriteFailure_DoesNotInterrupt(t *testing.T) {
	l := New(failingWriter{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Log(context.Background(), Event{OperationID: "op-2", ResultCode: CodeInternal}, "x")
	}()
	<-done // Log не паникует и не блокируется при отказе записи
	if l.WriteErrors() == 0 {
		t.Error("отказ записи не посчитан")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
