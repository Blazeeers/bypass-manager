package policy

import (
	"math"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// ---- вердикты ----

// Verdict — итог по пунктам: fail — есть bad, warn — есть warn, иначе ok.
// Пустой отчёт — warn: «проверок не было» ничем не лучше найденной
// проблемы, а зелёный ok на пустых данных прямо врёт пользователю.
func Verdict(items []map[string]any) string {
	states := map[string]bool{}
	for _, item := range items {
		if item != nil {
			states[strAny(item["state"])] = true
		}
	}
	if len(states) == 0 {
		return "warn"
	}
	if states["bad"] {
		return "fail"
	}
	if states["warn"] {
		return "warn"
	}
	return "ok"
}

// Level — уровень здоровья отчёта: "down" если любой критичный пункт bad;
// "degraded" если любой bad или warn; иначе "ok". Пустой отчёт — "ok"
// (вердикт «не было проверок» выражает Verdict, не Level).
func Level(items []map[string]any, critical []string) string {
	down, degraded := false, false
	for _, item := range items {
		if item == nil {
			continue
		}
		state := strAny(item["state"])
		if state != "bad" && state != "warn" {
			continue
		}
		degraded = true
		if state == "bad" && containsString(critical, strAny(item["id"])) {
			down = true
		}
	}
	if down {
		return "down"
	}
	if degraded {
		return "degraded"
	}
	return "ok"
}

// HealthItem — пункт дашборда: id/заголовок/состояние/подробности/время.
func HealthItem(itemID, title, state, detail string, ms int) map[string]any {
	return map[string]any{
		"id":     itemID,
		"title":  title,
		"state":  state,
		"detail": detail,
		"ms":     ms,
	}
}

// Why — причина отказа пробы: ошибка или HTTP-код.
func Why(result map[string]any) string {
	if err := strAny(result["error"]); err != "" {
		return "нет ответа (" + err + ")"
	}
	status := strAny(result["status"])
	if status == "" {
		status = "?"
	}
	return "HTTP " + status
}

// CustomItemState — состояние своей проверки: отказ — warn, у критичной —
// bad.
func CustomItemState(record map[string]any, ok bool) string {
	if ok {
		return "ok"
	}
	if strAny(record["level"]) == "critical" {
		return "bad"
	}
	return "warn"
}

// ProxiedGroups — фактический маршрут YouTube и Discord через VPN. Флаги
// берутся из статуса ядра; старая запись состояния знает только общий
// stream: для Discord он означает резервный режим, а не включённый
// пользователем YouTube.
func ProxiedGroups(cfg, proxy map[string]any) (bool, bool) {
	mode := strAny(proxy["routing_mode"])
	if mode == "" {
		mode = strAny(cfg["routing_mode"])
	}
	if config.NormaliseRoutingMode(mode) == "all" {
		return true, true
	}
	stream := truthy(proxy["stream"])
	fallback := stream && !truthy(cfg["youtube_via_vpn"])
	youtubeProxy, hasYoutube := proxy["youtube_proxy"]
	youtube := truthy(youtubeProxy)
	if !hasYoutube {
		youtube = stream
	}
	youtube = youtube || truthy(cfg["youtube_via_vpn"])
	discordProxy, hasDiscord := proxy["discord_proxy"]
	discord := truthy(discordProxy)
	if !hasDiscord {
		discord = fallback
	}
	return youtube, discord
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		return t != ""
	default:
		return true
	}
}

// ---- нормализация health_items ----

var (
	// HealthKinds — виды проверок сервисов.
	HealthKinds = []string{"builtin", "https", "tcp"}
	// HealthVia — откуда ходить проверке.
	HealthVia = []string{"auto", "proxy", "direct"}
	// HealthLevels — уровни важности.
	HealthLevels = []string{"critical", "minor"}
	// HealthBuiltinProbes — встроенные пробы, допустимые в поле probe.
	HealthBuiltinProbes = []string{"zapret", "youtube", "discord", "deepseek",
		"telegram", "tgwsproxy", "vpn", "tun"}
	// HealthCriticalBuiltins — встроенные проверки, отказ которых критичен.
	HealthCriticalBuiltins = []string{"zapret", "youtube", "discord", "deepseek", "vpn"}
)

