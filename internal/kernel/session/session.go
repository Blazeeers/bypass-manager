// Package session — чистая модель переходов состояния сеанса (PR 07,
// ADR-022): состояния, таблица переходов, нормализация и модель исходов.
// Пакет не выполняет I/O и не зависит от daemon/platform/transport/client:
// только чистые данные и функции. Значения состояний/наблюдений совпадают
// с контрактом поведения (contracts/behavior/session.json) и типами
// протокола для видов ответа.
package session

import "github.com/Blazeeers/bypass-manager/internal/protocol"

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
