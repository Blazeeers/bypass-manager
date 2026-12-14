// Package links — парсеры ссылок VPN (карточка E02): vless, vmess, trojan,
// ss, socks. Перенос поведения Python-эталопа (core/domain/links/parsing.py);
// контракт вывода — fixtures/legacy/expected (A05).
//
// Функции не делают I/O и не логируют: ошибка — error с русским текстом;
// саму ссылку не печатаем (в ней пароль/id). Секреты не попадают в вывод.
package links

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// SupportedSchemes — поддерживаемые схемы ссылок.
var SupportedSchemes = []string{"vless", "vmess", "trojan", "ss", "shadowsocks", "socks", "socks5"}

// ShareLinkUnsupported — схемы, которые ядро сознательно не разбирает.
var ShareLinkUnsupported = map[string]bool{
	"hysteria2": true, "hy2": true, "hysteria": true, "tuic": true,
	"wireguard": true, "wg": true,
}

// schemePrefixes — схемы для разделителя ссылок (после запятой/; начинается
// новая ссылка). RE2 Go не поддерживает lookahead, поэтому разделитель —
// ручной (splitLinks), семантика как у Python-эталопа.
var schemePrefixes = []string{"shadowsocks://", "socks5://", "socks://", "vless://", "vmess://", "trojan://", "ss://"}

