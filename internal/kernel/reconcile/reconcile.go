// Package reconcile — согласование факта и намерения (карточка H04):
// матрица desired × observed для каждого ресурса; Unknown не приравнивается
// к stopped; предыдущее значение и установленное приложением значение
// сохраняются; при внешнем изменении фиксируется конфликт (без перезаписи
// при восстановлении); границы ожидания переходных состояний.
package reconcile

import "fmt"

// Desired — намерение (что должно быть).
type Desired int

const (
	DesiredUnknown Desired = iota
	DesiredUp
	DesiredDown
)

// Observed — наблюдение (что есть). ObservedForeign — ресурс принадлежит
// другой программе: не трогаем (владение, H01).
type Observed int

const (
	ObservedUnknown Observed = iota
	ObservedStopped
	ObservedStarting
	ObservedReady
	ObservedStopping
	ObservedFailed
	ObservedDegraded
	ObservedForeign
)

func (d Desired) String() string {
	switch d {
	case DesiredUp:
		return "up"
	case DesiredDown:
		return "down"
	}
	return "unknown"
}

func (o Observed) String() string {
	switch o {
	case ObservedStopped:
		return "stopped"
	case ObservedStarting:
		return "starting"
	case ObservedReady:
		return "ready"
	case ObservedStopping:
		return "stopping"
	case ObservedFailed:
		return "failed"
	case ObservedDegraded:
		return "degraded"
	case ObservedForeign:
		return "foreign"
	}
	return "unknown"
}

// Действия согласования.
const (
	ActionNone     = "none"     // намерение уже выполнено
	ActionStart    = "start"    // поднять ресурс
	ActionStop     = "stop"     // остановить ресурс
	ActionRestart  = "restart"  // перезапустить (после отказа)
	ActionWait     = "wait"     // переходное состояние/неизвестно — ждать границу
	ActionConflict = "conflict" // внешнее изменение/чужой ресурс — не трогать
)

// Decision — решение согласования (детерминировано по матрице).
type Decision struct {
	Action   string
	Conflict bool
	Reason   string
}

// Decide — клетка матрицы desired × observed. Unknown не приравнивается к
// stopped: при неизвестном наблюдении — wait (не запускать вслепую).
// Чужой ресурс — конфликт (владение); переходные состояния — wait с границей.
func Decide(desired Desired, observed Observed) Decision {
	if observed == ObservedForeign {
		return Decision{ActionConflict, true, "ресурс принадлежит другой программе — не трогаю"}
	}
	if desired == DesiredUnknown {
		return Decision{ActionNone, false, "намерение неизвестно — действие не требуется"}
	}
	switch desired {
	case DesiredUp:
		switch observed {
		case ObservedStopped:
			return Decision{ActionStart, false, "намерение up, наблюдение stopped"}
		case ObservedReady:
			return Decision{ActionNone, false, "намерение выполнено"}
		case ObservedFailed:
			return Decision{ActionRestart, false, "отказ — перезапуск (§3.1: failed → starting)"}
		case ObservedDegraded:
			return Decision{ActionRestart, false, "деградация — перезапуск"}
		case ObservedStarting, ObservedStopping, ObservedUnknown:
			return Decision{ActionWait, false, "переходное/неизвестное состояние — ждать границу"}
		}
	case DesiredDown:
		switch observed {
		case ObservedStopped:
			return Decision{ActionNone, false, "намерение выполнено"}
		case ObservedReady, ObservedStarting:
			return Decision{ActionStop, false, "намерение down, ресурс работает"}
		case ObservedStopping, ObservedFailed, ObservedDegraded, ObservedUnknown:
			return Decision{ActionWait, false, "переходное/неизвестное состояние — ждать границу"}
		}
	}
	return Decision{ActionNone, false, "нет решения"}
}

// Record — сохранённое значение ресурса: намерение, установленное
// приложением, последнее собственное наблюдение и текущее наблюдение.
type Record struct {
	Desired  Desired
	AppSet   Desired  // установленное приложением значение
	Previous Observed // последнее собственное наблюдение (для возврата)
	Observed Observed
	Conflict bool
}

// Reconciler — согласование по ресурсам: внешнее изменение фиксируется как
// конфликт и НЕ перезаписывается при восстановлении; возврат сверяет
// фактическое значение с последним собственным.
type Reconciler struct {
	records map[string]Record
}

// NewReconciler — согласование (пустое состояние).
func NewReconciler() *Reconciler { return &Reconciler{records: map[string]Record{}} }

// SetDesired — приложение устанавливает намерение (сохраняется как AppSet).
func (r *Reconciler) SetDesired(resource string, desired Desired) Decision {
	rec := r.records[resource]
	rec.AppSet = desired
	rec.Desired = desired
	r.records[resource] = rec
	return Decide(desired, rec.Observed)
}

// Observe — наблюдение факта: внешнее изменение (отличное от последнего
// собственного) фиксирует конфликт без перезаписи; возврат — решение и
// признак конфликта.
func (r *Reconciler) Observe(resource string, observed Observed) (Decision, bool) {
	rec := r.records[resource]
	external := rec.Previous != ObservedUnknown && rec.Previous != observed && !rec.Conflict
	if external {
		rec.Conflict = true
	}
	rec.Observed = observed
	if !rec.Conflict {
		rec.Previous = observed
	}
	r.records[resource] = rec
	decision := Decide(rec.Desired, observed)
	if rec.Conflict {
		decision = Decision{ActionConflict, true,
			fmt.Sprintf("внешнее изменение: было %s, стало %s — не перезаписываю", rec.Previous, observed)}
	}
	return decision, rec.Conflict
}

// Recover — восстановление: сверка фактического значения с последним
// собственным; при конфликте — безопасная инструкция, без перезаписи.
func (r *Reconciler) Recover(resource string) (Decision, bool) {
	rec, ok := r.records[resource]
	if !ok {
		return Decision{ActionNone, false, "ресурс не согласовывался"}, false
	}
	if rec.Conflict {
		return Decision{ActionConflict, true,
			"конфликт зафиксирован: восстановление только с подтверждением владельца"}, true
	}
	return Decide(rec.Desired, rec.Observed), false
}

// Conflict — зафиксирован ли конфликт по ресурсу.
func (r *Reconciler) Conflict(resource string) bool {
	rec, ok := r.records[resource]
	return ok && rec.Conflict
}
