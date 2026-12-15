// Package secrets — маскирование секретов (карточка F02): ссылки серверов,
// адрес подписки и структурные ключи.
//
// Модуль чистый: без файлов, сети и глобального состояния. Схему ссылки, хост
// и имя сервера сохраняются — журнал остаётся читаемым; маскируется только
// секрет. Секреты не печатаются в журнал/ошибки/экспорт/диагностику.
//
// Ограничение RE2 при проверке свободного текста. Шаблоны с обратными
// ссылками и проверками контекста не поддерживаются, поэтому
// redact_text покрывает ссылки и UUID. Маскирование
// subscription=/param=/base64-блоков в свободном тексте — follow-up.
package secrets

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// Mask — чем заменяется секрет (многоточие не входит в base64, не ломает JSON).
const Mask = "…"

const (
	secretMinLen      = 20 // строка маскируется, даже без цифр
	secretDigitMinLen = 8  // с этой длины — только если есть цифра
)

var (
	uuidRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	// Символьный класс содержит backtick — интерпретированная строка (не raw).
	linkRe = regexp.MustCompile("(?i)(vless|vmess|trojan|shadowsocks|socks5|socks|ss|ssr|hysteria2|hy2|tuic)://([^\\s\"'<>`,;]+)")
)

var secretQuery = map[string]bool{
	"pbk": true, "sid": true, "spx": true, "password": true, "passwd": true,
	"pswd": true, "psk": true, "publickey": true, "privatekey": true,
	"shortid": true, "uuid": true, "auth": true, "token": true, "secret": true,
	"key": true, "obfspassword": true, "obfs": true,
}

var secretKeys = map[string]bool{
	"uuid": true, "password": true, "passwd": true, "pass": true, "pswd": true,
	"psk": true, "publickey": true, "privatekey": true, "shortid": true,
	"pbk": true, "sid": true, "spx": true, "obfspassword": true,
	"subscriptionurl": true, "subscription": true, "apikey": true,
	"accesstoken": true, "refreshtoken": true, "bearer": true, "session": true,
	"cookie": true,
}

var ambiguousKeys = map[string]bool{
	"id": true, "key": true, "auth": true, "token": true, "secret": true,
}

// normKey — имя ключа без регистра и разделителей (publicKey → publickey).
func normKey(key any) string {
	s, _ := key.(string)
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r == '-' || r == '_' || r == ' ' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// looksSecret — похоже ли значение на секрет (числа/флаги/nil — нет; UUID —
// всегда; длинная строка ≥ secretMinLen — да; ≥ secretDigitMinLen с цифрой — да).
func looksSecret(value any) bool {
	var text string
	switch v := value.(type) {
	case nil, bool:
		return false
	case int, int64, float64:
		return false
	case string:
		text = v
	default:
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if uuidRe.MatchString(text) && len(text) == 36 {
		return true
	}
	if len(text) >= secretMinLen {
		return true
	}
	if len(text) >= secretDigitMinLen {
		for _, r := range text {
			if r >= '0' && r <= '9' {
				return true
			}
		}
	}
	return false
}

func b64Text(value string) string {
	raw := strings.Join(strings.Fields(value), "")
	if raw == "" {
		return ""
	}
	raw = strings.NewReplacer("-", "+", "_", "/").Replace(raw)
	for len(raw)%4 != 0 {
		raw += "="
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return ""
	}
	return string(data)
}

func jsonFromB64(body string) map[string]any {
	var data map[string]any
	if err := json.Unmarshal([]byte(b64Text(body)), &data); err != nil {
		return nil
	}
	return data
}

func splitFragment(body string) (string, string) {
	if i := strings.Index(body, "#"); i >= 0 {
		return body[:i], body[i+1:]
	}
	return body, ""
}

func maskQuery(query string) string {
	if query == "" {
		return query
	}
	parts := strings.Split(query, "&")
	for i, part := range parts {
		key, value, found := strings.Cut(part, "=")
		if found && value != "" && secretQuery[normKey(key)] {
			parts[i] = key + "=" + Mask
		}
	}
	return strings.Join(parts, "&")
}

func redactGeneric(scheme, body, fragment string) string {
	rest := body
	query := ""
	if i := strings.Index(rest, "?"); i >= 0 {
		rest, query = rest[:i], rest[i+1:]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		host := rest[i+1:]
		rest = Mask + "@" + host
	}
	out := scheme + "://" + rest
	if query != "" {
		out += "?" + maskQuery(query)
	}
	if fragment != "" {
		out += "#" + fragment
	}
	return out
}

func redactVMess(body, fragment string) string {
	if data := jsonFromB64(body); data != nil {
		host := strings.TrimSpace(strOf(data["add"]))
		port := strings.TrimSpace(strOf(data["port"]))
		name := strings.TrimSpace(strOf(data["ps"]))
		if name == "" {
			name = fragment
		}
		tail := ""
		if host != "" {
			tail = "@" + host
			if port != "" {
				tail += ":" + port
			}
		}
		if name != "" {
			tail += "#" + name
		}
		return "vmess://" + Mask + tail
	}
	if i := strings.LastIndex(body, "@"); i >= 0 {
		return "vmess://" + Mask + "@" + body[i+1:] + fragSuffix(fragment)
	}
	return "vmess://" + Mask + fragSuffix(fragment)
}

func fragSuffix(fragment string) string {
	if fragment != "" {
		return "#" + fragment
	}
	return ""
}

func redactSS(body, fragment string) string {
	location := ""
	if i := strings.LastIndex(body, "@"); i >= 0 {
		location = body[i+1:]
	} else {
		decoded := b64Text(body)
		if i := strings.LastIndex(decoded, "@"); i >= 0 {
			location = decoded[i+1:]
		}
	}
	if location == "" {
		return "ss://" + Mask
	}
	rest, query, _ := strings.Cut(location, "?")
	out := "ss://" + Mask + "@" + rest
	if query != "" {
		out += "?" + maskQuery(query)
	}
	return out + fragSuffix(fragment)
}

// RedactLink — маскирует секреты одной ссылки: схема, хост и имя остаются.
func RedactLink(link string) string {
	text := strings.TrimSpace(link)
	if !strings.Contains(text, "://") {
		return RedactText(text)
	}
	scheme, body := text[:strings.Index(text, "://")], text[strings.Index(text, "://")+3:]
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	body, fragment := splitFragment(body)
	switch scheme {
	case "vmess":
		return redactVMess(body, fragment)
	case "ss":
		return redactSS(body, fragment)
	case "ssr":
		return scheme + "://" + Mask
	default:
		return redactGeneric(scheme, body, fragment)
	}
}

// RedactURL маскирует секреты http/https-ссылки: scheme, хост, путь и
// нечувствительные параметры сохраняются; маскируются userinfo и секретные
// параметры запроса. Непарсящая строка — целиком Mask. Прочие схемы —
// RedactText.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return Mask
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return RedactText(raw)
	}
	if u.User != nil {
		u.User = url.User(Mask)
	}
	if u.RawQuery != "" {
		u.RawQuery = maskQuery(u.RawQuery)
	}
	return u.String()
}