const (
	// HealthMaxCustom — предел своих проверок: больше — уже не дашборд.
	HealthMaxCustom      = 10
	healthTimeoutDefault = 5.0
	healthTimeoutMin     = 1.0
	healthTimeoutMax     = 15.0
)

// DefaultHealthItems — встроенные проверки в порядке дашборда. Возвращает
// новые записи: умолчания не должны делиться с конфигом.
func DefaultHealthItems() []map[string]any {
	record := func(itemID, title, level string) map[string]any {
		return map[string]any{
			"id":      itemID,
			"title":   title,
			"kind":    "builtin",
			"probe":   itemID,
			"target":  "",
			"expect":  map[string]any{},
			"via":     "auto",
			"level":   level,
			"check":   true,
			"show":    true,
			"timeout": 5,
		}
	}
	return []map[string]any{
		record("zapret", "zapret · обход DPI", "critical"),
		record("youtube", "YouTube", "critical"),
		record("discord", "Discord", "critical"),
		record("deepseek", "DeepSeek API", "critical"),
		record("telegram", "Telegram", "minor"),
		record("tgwsproxy", "tg-ws-proxy", "minor"),
		record("vpn", "VPN", "critical"),
	}
}

func healthText(value any, limit int) string {
	text := strings.TrimSpace(strAny(value))
	runes := []rune(text)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

func healthBool(value any, def bool) bool {
	switch t := value.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	}
	return def
}

func healthTimeout(value any) int {
	var seconds float64
	switch t := value.(type) {
	case float64:
		seconds = t
	case int:
		seconds = float64(t)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			seconds = healthTimeoutDefault
		} else {
			seconds = parsed
		}
	default:
		seconds = healthTimeoutDefault
	}
	seconds = math.Min(healthTimeoutMax, math.Max(healthTimeoutMin, seconds))
	// Округление до ближайшего чётного при равном расстоянии.
	return int(math.RoundToEven(seconds))
}

func healthVia(value any) string {
	via := strings.ToLower(strings.TrimSpace(strAny(value)))
	for _, allowed := range HealthVia {
		if via == allowed {
			return via
		}
	}
	return "auto"
}

func healthLevel(itemID string, value any, kind string) string {
	level := strings.ToLower(strings.TrimSpace(strAny(value)))
	for _, allowed := range HealthLevels {
		if level == allowed {
			return level
		}
	}
	if kind == "builtin" {
		if containsString(HealthCriticalBuiltins, itemID) {
			return "critical"
		}
		return "minor"
	}
	// Своя проверка по умолчанию второстепенная: один упавший сайт ещё не
	// повод красить весь обход в красный.
	return "minor"
}

