package transfer

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/secrets"
)

const (
	// FormatVersion — версия формата файла переноса.
	FormatVersion = 1
	// RoutesKey — ключ маршрутов в конфиге (отдельной секцией, в каноничном
	// виде — RoutesForExport).
	RoutesKey = "xray_routes"
)

// SecretKeys — ключи-секреты: в safe-режиме не переносятся.
var SecretKeys = []string{"xray_links", "xray_subscription"}

// SettingsFrom — настройки для файла: только известные ключи, без секретов
// в safe-режиме. Шов known_keys: схема настроек приложения — на вызывающей
// стороне; ключ RoutesKey пропускается (отдельной секцией).
func SettingsFrom(cfg map[string]any, includeSecrets bool, knownKeys []string) map[string]any {
	settings := map[string]any{}
	for _, key := range knownKeys {
		if key == RoutesKey {
			continue
		}
		if value, ok := cfg[key]; ok && (includeSecrets || PublicSetting(key, value)) {
			settings[key] = value
		}
	}
	return settings
}

// RoutesPayload — “xray_routes“ из конфига в каноничном виде:
// нормализация, затем payload (строка без сервера, объект с ним).
func RoutesPayload(cfg map[string]any) map[string]any {
	entries := routes.NormaliseRoutes(cfg)
	routesMap := make(map[string]string, len(entries))
	serversMap := make(map[string]string, len(entries))
	for _, entry := range entries {
		routesMap[entry.Domain] = entry.Route
		serversMap[entry.Domain] = entry.Server
	}
	return routes.RoutesPayload(routesMap, serversMap)
}

// RoutesForExport — правила для файла: в safe-режиме без имён серверов.
// Сервер в правиле — это доступ к нему, а не настройка маршрута.
func RoutesForExport(cfg map[string]any, includeSecrets bool) map[string]any {
	payload := RoutesPayload(cfg)
	if includeSecrets {
		return payload
	}
	result := map[string]any{}
	for name, info := range payload {
		if obj, ok := info.(map[string]any); ok {
			if PublicSetting(name, obj["route"]) {
				result[name] = obj["route"]
			}
		} else {
			if PublicSetting(name, info) {
				result[name] = info
			}
		}
	}
	return result
}

func intFromAny(value any) (int, bool) {
	switch t := value.(type) {
	case int:
		return t, true
	case float64:
		if t == float64(int64(t)) {
			return int(t), true
		}
	}
	return 0, false
}

// CoerceSetting — значение из файла в типе default (tray-семантика: списки
// настроек — списки строк). Возвращает (подходит, значение, причина отказа,
// отброшено — сколько не-СТРОК выкинуто из списка).
func CoerceSetting(value any, def any) (bool, any, string, int) {
	switch d := def.(type) {
	case bool:
		switch t := value.(type) {
		case bool:
			return true, t, "", 0
		case int:
			if t == 0 || t == 1 {
				return true, t != 0, "", 0
			}
		case float64:
			if n, ok := intFromAny(t); ok && (n == 0 || n == 1) {
				return true, n != 0, "", 0
			}
		case string:
			text := strings.ToLower(strings.TrimSpace(t))
			if text == "true" || text == "false" {
				return true, text == "true", "", 0
			}
		}
		return false, nil, "ожидалось true/false", 0
	case int:
		switch t := value.(type) {
		case bool:
			return false, nil, "ожидалось целое число", 0
		case int:
			return true, t, "", 0
		case float64:
			if n, ok := intFromAny(t); ok {
				return true, n, "", 0
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
				return true, n, "", 0
			}
		}
		return false, nil, "ожидалось целое число", 0
	case string:
		if t, ok := value.(string); ok {
			return true, t, "", 0
		}
		return false, nil, "ожидалось строковое значение", 0
	case []string, []any:
		_ = d
		list, ok := value.([]any)
		if !ok {
			return false, nil, "ожидался список строк", 0
		}
		kept := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				kept = append(kept, s)
			}
		}
		return true, kept, "", len(list) - len(kept)
	}
	return false, nil, "неизвестный тип значения", 0
}

// ModeSetting — режим маршрутизации: только известное значение, иначе
// пустая строка. normalise_routing_mode на мусоре отдаёт blocked — для
// импорта это была бы тихая подмена, поэтому неизвестное — отказ.
func ModeSetting(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	mode := config.NormaliseRoutingMode(text)
	if mode == strings.ToLower(strings.TrimSpace(text)) {
		return mode
	}
	return ""
}

// ---- omarchy ----

const (
	// MaxBytes — лимит payload переноса.
	MaxBytes = 512 * 1024
	// MaxLinks — предел числа ссылок.
	MaxLinks = 500
)

// OmarchySecretKeys — ключи-секреты omarchy: в safe-режиме не переносятся.
var OmarchySecretKeys = []string{"subscription_url", "subscription"}

// MetaKeys — служебные ключи файла, которые не переносятся как настройки.
var MetaKeys = []string{"schema"}

var linkRe = regexp.MustCompile("(?i)(?:vless|vmess|trojan|ss|ssr|hysteria2|hy2|tuic)://[^\\s\"'<>`,;]+")

