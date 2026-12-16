package protocol

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// MessageReader — накопитель входящих байт в полные строки-сообщения
// (одно сообщение = один JSON-объект UTF-8 с завершающим LF).
//
// Overflowed ставится, когда сообщение (с разделителем) не укладывается в
// лимит: диспетчер по этому признаку разрывает соединение. После
// переполнения Feed больше ничего не возвращает.
type MessageReader struct {
	pending    [][]byte
	buf        []byte
	limit      int
	overflowed bool
}

// NewMessageReader создаёт накопитель с лимитом по умолчанию.
func NewMessageReader() *MessageReader {
	return &MessageReader{limit: MaxMessageBytes}
}

// Feed добавляет байты и возвращает все полные сообщения (без LF).
func (r *MessageReader) Feed(data []byte) [][]byte {
	if r.overflowed {
		return nil
	}
	r.buf = append(r.buf, data...)
	var messages [][]byte
	for {
		idx := bytes.IndexByte(r.buf, '\n')
		if idx < 0 {
			break
		}
		line := r.buf[:idx]
		r.buf = r.buf[idx+1:]
		if len(line)+1 > r.limit {
			r.overflowed = true
			return nil
		}
		messages = append(messages, line)
	}
	// Неполное сообщение уже не влезает в лимит — дальше только разрыв.
	if len(r.buf)+1 > r.limit {
		r.overflowed = true
		return nil
	}
	return messages
}

// Next возвращает ровно один кадр, сохраняя остаток пакета для следующего вызова.
// Для одного потока используйте либо Next, либо Feed.
func (r *MessageReader) Next(read func(int) ([]byte, error)) ([]byte, bool) {
	for len(r.pending) == 0 {
		chunk, err := read(4096)
		if len(chunk) == 0 || err != nil {
			return nil, false
		}
		r.pending = r.Feed(chunk)
		if r.overflowed {
			return nil, false
		}
	}
	line := r.pending[0]
	r.pending = r.pending[1:]
	return line, true
}

// Overflowed сообщает, что превышен лимит сообщения.
func (r *MessageReader) Overflowed() bool { return r.overflowed }

// maxContainerDepth — максимальная вложенность '['/'{' с учётом строк и
// экранирования (считаем до разбора).
func maxContainerDepth(text []byte) int {
	depth, deepest := 0, 0
	inString, escape := false, false
	for _, ch := range text {
		if inString {
			if escape {
				escape = false
			} else if ch == '\\' {
				escape = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '[', '{':
			depth++
			if depth > deepest {
				deepest = depth
			}
		case ']', '}':
			depth--
		}
	}
	return deepest
}

// scanDuplicateKeys — однократный проход с контролем грамматики: дубли
// ключей объектов и максимальная глубина. Стек контейнеров различает
// объекты и массивы: строки внутри массива — значения, а не ключи
// объемлющего объекта (иначе элемент массива, совпавший с именем поля
// ответа, давал ложный PARSE_ERROR «дублирующий ключ»). Строковые литералы
// со скобками не считаются. Возвращает ошибку дубля или nil.
func scanDuplicateKeys(text []byte) *Error {
	type container struct {
		isObject bool
		keys     map[string]bool
	}
	var stack []container
	expectKey := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch ch {
		case '"':
			if expectKey && len(stack) > 0 && stack[len(stack)-1].isObject {
				// Ключ объекта: находим конец строки с учётом экранирования.
				j := i + 1
				for j < len(text) {
					if text[j] == '\\' {
						j += 2
						continue
					}
					if text[j] == '"' {
						break
					}
					j++
				}
				if j >= len(text) {
					return ParseError("битая строка в разборе")
				}
				key, err := unescapeJSONString(text[i : j+1])
				if err != nil {
					return err
				}
				top := &stack[len(stack)-1]
				if top.keys[key] {
					return ParseError("дублирующий ключ: " + key)
				}
				top.keys[key] = true
				expectKey = false
				i = j
				continue
			}
			// Значение-строка: пропускаем до конца.
			j := i + 1
			for j < len(text) {
				if text[j] == '\\' {
					j += 2
					continue
				}
				if text[j] == '"' {
					break
				}
				j++
			}
			if j >= len(text) {
				return ParseError("битая строка в разборе")
			}
			i = j
		case '{':
			stack = append(stack, container{isObject: true, keys: map[string]bool{}})
			expectKey = true
		case '[':
			stack = append(stack, container{isObject: false})
			expectKey = false
		case '}':
			if len(stack) == 0 || !stack[len(stack)-1].isObject {
				return ParseError("несбалансированный '}': нет открывающего объекта")
			}
			stack = stack[:len(stack)-1]
			expectKey = false
		case ']':
			if len(stack) == 0 || stack[len(stack)-1].isObject {
				return ParseError("несбалансированный ']': нет открывающего массива")
			}
			stack = stack[:len(stack)-1]
			expectKey = false
		case ',':
			expectKey = len(stack) > 0 && stack[len(stack)-1].isObject
		case ':':
			expectKey = false
		}
	}
	return nil
}

// unescapeJSONString разворачивает JSON-строку (для сравнения ключей).
func unescapeJSONString(raw []byte) (string, *Error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", ParseError("битая строка в разборе: " + err.Error())
	}
	return s, nil
}

// ParseMessage разбирает одно сообщение (байты без завершающего LF) в
// объект. Строгий разбор: не-UTF-8, битый JSON, дубли ключей,
// NaN/Infinity, превышение вложенности, не-объект — ошибка.
func ParseMessage(raw []byte) (map[string]any, *Error) {
	if !utf8.Valid(raw) {
		return nil, ParseError("сообщение не UTF-8")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, InvalidRequest("пустое сообщение")
	}
	if maxContainerDepth(raw) > MaxDepth {
		return nil, ParseError("вложенность больше 32 уровней")
	}
	if err := scanDuplicateKeys(raw); err != nil {
		return nil, err
	}
	if first := bytes.TrimSpace(raw); len(first) == 0 || first[0] != '{' {
		return nil, InvalidRequest("сообщение — не JSON-объект")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		if err == io.EOF {
			return nil, InvalidRequest("пустое сообщение")
		}
		return nil, ParseError("битый JSON: " + err.Error())
	}
	return data, nil
}

// EncodeMessage собирает сообщение: компактный JSON + завершающий LF.
// NaN/Infinity не кодируются (json.Marshal их отвергает).
func EncodeMessage(obj any) ([]byte, *Error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, InternalError("кодирование ответа: " + err.Error())
	}
	return buf.Bytes(), nil
}

// HasID — есть ли у сообщения id (запрос/ответ, а не уведомление).
func HasID(msg map[string]any) bool {
	id, ok := msg["id"]
	return ok && id != nil
}
