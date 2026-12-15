// Package recovery — восстановление после перезапуска процесса (карточка D08).
//
// Восстанавливает намерение (desired_state), журнал операций, outbox событий
// и состояние worker'ов. Прерванное обновление НЕ считается успешным
// коммитом. План детерминирован и конечен (вечных задач нет).
package recovery

import "sort"

// DesiredState — намерение: модуль → "up"/"down".
type DesiredState map[string]string

// OpRecord — запись журнала операций (ключ и статус).
type OpRecord struct {
	Key    string
	Status string // applied | pending | reconciling | conflict
}

// Фаза журнала обновления.
type UpdatePhase string

const (
	PhaseNone      UpdatePhase = ""
	PhaseChecked   UpdatePhase = "checked"
	PhaseStaged    UpdatePhase = "staged"
	PhaseVerified  UpdatePhase = "verified"
	PhaseCommitted UpdatePhase = "committed"
	PhaseAborted   UpdatePhase = "aborted"
	PhaseRollback  UpdatePhase = "rollback"
)

// Plan — восстановительный план после перезапуска.
type Plan struct {
	Start             []string // модули с намерением up (перезапуск worker'ов)
	Stop              []string // модули с намерением down
	Reconcile         []string // незавершённые операции (требуют сверки, без повторного вслепую)
	UndeliveredEvents int      // события outbox к доставке
	UpdateInterrupted bool     // обновление прервано (не успешный коммит)
	UpdateCommitted   bool     // обновление зафиксировано
}

// Reconstruct строит план из сохранённых частей: намерение, журнал операций,
// число недоставленных событий outbox и фаза обновления.
func Reconstruct(desired DesiredState, ops []OpRecord, undeliveredEvents int, updatePhase UpdatePhase) Plan {
	p := Plan{UndeliveredEvents: undeliveredEvents}
	for module, want := range desired {
		switch want {
		case "up":
			p.Start = append(p.Start, module)
		case "down":
			p.Stop = append(p.Stop, module)
		}
	}
	sort.Strings(p.Start)
	sort.Strings(p.Stop)
	for _, op := range ops {
		// Незавершённые операции — на сверку; применённые не трогаем
		// (идемпотентность: повтор завершённой операции не выполняется).
		switch op.Status {
		case "pending", "reconciling", "conflict":
			p.Reconcile = append(p.Reconcile, op.Key)
		}
	}
	sort.Strings(p.Reconcile)
	// Прерванное обновление — не успешный коммит. Коммитом считается только
	// фаза committed; любые промежуточные фазы — прерывание (сверка/откат).
	p.UpdateCommitted = updatePhase == PhaseCommitted
	p.UpdateInterrupted = updatePhase != PhaseNone && updatePhase != PhaseCommitted && updatePhase != PhaseAborted
	return p
}
