// Импорт подписок и ссылок.
// Классификация вставки (subscription/json/links/empty),
// лимиты байт и числа ссылок, построчные предупреждения; битая ссылка —
// предупреждение, а не исключение всего импорта.
package links

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// MaxInputBytes — предел входа (512 КБ).
	MaxInputBytes = 512 * 1024
	// MaxLinks — предел числа ссылок за один импорт.
	MaxLinks = 500
)

// NoServersError — отказ без единого разобранного сервера (пустой список не
// затирает прежние серверы).
const NoServersError = "ни одного сервера не распознано — прежние сохранены"

// supportedTransports — транспорты, которые принимает закреплённый движок
// (Xray отвергает h2/http/quic кодом 23).
var supportedTransports = map[string]bool{
	"tcp": true, "grpc": true, "ws": true, "kcp": true,
	"httpupgrade": true, "xhttp": true, "raw": true,
}

var base64Re = regexp.MustCompile(`^[A-Za-z0-9+/=_-]+$`)

// ServerEntry — сервер из разобранной ссылки (импорт).
type ServerEntry struct {
	Link     string `json:"link"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Name     string `json:"name"`
}

// InputResult — результат классификации вставки.
type InputResult struct {
	OK           bool          `json:"ok"`
	Kind         string        `json:"kind"`
	Subscription string        `json:"subscription"`
	Links        []string      `json:"links"`
	Servers      []ServerEntry `json:"servers"`
	Warnings     []string      `json:"warnings"`
	Error        string        `json:"error"`
}

func normaliseText(text string) string {
	text = strings.ReplaceAll(text, "\ufeff", "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

func truncateBytes(text string) (string, bool) {
	raw := []byte(text)
	if len(raw) <= MaxInputBytes {
		return text, false
	}
	// Обрезать по UTF-8 границе (не резать символ).
	cut := raw[:MaxInputBytes]
	for len(cut) > 0 && !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	return string(cut), true
}

func subscriptionURL(text string) string {
	line := strings.TrimSpace(text)
	if line == "" {
		return ""
	}
	for _, ch := range line {
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			return ""
		}
	}
	lower := strings.ToLower(line)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return ""
	}
	u, err := url.Parse(line)
	if err != nil {
		return ""
	}
	if p := u.Port(); p != "" {
		// Порт должен быть 1–65535 (url.Parse отвергает нецелые, но не диапазон).
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	if u.Hostname() == "" {
		return ""
	}
	return line
}

func looksBase64(text string) bool {
	compact := strings.Join(strings.Fields(text), "")
	return len(compact) >= 8 && !strings.Contains(compact, "://") && base64Re.MatchString(compact)
}

func protocolOf(link string) string {
	if i := strings.Index(link, "://"); i >= 0 {
		return strings.ToLower(strings.TrimSpace(link[:i]))
	}
	return ""
}

func transportOf(p Parsed) string {
	outbound, _ := p.Outbound["streamSettings"].(map[string]any)
	if outbound == nil {
		return "tcp"
	}
	net, _ := outbound["network"].(string)
	if net == "" {
		return "tcp"
	}
	return strings.ToLower(strings.TrimSpace(net))
}

func serversFromLinks(links []string, lines []int) ([]ServerEntry, []string) {
	var servers []ServerEntry
	var warnings []string
	for position, link := range links {
		parsed, err := ParseLink(link)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", where(position, lines), err))
			continue
		}
		network := transportOf(parsed)
		if !supportedTransports[network] {
			warnings = append(warnings, fmt.Sprintf("%s: транспорт %s не поддерживается движком", where(position, lines), network))
			continue
		}
		servers = append(servers, ServerEntry{
			Link: link, Protocol: protocolOf(link), Host: parsed.Host,
			Port: parsed.Port, Name: parsed.Name,
		})
	}
	return servers, warnings
}

func where(position int, lines []int) string {
	if lines != nil && position < len(lines) && lines[position] != 0 {
		return fmt.Sprintf("строка %d", lines[position])
	}
	return fmt.Sprintf("ссылка %d", position+1)
}

func limitWarning(total int) string {
	return fmt.Sprintf("слишком много ссылок: оставлено %d из %d", MaxLinks, total)
}

func scanLines(text string) ([]string, []int, []string) {
	var links []string
	var lines []int
	var warnings []string
	seen := map[string]bool{}
	for number, raw := range strings.Split(text, "\n") {
		number++ // 1-based
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		found := LinksFromText(line)
		if len(found) > 0 {
			for _, link := range found {
				if !seen[link] {
					seen[link] = true
					links = append(links, link)
					lines = append(lines, number)
				}
			}
			continue
		}
		if strings.Contains(line, "://") {
			warnings = append(warnings, fmt.Sprintf("строка %d: протокол %s не поддерживается", number, protocolOf(line)))
		} else {
			warnings = append(warnings, fmt.Sprintf("строка %d не похожа на ссылку", number))
		}
	}
	return links, lines, warnings
}

func payload(kind string, links []string, servers []ServerEntry, warnings []string, errs ...string) InputResult {
	subscription := ""
	err := ""
	if len(errs) > 0 {
		err = errs[0]
	}
	if len(errs) > 1 {
		subscription = errs[1]
	}
	ok := subscription != "" || len(servers) > 0
	if !ok && err == "" && kind != "empty" {
		err = NoServersError
	}
	if links == nil {
		links = []string{}
	}
	if servers == nil {
		servers = []ServerEntry{}
	}
	if warnings == nil {
		warnings = []string{}
	}
	return InputResult{OK: ok, Kind: kind, Subscription: subscription,
		Links: links, Servers: servers, Warnings: warnings, Error: err}
}

// ParseInput классифицирует вставку и собирает ссылки/серверы без сети.
// kind: subscription (одиночная http(s)-ссылка), json (объект/массив),
// links (остальное, давшее ссылки), empty (пустой ввод).
func ParseInput(text string) InputResult {
	var warnings []string
	normalised, cut := truncateBytes(normaliseText(text))
	if cut {
		warnings = append(warnings, fmt.Sprintf("вставка больше %d КБ — остаток отброшен", MaxInputBytes/1024))
	}
	if strings.TrimSpace(normalised) == "" {
		return payload("empty", nil, nil, warnings)
	}
	if sub := subscriptionURL(normalised); sub != "" {
		return payload("subscription", nil, nil, warnings, "", sub)
	}
	stripped := strings.TrimSpace(normalised)
	// JSON проверяем до base64 и построчного разбора.
	if len(stripped) > 0 && (stripped[0] == '[' || stripped[0] == '{') {
		var data any
		if json.Unmarshal([]byte(stripped), &data) == nil && data != nil {
			links := LinksFromText(stripped)
			if len(links) > MaxLinks {
				warnings = append(warnings, limitWarning(len(links)))
				links = links[:MaxLinks]
			}
			servers, pw := serversFromLinks(links, nil)
			warnings = append(warnings, pw...)
			return payload("json", links, servers, warnings)
		}
	}
	// Тело подписки: base64 может быть разбит на строки.
	if looksBase64(stripped) {
		links := LinksFromText(normalised)
		if len(links) > 0 {
			if len(links) > MaxLinks {
				warnings = append(warnings, limitWarning(len(links)))
				links = links[:MaxLinks]
			}
			servers, pw := serversFromLinks(links, nil)
			warnings = append(warnings, pw...)
			return payload("links", links, servers, warnings)
		}
	}
	links, lines, lineWarnings := scanLines(normalised)
	warnings = append(warnings, lineWarnings...)
	if len(links) > MaxLinks {
		warnings = append(warnings, limitWarning(len(links)))
		links = links[:MaxLinks]
		if len(lines) > MaxLinks {
			lines = lines[:MaxLinks]
		}
	}
	servers, pw := serversFromLinks(links, lines)
	warnings = append(warnings, pw...)
	return payload("links", links, servers, warnings)
}

// DecodeSubscription — ссылки из тела подписки (base64/текст, нормализация
// переводов строк и BOM).
func DecodeSubscription(text string) []string {
	return LinksFromText(normaliseText(text))
}
