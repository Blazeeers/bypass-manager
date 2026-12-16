package policy

import (
	"net/url"
	"strconv"
	"strings"
)

const (
	// ProbeURL — проба живости сети (generate_204).
	ProbeURL = "https://www.gstatic.com/generate_204"
	// IsolatedError — отказ изолированного профиля: единый текст для панели,
	// API и журнала.
	IsolatedError = "изолированный профиль: системные действия запрещены"
	// ForeignProxyReason — чужой системный прокси: не наш — не трогаем вовсе.
	ForeignProxyReason = "системный прокси настроен другой программой — не трогаю"
	// ProxyMarker — метка нашего PAC и прокси.
	ProxyMarker = "bypass-tray"
)

// ProbeOK — коды ответа пробы, означающие живость.
var ProbeOK = [2]int{200, 204}

// ProxyLocalHosts — локальные адреса, на которых слушает наш прокси.
var ProxyLocalHosts = []string{"127.0.0.1", "localhost", "[::1]"}

// localHostsBare — локальные хосты без скобок: так их отдаёт urlsplit для [::1].
var localHostsBare = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}

// HasPort — есть ли в строке именно этот номер порта, а не часть другого
// числа. (RE2 не поддерживает lookbehind/lookahead — ручной обход.)
func HasPort(text string, port int) bool {
	needle := strconv.Itoa(port)
	start := 0
	for {
		i := strings.Index(text[start:], needle)
		if i < 0 {
			return false
		}
		i += start
		beforeOK := i == 0 || !isDigitByte(text[i-1])
		after := i + len(needle)
		afterOK := after >= len(text) || !isDigitByte(text[after])
		if beforeOK && afterOK {
			return true
		}
		start = i + 1
	}
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

// SplitProxyEndpoint — «http=127.0.0.1:10818» → (host, port); без порта
// второй пустой. Хост возвращается целиком и в нижнем регистре: [::1]
// сохраняет скобки, чтобы совпадать с ProxyLocalHosts.
func SplitProxyEndpoint(entry string) (string, string) {
	value := strings.TrimSpace(entry)
	if i := strings.Index(value, "="); i >= 0 {
		value = strings.TrimSpace(value[i+1:])
	}
	if strings.HasPrefix(value, "[") {
		end := strings.Index(value, "]")
		if end < 0 {
			return strings.ToLower(value), ""
		}
		host := value[:end+1]
		rest := value[end+1:]
		port := ""
		if strings.HasPrefix(rest, ":") {
			port = strings.TrimSpace(rest[1:])
		}
		return strings.ToLower(host), port
	}
	i := strings.LastIndex(value, ":")
	if i < 0 {
		return strings.ToLower(value), ""
	}
	return strings.ToLower(value[:i]), strings.TrimSpace(value[i+1:])
}

// ProxyServerIsOurs — наш ли ProxyServer: локальный порт Xray или метка
// программы. Хост сверяется целиком, а не подстрокой: 127.0.0.1.evil:10818
// и corp.local/127.0.0.1:10818 чужие, хотя содержат наш адрес.
func ProxyServerIsOurs(server string, port int) bool {
	text := strings.ToLower(strings.TrimSpace(server))
	if text == "" {
		return false
	}
	if strings.Contains(text, ProxyMarker) {
		return true
	}
	wantPort := strconv.Itoa(port)
	for _, entry := range strings.Split(text, ";") {
		host, entryPort := SplitProxyEndpoint(entry)
		if containsString(ProxyLocalHosts, host) && entryPort == wantPort {
			return true
		}
	}
	return false
}

// ProxyPacIsOurs — наш ли PAC: точный локальный адрес ПЕРВЫМ и метка в пути
// или порт Xray. Прежняя подстрока с меткой во всём URL срабатывала и на
// чужом хосте (https://corp.test/bypass-tray.pac) — и удалялся чужой
// AutoConfigURL.
func ProxyPacIsOurs(rawURL string, port int) bool {
	text := strings.ToLower(strings.TrimSpace(rawURL))
	if text == "" {
		return false
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return false
	}
	if !localHostsBare[parsed.Hostname()] {
		return false
	}
	if strings.Contains(parsed.Path, ProxyMarker) {
		return true
	}
	return HasPort(text, port)
}

func containsString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
