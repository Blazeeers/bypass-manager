package protocol

import (
	"math"
	"strings"
	"testing"
)

func TestMessageReaderFeeds(t *testing.T) {
	r := NewMessageReader()
	got := r.Feed([]byte("{\"a\":1}\n{\"b\":"))
	if len(got) != 1 || string(got[0]) != `{"a":1}` {
		t.Fatalf("первый feed = %q, хотим {\"a\":1}", got)
	}
	got = r.Feed([]byte("2}\n{\"c\":3}\n"))
	if len(got) != 2 || string(got[0]) != `{"b":2}` || string(got[1]) != `{"c":3}` {
		t.Fatalf("второй feed = %q, хотим два сообщения", got)
	}
	if r.Overflowed() {
		t.Fatal("overflowed не должен ставиться")
	}
}

func TestMessageReaderOverflow(t *testing.T) {
	r := &MessageReader{limit: 8}
	got := r.Feed([]byte("12345678\n"))
	if len(got) != 0 || !r.Overflowed() {
		t.Fatalf("limit=8: got=%q overflowed=%v, хотим разрыв", got, r.Overflowed())
	}
	if after := r.Feed([]byte("x\n")); len(after) != 0 {
		t.Fatal("после переполнения feed должен возвращать пусто")
	}
}

func TestParseMessageRejects(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		kind ErrorKind
	}{
		{"не UTF-8", "\xff\xfe", KindParseError},
		{"пустое", "   ", KindInvalidRequest},
		{"битый JSON", "{", KindParseError},
		{"не объект", "[1,2]", KindInvalidRequest},
		{"дубль ключа", `{"a":1,"a":2}`, KindParseError},
		{"дубль ключа вложенный", `{"x":{"k":1,"k":2}}`, KindParseError},
		{"NaN", `{"a":NaN}`, KindParseError},
		{"Infinity", `{"a":Infinity}`, KindParseError},
		{"глубина > 32", strings.Repeat("[", 33) + strings.Repeat("]", 33), KindParseError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ipcErr := ParseMessage([]byte(tt.raw))
			if ipcErr == nil {
				t.Fatalf("ожидали ошибку kind=%s", tt.kind)
			}
			if ipcErr.Kind != tt.kind {
				t.Errorf("kind = %s, хотим %s (%v)", ipcErr.Kind, tt.kind, ipcErr)
			}
		})
	}
}

func TestParseMessageAccepts(t *testing.T) {
	msg, ipcErr := ParseMessage([]byte(`{"jsonrpc":"2.0","method":"core.hello","id":1}`))
	if ipcErr != nil {
		t.Fatalf("неожиданная ошибка: %v", ipcErr)
	}
	if msg["method"] != "core.hello" {
		t.Errorf("method = %v", msg["method"])
	}
	// Глубина ровно 32 (объекты) — допустима.
	deep := strings.Repeat(`{"a":`, 32) + "1" + strings.Repeat("}", 32)
	if _, ipcErr := ParseMessage([]byte(deep)); ipcErr != nil {
		t.Errorf("глубина 32 должна приниматься: %v", ipcErr)
	}
	// Скобки внутри строк не считаются вложенностью.
	if _, ipcErr := ParseMessage([]byte(`{"a":"[[["}`)); ipcErr != nil {
		t.Errorf("скобки в строке не должны влиять: %v", ipcErr)
	}
}

func TestEncodeMessage(t *testing.T) {
	raw, ipcErr := EncodeMessage(map[string]any{"a": 1, "b": "привет"})
	if ipcErr != nil {
		t.Fatalf("ошибка: %v", ipcErr)
	}
	if string(raw) != "{\"a\":1,\"b\":\"привет\"}\n" {
		t.Errorf("encode = %q", raw)
	}
	// HTML-символы не экранируются (ensure_ascii=False в эталоне).
	raw, ipcErr = EncodeMessage(map[string]any{"a": "<b>&"})
	if ipcErr != nil {
		t.Fatalf("ошибка: %v", ipcErr)
	}
	if !strings.Contains(string(raw), "<b>&") {
		t.Errorf("HTML-экранирование не отключено: %q", raw)
	}
	// NaN не кодируется.
	if _, ipcErr = EncodeMessage(map[string]any{"a": math.NaN()}); ipcErr == nil {
		t.Fatal("NaN должен отвергаться")
	}
}

func TestHasID(t *testing.T) {
	msg, _ := ParseMessage([]byte(`{"jsonrpc":"2.0","method":"m","id":null}`))
	if HasID(msg) {
		t.Error("id=null — не запрос")
	}
	msg, _ = ParseMessage([]byte(`{"jsonrpc":"2.0","method":"m"}`))
	if HasID(msg) {
		t.Error("без id — не запрос")
	}
}

func TestValidateRequestEnvelope(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		ok   bool
	}{
		{"полный запрос", `{"jsonrpc":"2.0","method":"core.hello","id":1}`, true},
		{"params объект", `{"jsonrpc":"2.0","method":"m","id":"x","params":{"a":1}}`, true},
		{"без id (уведомление)", `{"jsonrpc":"2.0","method":"m"}`, true},
		{"jsonrpc не 2.0", `{"jsonrpc":"1.0","method":"m"}`, false},
		{"method не строка", `{"jsonrpc":"2.0","method":1}`, false},
		{"id — булево", `{"jsonrpc":"2.0","method":"m","id":true}`, false},
		{"params не объект", `{"jsonrpc":"2.0","method":"m","params":[1]}`, false},
		{"лишнее поле", `{"jsonrpc":"2.0","method":"m","extra":1}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, ipcErr := ParseMessage([]byte(tt.raw))
			if ipcErr != nil {
				t.Fatalf("parse: %v", ipcErr)
			}
			err := ValidateRequestEnvelope(msg)
			if tt.ok && err != nil {
				t.Errorf("ожидали успех, получили %v", err)
			}
			if !tt.ok && err == nil {
				t.Error("ожидали ошибку")
			}
		})
	}
}

func TestErrorCodesMirror(t *testing.T) {
	// Коды из Python-эталона (protocol.py ERROR_CODES).
	want := map[ErrorKind]int{
		KindAPIIncompatible: -32001, KindBusy: -32002, KindStaleRevision: -32003,
		KindPermissionDenied: -32004, KindResyncRequired: -32005,
		KindOperationConflict: -32006, KindOutcomeUnknown: -32007,
		KindUpdateInProgress: -32008, KindDataIncompatible: -32009,
		KindVerifyFailed: -32010, KindFeatureUnavailable: -32011,
		KindResponseTooLarge: -32012,
	}
	for kind, code := range want {
		if got := ErrorCodes[kind]; got != code {
			t.Errorf("код %s = %d, хотим %d", kind, got, code)
		}
		if back := KindByCode[code]; back != kind {
			t.Errorf("обратный код %d = %s, хотим %s", code, back, kind)
		}
	}
}