func validHTTPSTarget(target string) bool {
	parsed, err := url.Parse(target)
	if err != nil {
		return false
	}
	return (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != ""
}

func validTCPTarget(target string) bool {
	i := strings.LastIndex(target, ":")
	if i < 0 || i == 0 {
		return false
	}
	number, err := strconv.Atoi(target[i+1:])
	if err != nil {
		return false
	}
	return number >= 1 && number <= 65535
}

// NormaliseExpect — ожидание ответа: код (any/2xx/число) и подстрока тела.
func NormaliseExpect(value any) map[string]any {
	expect := map[string]any{"status": "any", "contains": ""}
	obj, ok := value.(map[string]any)
	if !ok {
		return expect
	}
	// Числовой статус представлен int, «any» и «2xx» — строками.
	var status any = "any"
	switch t := obj["status"].(type) {
	case bool:
		// статус-флаг — не статус
	case float64:
		if t >= 100 && t <= 599 {
			status = int(t)
		}
	case int:
		if t >= 100 && t <= 599 {
			status = t
		}
	case string:
		text := strings.ToLower(strings.TrimSpace(t))
		if text == "any" || text == "2xx" {
			status = text
		} else if asciiDigits(text) {
			if n, err := strconv.Atoi(text); err == nil && n >= 100 && n <= 599 {
				status = n
			}
		}
	}
	expect["status"] = status
	if contains, ok := obj["contains"].(string); ok {
		runes := []rune(contains)
		if len(runes) > 200 {
			runes = runes[:200]
		}
		expect["contains"] = string(runes)
	}
	return expect
}

// NormaliseHealthItems — проверки сервисов из конфига: годные записи и
// отчёт об отброшенном. Мусор отбрасывается, а не роняет чтение конфига.
func NormaliseHealthItems(value any) ([]map[string]any, []string) {
	list, ok := value.([]any)
	if !ok {
		if value == nil {
			return DefaultHealthItems(), []string{}
		}
		return DefaultHealthItems(), []string{"health_items: ожидался список"}
	}
	var items []map[string]any
	var problems []string
	seen := map[string]bool{}
	custom := 0
	for index, raw := range list {
		index++
		record, ok := raw.(map[string]any)
		if !ok {
			problems = append(problems, "#"+strconv.Itoa(index)+": не запись")
			continue
		}
		itemID := healthText(record["id"], 64)
		title := healthText(record["title"], 80)
		if itemID == "" || title == "" {
			problems = append(problems, "#"+strconv.Itoa(index)+": нет id или title")
			continue
		}
		if seen[itemID] {
			problems = append(problems, "#"+strconv.Itoa(index)+": повтор id "+itemID)
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(strAny(record["kind"])))
		if !containsString(HealthKinds, kind) {
			problems = append(problems, "#"+strconv.Itoa(index)+" ("+itemID+"): неизвестный kind")
			continue
		}
		probe := ""
		target := ""
		if kind == "builtin" {
			probe = healthText(record["probe"], 32)
		} else {
			target = healthText(record["target"], 300)
		}
		switch kind {
		case "builtin":
			if !containsString(HealthBuiltinProbes, probe) {
				shown := probe
				if shown == "" {
					shown = "—"
				}
				problems = append(problems, "#"+strconv.Itoa(index)+" ("+itemID+"): неизвестная проба "+shown)
				continue
			}
		case "https":
			if !validHTTPSTarget(target) {
				problems = append(problems, "#"+strconv.Itoa(index)+" ("+itemID+"): битый адрес https")
				continue
			}
		case "tcp":
			if !validTCPTarget(target) {
				problems = append(problems, "#"+strconv.Itoa(index)+" ("+itemID+"): битый адрес tcp")
				continue
			}
		}
		if kind != "builtin" {
			custom++
			if custom > HealthMaxCustom {
				problems = append(problems, "#"+strconv.Itoa(index)+" ("+itemID+"): больше "+strconv.Itoa(HealthMaxCustom)+" своих проверок")
				continue
			}
		}
		// Видимость и участие в проверке — одно поле: приводим к
		// согласованности (старый конфиг мог хранить их порознь).
		flag := healthBool(record["show"], true)
		if _, hasShow := record["show"]; !hasShow {
			if _, hasCheck := record["check"]; hasCheck {
				flag = healthBool(record["check"], true)
			}
		}
		expect := map[string]any{}
		if kind == "https" {
			expect = NormaliseExpect(record["expect"])
		}
		items = append(items, map[string]any{
			"id":      itemID,
			"title":   title,
			"kind":    kind,
			"probe":   probe,
			"target":  target,
			"expect":  expect,
			"via":     healthVia(record["via"]),
			"level":   healthLevel(itemID, record["level"], kind),
			"check":   flag,
			"show":    flag,
			"timeout": healthTimeout(record["timeout"]),
		})
		seen[itemID] = true
	}
	if len(items) == 0 {
		problems = append(problems, "health_items: ни одной годной записи — взяты встроенные")
		return DefaultHealthItems(), problems
	}
	return items, problems
}

// ---- omarchy liveness ----

// LivenessChangedKeys — ключи наблюдаемого состояния: время
// (checked_wall/mono) сравнение не участвует — иначе снапшот рос бы rev на
// каждом тике из-за одного времени.
var LivenessChangedKeys = []string{
	"vpn", "vpn_reason", "vpn_confident", "vpn_mode", "vpn_tun",
	"zapret", "zapret_reason", "zapret_intent",
}

// LivenessChanged — изменилось ли наблюдаемое состояние.
func LivenessChanged(previous, current map[string]any) bool {
	if previous == nil {
		return true
	}
	for _, key := range LivenessChangedKeys {
		if !equalAny(previous[key], current[key]) {
			return true
		}
	}
	return false
}

func equalAny(a, b any) bool {
	return reflect.DeepEqual(a, b)
}
