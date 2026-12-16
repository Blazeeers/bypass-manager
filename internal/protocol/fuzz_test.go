package protocol

import (
	"bytes"
	"strings"
	"testing"
)

// FuzzFrame — приёмка C01: произвольная нарезка байтов не должна ронять
// разбор (паника = сбой всего демона, а не ошибка в пределах соединения).
func FuzzFrame(f *testing.F) {
	seeds := [][]byte{
		[]byte("{\"jsonrpc\":\"2.0\",\"method\":\"core.hello\",\"id\":1}\n"),
		[]byte("{\"a\":1}\n{\"b\":2}\n"),
		[]byte("{\"a\":1,\"a\":2}\n"),
		[]byte("\xff\xfe\n"),
		[]byte("}\n"),
		[]byte("{\"a\":[1,2,{\"b\":3}]}\n"),
		[]byte(strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\n"),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := NewMessageReader()
		msgs := r.Feed(data)
		if r.Overflowed() {
			if after := r.Feed([]byte("x\n")); len(after) != 0 {
				t.Fatal("после переполнения feed должен возвращать пусто")
			}
			return
		}
		for _, m := range msgs {
			// Разбор не паникует; ошибка допустима и ограничена сообщением.
			_, _ = ParseMessage(m)
		}
		// Повторный feed остатка стабилен (не паникует).
		_ = r.Feed(nil)
	})
}

// collectFrames склеивает сообщения из чанков (имитация поставки частями)
// в каноническую строку: сообщения в порядке arrivals, по одному на строку.
func collectFrames(chunks ...string) string {
	r := NewMessageReader()
	var out bytes.Buffer
	for _, c := range chunks {
		for _, m := range r.Feed([]byte(c)) {
			out.Write(m)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// TestFrameSlicing — приёмка C01: разрезать поток на каждой позиции и
// склеить; набор сообщений не зависит от нарезки. Покрывает границы
// размера, дубли ключей, ошибочные типы, EOF и невалидный UTF-8.
func TestFrameSlicing(t *testing.T) {
	frames := []string{
		"{\"a\":1}\n{\"b\":2}\n",
		"{\"x\":{\"k\":1,\"k\":2}}\n",
		"{\"a\":1}\n",
		"\xff\xfe\n",
		"{\"a\":1",      // EOF: неполный кадр
		"{\"a\":NaN}\n", // ошибочный тип
		strings.Repeat("{\"q\":", 33) + "1" + strings.Repeat("}", 33) + "\n", // глубина
	}
	for _, frame := range frames {
		whole := collectFrames(frame)
		for cut := 0; cut <= len(frame); cut++ {
			split := collectFrames(frame[:cut], frame[cut:])
			if split != whole {
				t.Fatalf("нарезка на %d изменила результат:\nwhole=%q\nsplit=%q", cut, whole, split)
			}
		}
	}
}

// TestFrameSizeBoundary — граница размера: кадр ровно лимита принимается,
// кадр за лимитом ставит overflowed (разрыв соединения).
func TestFrameSizeBoundary(t *testing.T) {
	const limit = 16
	// JSON `{"x":"<body>"}` имеет длину 8+len(body); с LF ровно limit.
	body := strings.Repeat("a", limit-9)
	frame := "{\"x\":\"" + body + "\"}\n"
	if len(frame) != limit {
		t.Fatalf("длина кадра %d, хотим %d", len(frame), limit)
	}
	r := &MessageReader{limit: limit}
	got := r.Feed([]byte(frame))
	if len(got) != 1 || r.Overflowed() {
		t.Fatalf("кадр ровно лимита: got=%q overflowed=%v", got, r.Overflowed())
	}
	// Кадр за лимитом: строка на limit байт + LF => len(line)+1 > limit.
	r2 := &MessageReader{limit: limit}
	over := "{\"x\":\"" + strings.Repeat("a", limit-8) + "\"}\n"
	r2.Feed([]byte(over))
	if !r2.Overflowed() {
		t.Fatal("кадр за лимитом должен ставить overflowed")
	}
}
