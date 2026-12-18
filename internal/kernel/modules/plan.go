// Package modules — детерминированное планирование установки модулей
// (M04.5). Решатель формирует план до записи: выбирает совместимые манифесты,
// разрешает зависимости (capability → поставщик), проверяет конфликты и
// циклы, упорядочивает запуск топологически (зависимости раньше), остановка —
// в обратном порядке. Чистая логика без I/O; каталог и хост внедряются.
package modules

import (
	"fmt"
	"sort"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// Host — сведения хоста для проверки совместимости.
type Host struct {
	OS      string
	Arch    string
	HostAPI int
}

// Want — желаемый модуль: ID и опциональная версия ("" — любая совместимая,
// выбирается наибольшей по числовому правилу).
type Want struct {
	ID      string
	Version string
}

// Plan — упорядоченный план: запуск (зависимости раньше) и остановка (обратно).
type Plan struct {
	StartOrder []mod.Manifest
	StopOrder  []mod.Manifest
}

// Resolve формирует детерминированный план установки. Ошибки: нет
// совместимого манифеста, нехватка зависимости, конфликт выбранных модулей,
// цикл в графе зависимостей. Совместимость: ОС/архитектура манифеста == хост,
// HostAPI хоста в диапазоне [min, max] манифеста.
func Resolve(catalog map[string][]mod.Manifest, wants []Want, host Host) (Plan, error) {
	// Индекс поставщиков: capability → ID модуля (детерминизм: минимальный ID).
	providers := map[string]string{}
	for id, manifests := range catalog {
		for _, m := range manifests {
			for _, cap := range m.Provides {
				if cur, ok := providers[cap]; !ok || id < cur {
					providers[cap] = id
				}
			}
		}
	}
	// Выбор манифеста для каждого запрошенного ID.
	selected := map[string]mod.Manifest{}
	var selectOrder []string
	for _, w := range wants {
		manifests := catalog[w.ID]
		if len(manifests) == 0 {
			return Plan{}, fmt.Errorf("модуль %q отсутствует в каталоге", w.ID)
		}
		m, err := pick(manifests, w.Version, host)
		if err != nil {
			return Plan{}, err
		}
		if _, dup := selected[m.ID]; !dup {
			selectOrder = append(selectOrder, m.ID)
		}
		selected[m.ID] = m
	}
	// Разрешение зависимостей: capability → поставщик (рекурсивно).
	for {
		added := false
		for _, m := range selectOrder {
			for _, cap := range selected[m].Requires {
				prov, ok := providers[cap]
				if !ok {
					return Plan{}, fmt.Errorf("модуль %q требует возможность %q: поставщик не найден", m, cap)
				}
				if prov == m {
					continue // сам себе поставщик — не зависимость
				}
				if _, have := selected[prov]; have {
					continue
				}
				manifests := catalog[prov]
				if len(manifests) == 0 {
					return Plan{}, fmt.Errorf("поставщик %q возможности %q отсутствует в каталоге", prov, cap)
				}
				pm, err := pick(manifests, "", host)
				if err != nil {
					return Plan{}, fmt.Errorf("поставщик %q возможности %q: %w", prov, cap, err)
				}
				selectOrder = append(selectOrder, prov)
				selected[prov] = pm
				added = true
			}
		}
		if !added {
			break
		}
	}
	// Конфликты выбранных модулей (симметрично).
	for _, m := range selectOrder {
		for _, c := range selected[m].Conflicts {
			if _, have := selected[c]; have {
				return Plan{}, fmt.Errorf("конфликт: %q и %q выбраны вместе", m, c)
			}
		}
	}
	// Топологический сортировка (детерминированная: при равенстве — меньший ID).
	order, err := topoSort(selectOrder, selected)
	if err != nil {
		return Plan{}, err
	}
	manifests := make([]mod.Manifest, 0, len(order))
	for _, id := range order {
		manifests = append(manifests, selected[id])
	}
	stop := make([]mod.Manifest, 0, len(manifests))
	for i := len(manifests) - 1; i >= 0; i-- {
		stop = append(stop, manifests[i])
	}
	return Plan{StartOrder: manifests, StopOrder: stop}, nil
}

// pick выбирает манифест: совместимый с хостом и удовлетворяющий версии
// (точная или, если не задана, наибольшая по числовому правилу).
func pick(manifests []mod.Manifest, version string, host Host) (mod.Manifest, error) {
	var compat []mod.Manifest
	for _, m := range manifests {
		if m.OS != host.OS || m.Arch != host.Arch {
			continue
		}
		if host.HostAPI < m.HostAPI.Min || host.HostAPI > m.HostAPI.Max {
			continue
		}
		compat = append(compat, m)
	}
	if len(compat) == 0 {
		return mod.Manifest{}, fmt.Errorf("нет совместимого манифеста (ОС/архитектура/host_api)")
	}
	if version != "" {
		for _, m := range compat {
			if m.Version == version {
				return m, nil
			}
		}
		return mod.Manifest{}, fmt.Errorf("версия %q не найдена среди совместимых", version)
	}
	best := compat[0]
	for _, m := range compat[1:] {
		if mod.CompareVersions(m.Version, best.Version) > 0 {
			best = m
		}
	}
	return best, nil
}

// deps — зависимости модуля (ID других выбранных модулей, которые он требует).
func depsOf(m mod.Manifest, selected map[string]mod.Manifest, providers map[string]string) []string {
	var out []string
	for _, cap := range m.Requires {
		prov, ok := providers[cap]
		if !ok || prov == m.ID {
			continue
		}
		if _, have := selected[prov]; have {
			out = append(out, prov)
		}
	}
	sort.Strings(out)
	return out
}

// topoSort — детерминированная топологическая сортировка (зависимости раньше);
// цикл — ошибка. Ребро: зависимость → зависящий (зависимость обрабатывается
// первой); при равенстве выигрывает меньший ID (детерминизм).
func topoSort(ids []string, selected map[string]mod.Manifest) ([]string, error) {
	providers := providerIndex(selected)
	indeg := map[string]int{}
	edges := map[string][]string{} // зависимость → []зависящих
	for _, id := range ids {
		indeg[id] = 0
	}
	for _, id := range ids {
		for _, d := range depsOf(selected[id], selected, providers) {
			edges[d] = append(edges[d], id)
			indeg[id]++
		}
	}
	var ready []string
	for _, id := range ids {
		if indeg[id] == 0 {
			ready = append(ready, id)
		}
	}
	var order []string
	for len(ready) > 0 {
		sort.Strings(ready)
		n := ready[0]
		ready = ready[1:]
		order = append(order, n)
		for _, e := range edges[n] {
			indeg[e]--
			if indeg[e] == 0 {
				ready = append(ready, e)
			}
		}
	}
	if len(order) != len(ids) {
		return nil, fmt.Errorf("цикл в графе зависимостей")
	}
	return order, nil
}

// providerIndex — capability → ID (из selected). Для depsOf в сортировке.
func providerIndex(selected map[string]mod.Manifest) map[string]string {
	providers := map[string]string{}
	for id, m := range selected {
		for _, cap := range m.Provides {
			if cur, ok := providers[cap]; !ok || id < cur {
				providers[cap] = id
			}
		}
	}
	return providers
}