func hasSchemePrefix(s string) bool {
	lower := strings.ToLower(s)
	for _, p := range schemePrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// splitLinks режет строку по запятым/точкам с запятой, перед которыми
// (после пробелов) начинается новая ссылка со схемой.
func splitLinks(line string) []string {
	var out []string
	var cur strings.Builder
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if c == ',' || c == ';' {
			j := i + 1
			for j < len(runes) && (runes[j] == ' ' || runes[j] == '\t') {
				j++
			}
			if hasSchemePrefix(string(runes[j:])) {
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteRune(c)
	}
	out = append(out, cur.String())
	return out
}

// Parsed — результат разбора ссылки (дескриптор сервера + outbound).
type Parsed struct {
	Name     string         `json:"name"`
	Host     string         `json:"host"`
	Port     int            `json:"port"`
	Outbound map[string]any `json:"outbound"`
	Link     string         `json:"link"`
}

// b64Text мягко декодирует base64 (urlsafe, без выравнивания; мусор → "").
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
	return string(data) // utf-8 replace-семантика Python не критична для ссылок
}

func alpnValues(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// linkPort: нет порта → default; неверный → ошибка; допустимы целые 1–65535.
func linkPort(u *url.URL, def int, proto string) (int, error) {
	ps := u.Port()
	if ps == "" {
		return def, nil
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		return 0, fmt.Errorf("неверный порт в ссылке %s", proto)
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("неверный порт в ссылке %s: допустимы целые 1–65535", proto)
	}
	return port, nil
}

func username(u *url.URL) string {
	if u.User == nil {
		return ""
	}
	return u.User.Username()
}

func password(u *url.URL) string {
	if u.User == nil {
		return ""
	}
	p, _ := u.User.Password()
	return p
}

func queryString(u *url.URL) map[string]string {
	out := map[string]string{}
	for k, v := range u.Query() {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// addMonolithTransport — аддитивные транспорты омальшн поверх ядерного стрима
// (httpupgrade/xhttp/http/tcp-header, алиас h2→http); правила ядра wins.
func addMonolithTransport(stream map[string]any, transport string, params map[string]string, addressHost string) {
	net := strings.ToLower(strings.TrimSpace(transport))
	if net == "" {
		net = "tcp"
	}
	if net == "h2" {
		net = "http"
		stream["network"] = net
	}
	path := params["path"]
	if path == "" {
		path = "/"
	}
	sni := params["sni"]
	if sni == "" {
		sni = params["peer"]
	}
	if sni == "" {
		sni = addressHost
	}
	hdrHost := params["host"]
	if hdrHost == "" {
		hdrHost = sni
	}
	switch net {
	case "httpupgrade":
		hu := map[string]any{"path": path}
		if hdrHost != "" {
			hu["host"] = hdrHost
		}
		stream["httpupgradeSettings"] = hu
	case "xhttp":
		xs := map[string]any{"path": path}
		if hdrHost != "" {
			xs["host"] = hdrHost
		}
		if params["mode"] != "" {
			xs["mode"] = params["mode"]
		}
		stream["xhttpSettings"] = xs
	case "http":
		hs := map[string]any{}
		if path != "" {
			hs["path"] = path
		}
		if hdrHost != "" {
			hs["host"] = []string{hdrHost}
		}
		stream["httpSettings"] = hs
	case "tcp":
		if params["headertype"] == "http" || params["headertype"] == "1" {
			stream["tcpSettings"] = map[string]any{"header": map[string]any{
				"type": "http",
				"request": map[string]any{
					"path":    []string{path},
					"headers": map[string]any{"Host": []string{hdrHost}},
				},
			}}
		}
	}
}

// ParseVLESS разбирает vless:// в дескриптор и outbound.
func ParseVLESS(link string) (Parsed, error) {
	u, err := url.Parse(link)
	if err != nil {
		return Parsed{}, fmt.Errorf("vless: битая ссылка")
	}
	host := u.Hostname()
	if host == "" {
		return Parsed{}, fmt.Errorf("vless: в ссылке нет адреса сервера")
	}
	userID := username(u)
	if userID == "" {
		return Parsed{}, fmt.Errorf("vless: в ссылке нет идентификатора (id)")
	}
	query := queryString(u)
	name := u.Fragment
	if name == "" {
		name = host
	}
	port, err := linkPort(u, 443, "vless")
	if err != nil {
		return Parsed{}, err
	}
	transport := query["type"]
	if transport == "" {
		transport = "tcp"
	}
	security := query["security"]
	if security == "" {
		security = "none"
	}
	stream := map[string]any{"network": transport, "security": security}
	if security == "reality" {
		stream["realitySettings"] = map[string]any{
			"serverName": query["sni"], "fingerprint": orDefault(query["fp"], "chrome"),
			"publicKey": query["pbk"], "shortId": query["sid"],
		}
	} else if security == "tls" {
		tls := map[string]any{
			"serverName":  orDefault(query["sni"], host),
			"fingerprint": orDefault(query["fp"], "chrome"),
		}
		if alpn := alpnValues(query["alpn"]); len(alpn) > 0 {
			tls["alpn"] = alpn
		}
		stream["tlsSettings"] = tls
	}
	if transport == "grpc" {
		stream["grpcSettings"] = map[string]any{
			"serviceName": query["serviceName"], "multiMode": query["mode"] == "multi",
		}
	} else if transport == "ws" {
		ws := map[string]any{"path": orDefault(query["path"], "/")}
		if query["host"] != "" {
			ws["headers"] = map[string]any{"Host": query["host"]}
		}
		stream["wsSettings"] = ws
	}
	addMonolithTransport(stream, transport, query, host)

	flow := query["flow"]
	if flow != "" && transport != "tcp" {
		flow = "" // XTLS flow живёт только на tcp; на ws/grpc ядро конфиг отвергнет
	}
	outbound := map[string]any{
		"tag": "proxy", "protocol": "vless",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": host, "port": port,
			"users": []any{map[string]any{"id": userID, "encryption": "none", "flow": flow}},
		}}},
		"streamSettings": stream,
	}
	return Parsed{Name: name, Host: host, Port: port, Outbound: outbound, Link: link}, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// vmessPort — целый десятичный порт 1..65535 из JSON (иначе 0).
func vmessPort(raw any) int {
	switch v := raw.(type) {
	case bool:
		return 0
	case float64:
		if v == float64(int64(v)) {
			return int(v)
		}
		return 0
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0
		}
		return int(n)
	case string:
		t := strings.TrimSpace(v)
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
		return 0
	}
	return 0
}

// ParseVMESS разбирает vmess:// (base64 JSON).
func ParseVMESS(link string) (Parsed, error) {
	body := strings.TrimSpace(link)
	if i := strings.Index(body, "://"); i >= 0 {
		body = body[i+3:]
	}
	if j := strings.Index(body, "#"); j >= 0 {
		body = body[:j]
	}
	var data map[string]any
	decoded := b64Text(body)
	if err := json.Unmarshal([]byte(decoded), &data); err != nil || data == nil {
		return Parsed{}, fmt.Errorf("vmess: ссылка не декодируется")
	}
	host := strings.TrimSpace(str(data["add"]))
	port := vmessPort(data["port"])
	userID := strings.TrimSpace(str(data["id"]))
	if host == "" {
		return Parsed{}, fmt.Errorf("vmess: в ссылке нет адреса сервера")
	}
	if port <= 0 || port > 65535 {
		return Parsed{}, fmt.Errorf("vmess: неверный порт")
	}
	if userID == "" {
		return Parsed{}, fmt.Errorf("vmess: в ссылке нет id пользователя")
	}
	net := orDefault(strings.TrimSpace(str(data["net"])), "tcp")
	tls := strings.ToLower(strings.TrimSpace(str(data["tls"])))
	headerHost := strings.TrimSpace(str(data["host"]))
	path := strings.TrimSpace(str(data["path"]))
	security := "none"
	if tls == "tls" || tls == "reality" || tls == "true" || tls == "1" {
		security = "tls"
	}
	stream := map[string]any{"network": net, "security": security}
	if security == "tls" {
		serverName := orDefault(strings.TrimSpace(str(data["sni"])), orDefault(headerHost, host))
		tlsS := map[string]any{"serverName": serverName, "fingerprint": orDefault(str(data["fp"]), "chrome")}
		if alpn := alpnValues(str(data["alpn"])); len(alpn) > 0 {
			tlsS["alpn"] = alpn
		}
		stream["tlsSettings"] = tlsS
	}
	if net == "ws" {
		ws := map[string]any{"path": orDefault(path, "/")}
		if headerHost != "" {
			ws["headers"] = map[string]any{"Host": headerHost}
		}
		stream["wsSettings"] = ws
	} else if net == "grpc" {
		stream["grpcSettings"] = map[string]any{"serviceName": path}
	} else if net == "kcp" {
		stream["kcpSettings"] = map[string]any{"header": map[string]any{"type": orDefault(str(data["type"]), "none")}}
	}
	addMonolithTransport(stream, net, map[string]string{"path": path, "host": headerHost, "sni": str(data["sni"]), "fp": str(data["fp"])}, host)

	alterID := 0
	if aid := strings.TrimSpace(str(data["aid"])); aid != "" {
		if n, err := strconv.Atoi(aid); err == nil {
			alterID = n
		}
	}
	outbound := map[string]any{
		"tag": "proxy", "protocol": "vmess",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": host, "port": port,
			"users": []any{map[string]any{"id": userID, "alterId": alterID, "security": orDefault(str(data["scy"]), "auto")}},
		}}},
		"streamSettings": stream,
	}
	name := strings.TrimSpace(str(data["ps"]))
	if name == "" {
		name = host
	}
	return Parsed{Name: name, Host: host, Port: port, Outbound: outbound, Link: link}, nil
}

