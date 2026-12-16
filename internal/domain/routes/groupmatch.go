// Выбор узлов для группы по имени (регрессия N09, карточка Q4-P04):
// имя с символами шаблона (?, *) сопоставляется как шаблон, иначе — как
// префикс. Результат отсортирован и детерминирован: один проход, без
// повторных попыток; пустое имя — явная ошибка.
package routes

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
)

// ErrEmptyGroupName — пустое имя группы.
var ErrEmptyGroupName = errors.New("имя группы пустое")

// MatchGroup выбирает узлы для имени группы: шаблон (?, *) — glob-сопоставление,
// иначе префикс. Порядок результата отсортирован (детерминизм при любом
// порядке входа). Шаблон с ошибкой синтаксиса — явная ошибка.
func MatchGroup(group string, nodes []string) ([]string, error) {
	if strings.TrimSpace(group) == "" {
		return nil, ErrEmptyGroupName
	}
	isPattern := strings.ContainsAny(group, "?*[")
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if isPattern {
			ok, err := path.Match(group, node)
			if err != nil {
				return nil, fmt.Errorf("шаблон группы %q: %w", group, err)
			}
			if ok {
				out = append(out, node)
			}
			continue
		}
		if strings.HasPrefix(node, group) {
			out = append(out, node)
		}
	}
	sort.Strings(out)
	return out, nil
}
