// Package migration — чистые преобразования миграции данных (карточка F03).
//
// Перенос core/domain/migrate.py (атомы omavpn 4.1.2): truthy/asInt/asFloat/
// jsonNorm/normDomain/countEntries/routeOverrides/normaliseAutoUpdateComponents/
// migrateAutoUpdate. Логика побайтово та же; публичные имена без _-префикса.
package migration

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// truthyStrings — строковые формы истины в старых файлах.
var truthyStrings = map[string]bool{"1": true, "true": true, "yes": true, "on": true, "да": true}

// Truthy — значение старого файла как bool (bool/число/строка «1/true/yes/on/да»).
func Truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case string:
		return truthyStrings[strings.ToLower(strings.TrimSpace(v))]
	}
	return false
}

// AsInt — целое со значением по умолчанию при ошибке.
func AsInt(value any, def int) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// AsFloat — вещественное со значением по умолчанию при ошибке.
func AsFloat(value any, def float64) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return def
}

// JSONNorm — нормализованный JSON (сравнение «изменилось ли содержимое»):
// ключи отсортированы, компактные разделители, без ASCII-экранирования.
func JSONNorm(value any) string {
	b, err := json.Marshal(value) // Go сортирует ключи map и не экранирует не-ASCII
	if err != nil {
		return ""
	}
	return string(b)
}

// NormDomain — домен: регистр нижний, завершающие точки сняты.
func NormDomain(value any) string {
	s := ""
	switch v := value.(type) {
	case string:
		s = v
	}
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), ".")
}

// CountEntries — строк-записей в direct-списке (без пустых и комментариев).
func CountEntries(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		entry := strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		if entry != "" {
			count++
		}
	}
	return count
}

// RouteOverrides — старый route_overrides.json → список записей routes.overrides
// (строковое значение → {"path": value}; не-объекты и неизвестные пути — заметка
// и пропуск; сортировка по домену).
func RouteOverrides(raw any, notes *[]string) []map[string]any {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	var result []map[string]any
	for domain, value := range m {
		name := NormDomain(domain)
		if name == "" {
			continue
		}
		if s, isStr := value.(string); isStr {
			value = map[string]any{"path": s}
		}
		v, isObj := value.(map[string]any)
		if !isObj {
			if notes != nil {
				*notes = append(*notes, "route_overrides.json: запись "+name+" не объект — пропущена")
			}
			continue
		}
		path := strings.ToLower(strings.TrimSpace(strOf(v["path"])))
		if path != "direct" && path != "proxy" {
			if notes != nil {
				*notes = append(*notes, "route_overrides.json: у "+name+" неизвестный путь '"+path+"' — пропущена")
			}
			continue
		}
		result = append(result, map[string]any{
			"domain": name,
			"path":   path,
			"reason": strings.TrimSpace(strOf(v["reason"])),
			"since":  AsInt(v["ts"], 0),
		})
	}
	sort.Slice(result, func(i, j int) bool {
		return strOf(result[i]["domain"]) < strOf(result[j]["domain"])
	})
	return result
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return JSONNorm(v)
}

// NormaliseAutoUpdateComponents — автообновление компонентов: мусор выключает,
// а не включает (строки «1»/«true» включают).
func NormaliseAutoUpdateComponents(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case float64:
		return v != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s == "1" || s == "true"
	}
	return false
}

// MigrateAutoUpdate — правило §12.1 для auto_update_components:
// (значение, заметка). already_migrated — выбор пользователя не перетирается;
// ключа нет — новый дефолт False; сохранено true (неразличимо со старым
// дефолтом) — переключение на «проверка + явное подтверждение» с заметкой;
// сохранено false — сохраняется как есть.
func MigrateAutoUpdate(raw any, present, alreadyMigrated bool) (bool, string) {
	if alreadyMigrated {
		return NormaliseAutoUpdateComponents(raw), ""
	}
	if !present {
		return false, ""
	}
	if NormaliseAutoUpdateComponents(raw) {
		return false, "auto_update_components: сохранённое значение неразличимо со старым " +
			"дефолтом (true) — установка переведена на «проверка + явное подтверждение»"
	}
	return false, ""
}
