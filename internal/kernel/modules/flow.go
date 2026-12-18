package modules

// Проверенный план установки (M04.4/M04.5 «интерфейс планирования»):
// доверенный индекс (подпись/издатель/схема) → сверка digest предоставленных
// манифестов с индексом → каталог → решатель зависимостей. Манифесты
// предоставляются вызывающей стороной (получены по digest индекса); план
// сверяет их digest — подмена манифеста отвергается. Чистая логика без I/O.

import (
	"fmt"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// PlanFromIndex — проверенный план установки для запроса wants на хосте host:
// VerifyIndex (подпись/издатель/схема/replay), CatalogFromIndex (сверка
// digest), Resolve (зависимости/конфликты/циклы/топология).
func PlanFromIndex(roots mod.RootSet, indexRaw []byte, now int64, fetched map[string][]mod.Manifest, wants []Want, host Host) (Plan, error) {
	idx, err := mod.VerifyIndex(roots, indexRaw, now, "")
	if err != nil {
		return Plan{}, err
	}
	catalog, err := CatalogFromIndex(idx, fetched, host)
	if err != nil {
		return Plan{}, err
	}
	return Resolve(catalog, wants, host)
}

// CatalogFromIndex — каталог манифестов, сверенных с доверенным индексом: для
// записей индекса, совместимых с хостом (ОС/архитектура), находится манифест
// (ID+версия) среди предоставленных и его digest сверяется с ManifestSHA
// записи. Негативный контроль: манифест не предоставлен или digest не совпадает
// — отказ (подмена/подмена версии).
func CatalogFromIndex(idx mod.Index, fetched map[string][]mod.Manifest, host Host) (map[string][]mod.Manifest, error) {
	catalog := map[string][]mod.Manifest{}
	for _, e := range idx.Entries {
		if e.OS != host.OS || e.Arch != host.Arch {
			continue
		}
		var found *mod.Manifest
		for i := range fetched[e.ID] {
			if fetched[e.ID][i].Version == e.Version {
				found = &fetched[e.ID][i]
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("манифест %q версии %q не предоставлен", e.ID, e.Version)
		}
		digest, err := mod.ManifestDigest(*found)
		if err != nil {
			return nil, err
		}
		if digest != e.ManifestSHA {
			return nil, fmt.Errorf("манифест %q версии %q: digest не совпадает с доверенным индексом", e.ID, e.Version)
		}
		catalog[e.ID] = append(catalog[e.ID], *found)
	}
	if len(catalog) == 0 {
		return nil, fmt.Errorf("в индексе нет записей, совместимых с хостом %s/%s", host.OS, host.Arch)
	}
	return catalog, nil
}
