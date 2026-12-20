// Package session — чистая модель переходов состояния сеанса (PR 07,
// ADR-022): состояния, таблица переходов, нормализация, модель исходов и
// единый чистый переход Start (команда/наблюдение → состояние, намерения
// эффектов, код ответа). Пакет не выполняет I/O и не зависит от
// daemon/platform/transport/client: только чистые данные и функции.
// Значения состояний/наблюдений совпадают с контрактом поведения
// (contracts/behavior/session.json) и типами протокола для видов ответа.
package session

import (
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Состояния сеанса.
const (
	Stopped  = "stopped"
	Starting = "starting"
	Running  = "running"
	Stopping = "stopping"
	Degraded = "degraded"
	Recovery = "recovery"
)

// Наблюдения — источник факта при переходе.
const (
	ObsPending           = "pending"
	ObsSupervisorWorker  = "supervisor_worker"
	ObsWorkerUnavailable = "worker_unavailable"
	ObsClientStop        = "client_stop"
	ObsPanic             = "panic"
	ObsStartupReconcile  = "startup_reconcile"
	ObsStateOnly         = "state"
)

// transitions — таблица переходов сеанса (чистые данные; контракт поведения
// contracts/behavior/session.json). Поколение растёт только при входе в
// Starting; наблюдение фиксирует источник факта.
var transitions = map[[2]string]bool{
	{Stopped, Starting}:  true,
	{Starting, Running}:  true,
	{Starting, Degraded}: true,
	{Starting, Stopping}: true,
	{Running, Starting}:  true, // перезапуск: running -> starting -> running
	{Running, Stopping}:  true,
	{Running, Degraded}:  true,
	{Running, Stopped}:   true, // сверка старта: сеанс не пережил перезапуск
	{Degraded, Starting}: true,
	{Degraded, Stopping}: true,
	{Degraded, Stopped}:  true,
	{Stopping, Stopped}:  true,
	{Stopping, Degraded}: true,
	{Stopping, Recovery}: true, // сверка старта: незавершённая остановка
	{Starting, Recovery}: true, // сверка старта: незавершённый старт
	{Recovery, Starting}: true,
	{Recovery, Stopping}: true,
	{Recovery, Stopped}:  true,
}

// Allowed — разрешён ли переход таблицей.
func Allowed(from, to string) bool {
	return transitions[[2]string{from, to}]
}

// NormalizeState — пустое состояние равно stopped; неизвестное значение
// хранилища не выдаётся за рабочее (degraded).
func NormalizeState(status string) string {
	switch status {
	case "":
		return Stopped
	case Stopped, Starting, Running, Stopping, Degraded, Recovery:
		return status
	}
	return Degraded
}

// Outcome — чистая модель фиксации исхода операции (без I/O): статус журнала,
// состояние после фиксации, причина отказа и вид ответа (существующие типы
// протокола, без нового слоя абстракций).
type Outcome struct {
	Journal  string // pending | completed | failed
	State    string // состояние после фиксации ("" — без изменения)
	Reason   string // причина отказа (reason_code)
	Response protocol.ErrorKind
}

// StartLostResponse — исход Start: потерянный ответ. Итог фиксируется только
// журналом (pending); состояние не меняется — требуется сверка.
func StartLostResponse() Outcome {
	return Outcome{Journal: "pending", Response: protocol.KindOutcomeUnknown}
}

// StartPreEffect — исход Start: отказ до эффекта. Фиксируется причиной
// отказа; состояние — degraded.
func StartPreEffect(reason string) Outcome {
	return Outcome{Journal: "failed", State: Degraded, Reason: reason, Response: protocol.KindBusy}
}

// Стабильные безопасные коды причин отказа запуска/перезапуска (единый
// источник: демон использует алиасы).
const (
	ReasonWorkerRestartFailed   = "WORKER_RESTART_FAILED"
	ReasonWorkerReadyTimeout    = "WORKER_READY_TIMEOUT"
	ReasonWorkerExitBeforeReady = "WORKER_EXIT_BEFORE_READY"
	ReasonWorkerStartCancelled  = "WORKER_START_CANCELLED"
	ReasonExecutorStartFailed   = "EXECUTOR_START_FAILED"
	ReasonExecutorStopFailed    = "EXECUTOR_STOP_FAILED"
	ReasonPanicDisabled         = "PANIC_DISABLED"
	ReasonUnknown               = "UNKNOWN"
)

// Команды и наблюдения единого чистого перехода Start.
const (
	CmdStart         = "start"
	CmdRestart       = "restart"
	ObsWorkerReady   = "worker_ready"
	ObsWorkerExit    = "worker_exit"
	ObsReadyTimeout  = "ready_timeout"
	ObsSpawnFailed   = "spawn_failed"
	ObsStopOldFailed = "stop_old_failed"
	ObsCancelled     = "cancelled"
	ObsIntentFailed  = "intent_failed"
	ObsOutcomeLost   = "outcome_lost"
)

// Намерения эффектов: упорядоченный список; исполняются адаптерами
// (диск, сеть, процессы) вне чистой модели.
const (
	IntentStopExecutor = "stop_executor"
	IntentSaveIntent   = "save_intent"
	IntentSpawnWorker  = "spawn_worker"
	IntentConfirmReady = "confirm_ready"
	IntentSaveRunning  = "save_running"
	IntentJournalDone  = "journal_completed"
)

// Snapshot — снимок состояния сеанса для чистого решения Start.
type Snapshot struct {
	State         string   // нормализованное состояние сеанса
	Generation    int      // поколение сеанса попытки
	ConfigMissing []string // недостающая конфигурация (пусто — конфигурация полна)
}

// StartCommand — команда или наблюдение перехода Start. ObsGen — поколение
// наблюдения Ready: позднее Ready старого поколения игнорируется (S06).
type StartCommand struct {
	Kind   string
	ObsGen int
}

// Decision — решение чистого перехода Start: новое состояние, упорядоченные
// намерения эффектов, код ответа, причина отказа и статус журнала.
type Decision struct {
	State    string
	Intents  []string
	Response protocol.ErrorKind
	Reason   string
	Journal  string
}

// DecideStart — единый чистый переход Start для демона и модели: снимок,
// команда или наблюдение и логическое время → новое состояние, упорядоченные
// намерения эффектов и код ответа. Диск, сеть и процессы остаются в
// адаптерах; функция не выполняет эффектов и не мутирует вход.
func DecideStart(snap Snapshot, cmd StartCommand, now time.Time) Decision {
	switch cmd.Kind {
	case CmdStart, CmdRestart:
		// Неполная конфигурация отклоняется до запуска (S02): без эффектов.
		if snap.State == Starting || snap.State == Stopping || len(snap.ConfigMissing) > 0 {
			return Decision{Response: protocol.KindBusy}
		}
		intents := []string{IntentSaveIntent}
		if cmd.Kind == CmdRestart {
			intents = append(intents, IntentStopExecutor)
		}
		intents = append(intents, IntentSpawnWorker, IntentConfirmReady, IntentSaveRunning, IntentJournalDone)
		return Decision{
			State: Starting, Intents: intents,
			Journal: "pending",
		}
	case ObsWorkerReady:
		// Поздний Ready старого поколения игнорируется (S06).
		if snap.State != Starting || cmd.ObsGen != snap.Generation {
			return Decision{}
		}
		return Decision{
			State:   Running,
			Intents: []string{IntentSaveRunning, IntentJournalDone},
			Journal: "completed",
		}
	case ObsCancelled:
		return Decision{State: Degraded, Journal: "failed", Reason: ReasonWorkerStartCancelled, Response: protocol.KindBusy}
	case ObsReadyTimeout:
		return Decision{State: Degraded, Journal: "failed", Reason: ReasonWorkerReadyTimeout, Response: protocol.KindBusy}
	case ObsWorkerExit:
		return Decision{State: Degraded, Journal: "failed", Reason: ReasonWorkerExitBeforeReady, Response: protocol.KindBusy}
	case ObsSpawnFailed:
		return Decision{State: Degraded, Journal: "failed", Reason: ReasonWorkerRestartFailed, Response: protocol.KindBusy}
	case ObsStopOldFailed:
		return Decision{State: Degraded, Journal: "failed", Reason: ReasonExecutorStopFailed, Response: protocol.KindBusy}
	case ObsIntentFailed:
		// Ошибка записи намерения исключает запуск (S07): без эффектов.
		return Decision{Response: protocol.KindInternalError}
	case ObsOutcomeLost:
		// Потеря итоговой записи после эффекта (S08): итог не подтверждён.
		return Decision{Journal: "pending", Response: protocol.KindOutcomeUnknown}
	}
	return Decision{}
}

// Ветки решения connection.stop (M02): чистая модель выбирает ветку по
// текущему состоянию; эффекты (журнал, состояние, исполнитель) выполняет демон.
const (
	// StopUnknown — остановка ещё выполняется: незавершённый переход не
	// завершённый результат, в журнал не пишем, ответ OUTCOME_UNKNOWN.
	StopUnknown = "unknown"
	// StopAlready — сеанс уже остановлен: повтор идемпотентен (already),
	// состояние и generation не меняются.
	StopAlready = "already"
	// StopProceed — остановка продолжается: running/degraded/starting/
	// recovery → stopping → stopped (отказ исполнителя → degraded).
	StopProceed = "proceed"
)

// StopDecision — чистое решение ветки connection.stop.
type StopDecision struct {
	Branch   string // StopUnknown | StopAlready | StopProceed
	Response protocol.ErrorKind
	Status   string // статус для ответа ветки unknown
}

// DecideStop — чистая модель ветки connection.stop по текущему состоянию
// (контракт поведения: stopping → OUTCOME_UNKNOWN/status=stopping; stopped →
// already; прочие состояния → остановка продолжается).
func DecideStop(state string) StopDecision {
	switch NormalizeState(state) {
	case Stopping:
		return StopDecision{Branch: StopUnknown, Response: protocol.KindOutcomeUnknown, Status: Stopping}
	case Stopped:
		return StopDecision{Branch: StopAlready}
	}
	return StopDecision{Branch: StopProceed}
}

// DecidePanic — panic.disable_all доступен из любого состояния: прямой Save
// обходит таблицу переходов, цель — stopped с observation=panic и
// panic_disabled=true. Итог очистки (completed/uncertain) определяется
// исполнением, не моделью.
func DecidePanic(state string) (target string, observation string) {
	return Stopped, ObsPanic
}

// Коды причин отказа автоматического возобновления (безопасная диагностика;
// значение не содержит путей, сырых ошибок и конфигурации).
const (
	// ReasonResumeManualStop — сеанс остановлен вручную (не startup-сверка):
	// автоматическое возобновление приоритетом не имеет.
	ReasonResumeManualStop = "RESUME_MANUAL_STOP"
	// ReasonResumeManualActionRequired — recovery/degraded: требуется явное
	// действие пользователя (модель не создаёт сеанс автоматически).
	ReasonResumeManualActionRequired = "RESUME_MANUAL_ACTION_REQUIRED"
	// ReasonResumeSessionAlive — сеанс жив (running/starting/stopping):
	// возобновление не требуется.
	ReasonResumeSessionAlive = "RESUME_SESSION_ALIVE"
)

// ResumeDecision — чистое решение автоматического возобновления сеанса
// после обновления (D07/F02): допустимо ли, причина отказа.
type ResumeDecision struct {
	Allow  bool
	Reason string
}

// DecideResume — автоматическое возобновление возможно только для сеанса,
// который работал до обновления (намерение фиксируется при подготовке
// транзакции) и сброшен startup-сверкой перезапуска (stopped +
// startup_reconcile). Ручные Stop и panic имеют приоритет; recovery и
// degraded требуют явного действия; живой сеанс не возобновляется.
// Вход — неизменяемый снимок (состояние, наблюдение, флаг panic);
// функций, файлов и системного времени решение не использует.
func DecideResume(state, observation string, panicDisabled bool) ResumeDecision {
	if panicDisabled {
		return ResumeDecision{Reason: ReasonPanicDisabled}
	}
	switch NormalizeState(state) {
	case Stopped:
		if observation == ObsStartupReconcile {
			return ResumeDecision{Allow: true}
		}
		return ResumeDecision{Reason: ReasonResumeManualStop}
	case Recovery, Degraded:
		return ResumeDecision{Reason: ReasonResumeManualActionRequired}
	}
	return ResumeDecision{Reason: ReasonResumeSessionAlive}
}

// DecideRecover — startup-сверка после перезапуска демона: сохранённый
// running устарел (сеанс не пережил перезапуск) → stopped; незавершённый
// переход (starting/stopping) → recovery; прочие состояния — без изменений
// (пустая строка). Сироты прежнего поколения модель не трогает.
func DecideRecover(state string) string {
	switch NormalizeState(state) {
	case Running:
		return Stopped
	case Starting, Stopping:
		return Recovery
	}
	return ""
}

// Admission is shared by start, restart and unattended recovery.
type Admission struct {
	State                                      string
	Panic, Updating, Ready, Automatic, Pending bool
}

func Admit(a Admission) string {
	switch {
	case a.Updating:
		return "updating"
	case a.Panic:
		return "panic"
	case a.State == Starting || a.State == Stopping:
		return a.State
	case !a.Ready:
		return "not_ready"
	case a.Automatic && (a.Pending || (a.State != Running && a.State != Degraded)):
		return "manual_control"
	}
	return ""
}