// ParseTrojan разбирает trojan://.
func ParseTrojan(link string) (Parsed, error) {
	u, err := url.Parse(link)
	if err != nil {
		return Parsed{}, fmt.Errorf("trojan: битая ссылка")
	}
	query := queryString(u)
	port, err := linkPort(u, 443, "trojan")
	if err != nil {
		return Parsed{}, err
	}
	host := u.Hostname()
	pass := username(u)
	if host == "" || pass == "" {
		return Parsed{}, fmt.Errorf("trojan: в ссылке нет адреса или пароля")
	}
	net := orDefault(query["type"], "tcp")
	security := orDefault(query["security"], "tls")
	stream := map[string]any{"network": net, "security": security}
	if security == "reality" {
		stream["realitySettings"] = map[string]any{
			"serverName": query["sni"], "fingerprint": orDefault(query["fp"], "chrome"),
			"publicKey": query["pbk"], "shortId": query["sid"],
		}
	} else if security == "tls" {
		tls := map[string]any{"serverName": orDefault(query["sni"], host), "fingerprint": orDefault(query["fp"], "chrome")}
		if alpn := alpnValues(query["alpn"]); len(alpn) > 0 {
			tls["alpn"] = alpn
		}
		stream["tlsSettings"] = tls
	}
	if net == "ws" {
		ws := map[string]any{"path": orDefault(query["path"], "/")}
		if query["host"] != "" {
			ws["headers"] = map[string]any{"Host": query["host"]}
		}
		stream["wsSettings"] = ws
	} else if net == "grpc" {
		stream["grpcSettings"] = map[string]any{
			"serviceName": orDefault(query["serviceName"], query["path"]),
			"multiMode":   query["mode"] == "multi",
		}
	}
	addMonolithTransport(stream, net, query, host)

	server := map[string]any{"address": host, "port": port, "password": pass}
	if flow := query["flow"]; flow != "" {
		server["flow"] = flow
	}
	outbound := map[string]any{
		"tag": "proxy", "protocol": "trojan",
		"settings":       map[string]any{"servers": []any{server}},
		"streamSettings": stream,
	}
	name := u.Fragment
	if name == "" {
		name = host
	}
	return Parsed{Name: name, Host: host, Port: port, Outbound: outbound, Link: link}, nil
}

