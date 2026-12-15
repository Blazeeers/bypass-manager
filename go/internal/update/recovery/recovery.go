// Package recovery — восстановление установки (карточка I05): для каждой
// клетки «журнал × активная сборка × доступный резерв × схема данных» —
// продолжение, возврат или read-only восстановление. Решение детерминировано
// и конечно; повторное восстановление из той же точки даёт тот же итог.
package recovery

import (
	"fmt"

	"github.com/Blazeeers/bypass-manager/go/internal/update/install"
)

// Действия восстановления.
const (
	ActionContinue = "continue" // продолжать с активной сборкой
	ActionRollback = "rollback" // возврат к резервной копии
	ActionReadonly = "readonly" // read-only: сохранить доказательства, не переключать
	ActionFresh    = "fresh"    // чистая установка (журнал пуст, сборки нет)
)

// State — состояние установки на момент восстановления: журнал фаз,
// активная сборка, доступный резерв и схема данных (считанные из файлов,
// без сохранённого состояния памяти — восстановление новым процессом).
type State struct {
	Journal         []install.Record
	ActiveBuild     string // "" — активной сборки нет (авария на switched)
	Backup          string // "" — резервной копии нет
	Schema          int    // схема данных установки
	SchemaSupported int    // поддерживаемая схема
}

// Decision — решение восстановления (детерминировано по входу).
type Decision struct {
	Action string
	Reason string
}

// Decide — клетка матрицы: журнал × активная сборка × резерв × схема.
//
// Прерванное обновление НЕ считается успешным коммитом: только фаза
// committed — коммит; всё остальное — прерывание (резерв → возврат,
// без резерва → read-only с сохранением доказательств).
func Decide(s State) Decision {
	schemaOK := s.Schema <= s.SchemaSupported
	last, hasJournal := lastRecord(s.Journal)
	if !hasJournal {
		switch {
		case s.ActiveBuild == "":
			return Decision{ActionFresh, "журнал пуст, активной сборки нет — чистая установка"}
		case !schemaOK:
			return Decision{ActionReadonly, "схема данных новее поддерживаемой — read-only"}
		default:
			return Decision{ActionContinue, "журнал пуст, сборка активна — штатная работа"}
		}
	}
	if last.Phase == install.PhaseCommitted {
		if !schemaOK {
			if s.Backup != "" {
				return Decision{ActionRollback,
					fmt.Sprintf("коммит %s: схема несовместима, резерв доступен", last.Version)}
			}
			return Decision{ActionReadonly,
				fmt.Sprintf("коммит %s: схема несовместима, резерва нет — сохранить доказательства", last.Version)}
		}
		return Decision{ActionContinue, fmt.Sprintf("обновление %s завершено — продолжение", last.Version)}
	}
	// Прерванная установка (любая фаза до committed).
	if s.Backup != "" && schemaOK {
		return Decision{ActionRollback,
			fmt.Sprintf("установка прервана на фазе %s: возврат к резервной копии", last.Phase)}
	}
	return Decision{ActionReadonly,
		fmt.Sprintf("установка прервана на фазе %s: резерва нет — сохранить доказательства, не переключать", last.Phase)}
}

func lastRecord(journal []install.Record) (install.Record, bool) {
	if len(journal) == 0 {
		return install.Record{}, false
	}
	return journal[len(journal)-1], true
}
