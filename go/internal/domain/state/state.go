// Package state — чистые переходы состояний ядра (карточка D01).
//
// Домен: без файлов, часов ОС, процессов и побочных эффектов. Время и
// входные данные передаются явно. Reduce — чистая функция: новый снимок и
// список эффектов, входные map/slice не изменяются (никаких общих ссылок).
package state

// Типизированные идентификаторы (отдельные именованные типы).
type (
	// ModuleId — идентификатор модуля ядра.
	ModuleId string
	// ProfileId — идентификатор профиля.
	ProfileId string
	// OperationId — идентификатор операции (устойчивый ключ мутации).
	OperationId string
	// Revision — ревизия изменяемой сущности (монотонная).
	Revision int64
	// Generation — поколение ресурса (инкремент при аварийной остановке).
	Generation int64
)

// DesiredState — намерение (что должно быть).
type DesiredState int

// Намерения; нулевое значение — Unknown.
const (
	DesiredUnknown DesiredState = iota
	DesiredUp
	DesiredDown
	DesiredDegraded
)

// ObservedState — наблюдаемое состояние (что есть).
type ObservedState int

// Наблюдаемые состояния; нулевое значение — Unknown. Переходы §3.1:
// Unloaded → Starting → Ready → Stopping → Unloaded; из Starting/Ready
// возможен Failed; после лимита попыток — Degraded.
const (
	ObservedUnknown ObservedState = iota
	ObservedUnloaded
	ObservedStarting
	ObservedReady
	ObservedStopping
	ObservedFailed
	ObservedDegraded
)

// EventType — тип события.
type EventType int

const (
	EventUnknown          EventType = iota
	EventDesiredChanged             // изменение намерения
	EventObservedChanged            // изменение наблюдения (в т.ч. поздний результат)
	EventGenerationBumped           // инкремент поколения (аварийная остановка)
)

// Event — событие состояния: поколение, ресурс, версия наблюдения.
type Event struct {
	Type       EventType
	Generation Generation
	Module     ModuleId
	Profile    ProfileId
	Desired    DesiredState
	Observed   ObservedState
	Version    Revision
}

// Effect — требуемое действие (для оркестрации; домен не исполняет).
type Effect string

// Эффекты.
const (
	EffectNone    Effect = ""
	EffectStart   Effect = "start"
	EffectStop    Effect = "stop"
	EffectRestart Effect = "restart"
)

// ModuleState — состояние модуля в снимке.
type ModuleState struct {
	Desired    DesiredState
	Observed   ObservedState
	Generation Generation
	Version    Revision
}

// Snapshot — снимок состояния (неизменяемый Reduce'ом вход).
type Snapshot struct {
	Generation Generation
	Modules    map[ModuleId]ModuleState
}

// clone — глубокая копия снимка (Reduce не изменяет вход).
func (s Snapshot) clone() Snapshot {
	out := Snapshot{Generation: s.Generation, Modules: make(map[ModuleId]ModuleState, len(s.Modules))}
	for k, v := range s.Modules {
		out.Modules[k] = v
	}
	return out
}

// Reduce — чистый переход: новый снимок и эффекты. События с поколением
// ниже текущего игнорируются (поколение не откатывается). Повтор события
// идемпотентен: эффекты отражают разность намерение/наблюдение.
func Reduce(s Snapshot, e Event) (Snapshot, []Effect) {
	// Устаревшее событие (прошлое поколение) — игнор, состояние не откатить.
	if e.Generation < s.Generation {
		return s, []Effect{EffectNone}
	}
	next := s.clone()
	if e.Generation > next.Generation {
		next.Generation = e.Generation
	}
	if e.Module == "" {
		return next, []Effect{EffectNone}
	}
	ms := next.Modules[e.Module]
	if ms.Generation == 0 {
		ms.Generation = next.Generation
	}
	changed := false
	if e.Type == EventDesiredChanged && e.Desired != ms.Desired {
		ms.Desired = e.Desired
		changed = true
	}
	if e.Type == EventObservedChanged && e.Observed != ms.Observed {
		ms.Observed = e.Observed
		changed = true
	}
	if e.Type == EventGenerationBumped {
		ms.Generation = e.Generation
		changed = true
	}
	if changed {
		if e.Version != 0 {
			ms.Version = e.Version
		} else {
			ms.Version++
		}
	}
	next.Modules[e.Module] = ms
	return next, effects(ms)
}

// effects — требуемое действие по разности намерение/наблюдение (идемпотентно).
func effects(ms ModuleState) []Effect {
	switch {
	case ms.Desired == DesiredUp && ms.Observed == ObservedUnloaded:
		return []Effect{EffectStart}
	case ms.Desired == DesiredDown && (ms.Observed == ObservedReady || ms.Observed == ObservedStarting):
		return []Effect{EffectStop}
	case ms.Desired == DesiredDegraded:
		return []Effect{EffectRestart}
	default:
		return []Effect{EffectNone}
	}
}

// Allowed — допустим ли переход наблюдения из from в to (§3.1).
func Allowed(from, to ObservedState) bool {
	switch from {
	case ObservedUnknown:
		return to == ObservedUnloaded || to == ObservedStarting || to == ObservedFailed
	case ObservedUnloaded:
		return to == ObservedStarting || to == ObservedUnloaded
	case ObservedStarting:
		return to == ObservedReady || to == ObservedFailed || to == ObservedUnloaded
	case ObservedReady:
		return to == ObservedStopping || to == ObservedFailed || to == ObservedUnloaded
	case ObservedStopping:
		return to == ObservedUnloaded || to == ObservedFailed
	case ObservedFailed:
		return to == ObservedStarting || to == ObservedUnloaded || to == ObservedDegraded
	case ObservedDegraded:
		return to == ObservedStarting || to == ObservedUnloaded
	}
	return false
}