// Decode — разобрать вход и посчитать его размер: (data, bytes, error).
// Размер считается по UTF-8 до разбора, поэтому огромная строка не
// превращается в дерево объектов.
func Decode(payload any) (map[string]any, int, string) {
	var raw []byte
	switch t := payload.(type) {
	case []byte:
		raw = t
	case string:
		raw = []byte(t)
	case map[string]any:
		// Размер — сериализация словаря: дороже, но лимит нужен и для
		// вызова из API.
		sizeBytes, err := json.Marshal(t)
		if err != nil {
			return nil, 0, "invalid_payload"
		}
		size := len(sizeBytes)
		if size > MaxBytes {
			return nil, size, "payload_too_large"
		}
		var out map[string]any
		if err := json.Unmarshal(sizeBytes, &out); err != nil {
			return nil, 0, "invalid_payload"
		}
		return out, size, ""
	default:
		return nil, 0, "invalid_payload"
	}
	size := len(raw)
	if size > MaxBytes {
		return nil, size, "payload_too_large"
	}
	// Сначала any: синтаксическая ошибка — invalid_json, разобралось, но не
	// объект — invalid_payload.
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, size, "invalid_json"
	}
	data, ok := parsed.(map[string]any)
	if !ok {
		return nil, size, "invalid_payload"
	}
	return data, size, ""
}

// CountLinks — сколько ссылок серверов внутри значения (рекурсивно).
func CountLinks(value any) int {
	switch t := value.(type) {
	case string:
		return len(linkRe.FindAllString(t, -1))
	case map[string]any:
		total := 0
		for _, item := range t {
			total += CountLinks(item)
		}
		return total
	case []any:
		total := 0
		for _, item := range t {
			total += CountLinks(item)
		}
		return total
	}
	return 0
}

// Coerce — привести значение из файла к типу умолчания (omarchy-семантика:
// списки переноса — списки объектов). Возвращает (подходит, значение,
// причина, отброшено — сколько не-СЛОВАРИЙ выкинуто из списка).
func Coerce(value any, def any) (bool, any, string, int) {
	switch d := def.(type) {
	case bool:
		return CoerceSetting(value, d)
	case int:
		return CoerceSetting(value, d)
	case string:
		if t, ok := value.(string); ok {
			return true, strings.TrimSpace(t), "", 0
		}
		return false, nil, "ожидалось строковое значение", 0
	case []string, []any:
		_ = d
		list, ok := value.([]any)
		if !ok {
			return false, nil, "ожидался список", 0
		}
		kept := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if obj, ok := item.(map[string]any); ok {
				kept = append(kept, obj)
			}
		}
		if len(list) > 0 && len(kept) == 0 {
			// Непустой список без единого объекта — мусор из чужого файла,
			// а не намеренное «очистить всё»; пустой [] по-прежнему очищает.
			return false, nil, "в списке нет ни одного объекта", 0
		}
		return true, kept, "", len(list) - len(kept)
	case nil:
		// None — «не задано»: любое значение подходит.
		return true, value, "", 0
	}
	return false, nil, "неизвестный тип значения", 0
}

// ProfileMap — {id: профиль} из списка.
func ProfileMap(items any) map[string]map[string]any {
	result := map[string]map[string]any{}
	list, ok := items.([]any)
	if !ok {
		return result
	}
	for _, raw := range list {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		profileID := strings.TrimSpace(strOf(item["id"]))
		if profileID != "" {
			result[profileID] = item
		}
	}
	return result
}

// RoutingSignature — домены и путь профиля в сравнимом виде: регистр и
// порядок не важны.
func RoutingSignature(profile any) ([]string, string) {
	obj, ok := profile.(map[string]any)
	if !ok {
		return []string{}, ""
	}
	domains, _ := obj["domains"].([]any)
	set := map[string]bool{}
	normalized := []string{}
	for _, item := range domains {
		if s, ok := item.(string); ok {
			key := strings.ToLower(strings.TrimSpace(s))
			if !set[key] {
				set[key] = true
				normalized = append(normalized, key)
			}
		}
	}
	sort.Strings(normalized)
	return normalized, strings.ToLower(strings.TrimSpace(strOf(obj["path"])))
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

// EnabledRoutingConflicts — включённые профили, у которых импорт меняет
// домены или путь. Менять маршруты работающего профиля — то же, что
// profile.update: сначала нужно выключить профиль. Возвращаем id.
// (Порядок: отсортирован — Go-карта не имеет порядка вставки.)
func EnabledRoutingConflicts(old, new any) []string {
	oldMap := ProfileMap(old)
	newMap := ProfileMap(new)
	var conflicts []string
	for profileID, oldProfile := range oldMap {
		if !truthy(oldProfile["enabled"]) {
			continue
		}
		newProfile, ok := newMap[profileID]
		if !ok || !truthy(newProfile["enabled"]) {
			continue
		}
		oldDomains, oldPath := RoutingSignature(oldProfile)
		newDomains, newPath := RoutingSignature(newProfile)
		if strings.Join(oldDomains, ",") != strings.Join(newDomains, ",") || oldPath != newPath {
			conflicts = append(conflicts, profileID)
		}
	}
	sort.Strings(conflicts)
	return conflicts
}

// FailReport — отчёт об отказе: ничего не записано, настройки целы.
func FailReport(error string, extra map[string]any) map[string]any {
	report := map[string]any{
		"ok":               false,
		"error":            error,
		"applied":          []string{},
		"skipped":          []string{},
		"skipped_reasons":  map[string]any{},
		"dropped":          []string{},
		"backup":           "",
		"secrets_included": false,
	}
	for key, value := range extra {
		report[key] = value
	}
	return report
}

// PublicSetting rejects the entire field rather than importing a partial object.
func PublicSetting(key string, value any) bool {
	for _, keys := range [][]string{SecretKeys, OmarchySecretKeys} {
		for _, sensitive := range keys {
			if strings.EqualFold(key, sensitive) {
				return false
			}
		}
	}
	if secrets.SensitiveKey(key) {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		for k, item := range v {
			if !PublicSetting(k, item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !PublicSetting("", item) {
				return false
			}
		}
	case string:
		return !linkRe.MatchString(v) && secrets.RedactURL(v) == v
	}
	return true
}