// ssCredentials — метод и пароль Shadowsocks (открытый текст или base64).
func ssCredentials(userinfo string) (string, string, error) {
	value := userinfo
	if !strings.Contains(value, ":") {
		value = b64Text(value)
	}
	if !strings.Contains(value, ":") {
		return "", "", fmt.Errorf("ss: в ссылке нет метода и пароля")
	}
	parts := strings.SplitN(value, ":", 2)
	method := strings.TrimSpace(parts[0])
	pass := parts[1]
	if method == "" || pass == "" {
		return "", "", fmt.Errorf("ss: в ссылке нет метода и пароля")
	}
	return method, pass, nil
}

var ssPlugins = map[string]string{"obfs-local": "obfs", "v2ray-plugin": "v2ray-plugin"}

func ssPlugin(raw string) (string, string, error) {
	var pieces []string
	for _, item := range strings.Split(raw, ";") {
		if s := strings.TrimSpace(item); s != "" {
			pieces = append(pieces, s)
		}
	}
	if len(pieces) == 0 {
		return "", "", nil
	}
	source := pieces[0]
	name, ok := ssPlugins[source]
	if !ok {
		return "", "", fmt.Errorf("неподдерживаемый плагин Shadowsocks: %s", source)
	}
	var options []string
	for _, piece := range pieces[1:] {
		k, v, has := strings.Cut(piece, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if k == "obfs-host" {
			k = "host"
		}
		if has {
			options = append(options, k+"="+strings.TrimSpace(v))
		} else {
			options = append(options, k)
		}
	}
	return name, strings.Join(options, ";"), nil
}

// ParseSS разбирает ss:// в обоих видах: base64(метод:пароль)@хост и открытый текст.
func ParseSS(link string) (Parsed, error) {
	text := strings.TrimSpace(link)
	body := text
	if i := strings.Index(body, "://"); i >= 0 {
		body = body[i+3:]
	}
	name := ""
	if j := strings.Index(body, "#"); j >= 0 {
		fragment := body[j+1:]
		body = body[:j]
		name = fragment
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return Parsed{}, fmt.Errorf("ss: пустая ссылка")
	}
	queryText := ""
	var userinfo, location string
	if strings.Contains(body, "@") {
		rest := body
		if k := strings.Index(rest, "?"); k >= 0 {
			queryText = rest[k+1:]
			rest = rest[:k]
		}
		at := strings.LastIndex(rest, "@")
		userinfo = rest[:at]
		location = strings.TrimRight(rest[at+1:], "/")
	} else {
		decoded := b64Text(body)
		if !strings.Contains(decoded, "@") {
			return Parsed{}, fmt.Errorf("ss: ссылка не декодируется")
		}
		if j := strings.Index(decoded, "#"); j >= 0 {
			inner := decoded[j+1:]
			decoded = decoded[:j]
			if name == "" {
				name = inner
			}
		}
		if k := strings.Index(decoded, "?"); k >= 0 {
			queryText = decoded[k+1:]
			decoded = decoded[:k]
		}
		at := strings.LastIndex(decoded, "@")
		userinfo = decoded[:at]
		location = decoded[at+1:]
	}
	method, pass, err := ssCredentials(userinfo)
	if err != nil {
		return Parsed{}, err
	}
	addr, err := url.Parse("//" + location)
	if err != nil {
		return Parsed{}, fmt.Errorf("ss: битая ссылка")
	}
	port, err := linkPort(addr, 8388, "ss")
	if err != nil {
		return Parsed{}, err
	}
	host := addr.Hostname()
	if host == "" {
		return Parsed{}, fmt.Errorf("ss: в ссылке нет адреса сервера")
	}
	params := map[string]string{}
	if queryText != "" {
		v, _ := url.ParseQuery(queryText)
		for k, vals := range v {
			if len(vals) > 0 {
				params[k] = vals[0]
			}
		}
	}
	pluginName, pluginOpts, err := ssPlugin(params["plugin"])
	if err != nil {
		return Parsed{}, err
	}
	server := map[string]any{"address": host, "port": port, "method": method, "password": pass}
	if pluginName != "" {
		server["plugin"] = pluginName
		server["pluginOpts"] = pluginOpts
	}
	outbound := map[string]any{
		"tag": "proxy", "protocol": "shadowsocks",
		"settings": map[string]any{"servers": []any{server}},
	}
	if name == "" {
		name = host
	}
	return Parsed{Name: name, Host: host, Port: port, Outbound: outbound, Link: link}, nil
}

// ParseSocks разбирает socks:// и socks5://.
func ParseSocks(link string) (Parsed, error) {
	u, err := url.Parse(link)
	if err != nil {
		return Parsed{}, fmt.Errorf("socks: битая ссылка")
	}
	port, err := linkPort(u, 1080, "socks")
	if err != nil {
		return Parsed{}, err
	}
	host := u.Hostname()
	if host == "" {
		return Parsed{}, fmt.Errorf("socks: в ссылке нет адреса сервера")
	}
	server := map[string]any{"address": host, "port": port}
	if user := username(u); user != "" {
		server["users"] = []any{map[string]any{"user": user, "pass": password(u)}}
	}
	outbound := map[string]any{
		"tag": "proxy", "protocol": "socks",
		"settings":       map[string]any{"servers": []any{server}},
		"streamSettings": map[string]any{"network": "tcp", "security": "none"},
	}
	name := u.Fragment
	if name == "" {
		name = "socks-" + host
	}
	return Parsed{Name: name, Host: host, Port: port, Outbound: outbound, Link: link}, nil
}

// ParseLink разбирает ссылку любого поддерживаемого протокола. Схему называем
// в ошибке, но саму ссылку не печатаем (в ней пароль/id).
func ParseLink(link string) (Parsed, error) {
	text := strings.TrimSpace(link)
	scheme := ""
	if i := strings.Index(text, "://"); i >= 0 {
		scheme = strings.ToLower(text[:i])
	}
	switch scheme {
	case "vless":
		return ParseVLESS(text)
	case "vmess":
		return ParseVMESS(text)
	case "trojan":
		return ParseTrojan(text)
	case "ss", "shadowsocks":
		return ParseSS(text)
	case "socks", "socks5":
		return ParseSocks(text)
	}
	return Parsed{}, fmt.Errorf("неподдерживаемая ссылка: нужен vless, vmess, trojan, ss или socks")
}

// ParseShareLinks разбирает подписку из share-ссылок в список дескрипторов.
// Строки #/пустые/без :// пропускаются; неподдерживаемые схемы — в множество;
// если не разобрана ни одна, но неподдерживаемые есть — ошибка со списком.
func ParseShareLinks(text string) ([]Parsed, error) {
	var configs []Parsed
	unsupported := map[string]bool{}
	text = strings.ReplaceAll(text, "\r", "\n")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "://") {
			continue
		}
		scheme := strings.ToLower(line[:strings.Index(line, "://")])
		if ShareLinkUnsupported[scheme] || !isSupported(scheme) {
			unsupported[scheme] = true
			continue
		}
		p, err := ParseLink(line)
		if err != nil {
			return nil, err // ошибки парсеров пропагируются (как в монолите)
		}
		configs = append(configs, p)
	}
	if len(configs) == 0 && len(unsupported) > 0 {
		var list []string
		for s := range unsupported {
			list = append(list, s)
		}
		sortStrings(list)
		return nil, fmt.Errorf("не удалось разобрать ссылки; неподдерживаемые схемы: %s", strings.Join(list, ", "))
	}
	return configs, nil
}