// RedactText — маскирует секреты в произвольной строке: ссылки (RedactLink)
// и UUID. Идемпотентна. (subscription=/param=/base64-блоки — follow-up: RE2
// не поддерживает backreference/lookbehind из эталона.)
func RedactText(text string) string {
	if text == "" {
		return text
	}
	result := linkRe.ReplaceAllStringFunc(text, func(m string) string {
		scheme := strings.ToLower(m[:strings.Index(m, "://")])
		body := m[strings.Index(m, "://")+3:]
		return RedactLink(scheme + "://" + body)
	})
	result = uuidRe.ReplaceAllString(result, Mask)
	return result
}

func strOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		return ""
	}
}

func scalar(v any) bool {
	switch v.(type) {
	case string, int, int64, float64:
		return true
	}
	return false
}

// RedactObj — рекурсивно маскирует секреты в dict/list по ключу и значению;
// структура сохраняется; циклические структуры обходятся (по указателю).
func RedactObj(obj any) any {
	return redact(obj, map[uintptr]any{})
}

func redact(obj any, seen map[uintptr]any) any {
	switch v := obj.(type) {
	case map[string]any:
		ptr := reflect.ValueOf(v).Pointer()
		if masked, ok := seen[ptr]; ok {
			return masked
		}
		out := map[string]any{}
		seen[ptr] = out
		for key, value := range v {
			if scalar(value) && value != nil {
				name := normKey(key)
				if secretKeys[name] {
					out[key] = Mask
					continue
				}
				if ambiguousKeys[name] {
					if looksSecret(value) {
						out[key] = Mask
					} else {
						out[key] = value
					}
					continue
				}
			}
			out[key] = redact(value, seen)
		}
		return out
	case []any:
		ptr := reflect.ValueOf(v).Pointer()
		if masked, ok := seen[ptr]; ok {
			return masked
		}
		out := make([]any, len(v))
		seen[ptr] = out
		for i, item := range v {
			out[i] = redact(item, seen)
		}
		return out
	default:
		// Эталон: строка → redact_text (маскировка ссылок/UUID внутри);
		// прочие скаляры (числа, флаги, nil) — без изменений.
		if s, ok := obj.(string); ok {
			return RedactText(s)
		}
		return obj
	}
}

// SensitiveKey also covers containers whose children would otherwise look public.
func SensitiveKey(k string) bool {
	name := normKey(k)
	return secretKeys[name] || secretQuery[name] || name == "authorization" || name == "accesskey" || name == "credential" || name == "credentials" || strings.HasSuffix(name, "token") || strings.HasSuffix(name, "secret") || strings.HasSuffix(name, "password") || strings.HasSuffix(name, "apikey")
}