func isSupported(scheme string) bool {
	for _, s := range SupportedSchemes {
		if s == scheme {
			return true
		}
	}
	return false
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// str — безопасное строковое представление значения JSON.
func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

// LinksFromText достаёт ссылки поддерживаемых протоколов из произвольного
// текста: построчный список, base64-подписка (в т.ч. закодированная дважды,
// глубина < 3), несколько ссылок в строке через разделитель. Нераспознанное
// молча отбрасывается; повторы убираются с сохранением порядка; на мусор
// исключений нет. (JSON-объекты/конфиг Xray — отдельный follow-up.)
func LinksFromText(text string) []string {
	var found []string
	seen := map[string]bool{}
	var take func(block string, depth int)
	take = func(block string, depth int) {
		block = strings.ReplaceAll(block, "\ufeff", "")
		if !strings.Contains(block, "://") {
			// Рекурсия по факту удачного декодирования (base64 от base64).
			if depth < 3 {
				if decoded := b64Text(block); decoded != "" && decoded != block {
					take(decoded, depth+1)
				}
			}
			return
		}
		for _, raw := range strings.Split(block, "\n") {
			line := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "[]\","))
			if line == "" {
				continue
			}
			if !strings.Contains(line, "://") {
				if depth < 3 {
					if decoded := b64Text(line); decoded != "" && decoded != line {
						take(decoded, depth+1)
					}
				}
				continue
			}
			for _, piece := range splitLinks(line) {
				link := strings.TrimSpace(strings.Trim(strings.TrimSpace(piece), "[]\","))
				if !strings.Contains(link, "://") {
					continue
				}
				scheme := strings.ToLower(link[:strings.Index(link, "://")])
				if isSupported(scheme) && !seen[link] {
					seen[link] = true
					found = append(found, link)
				}
			}
		}
	}
	take(strings.ReplaceAll(text, "\r", "\n"), 0)
	return found
}
