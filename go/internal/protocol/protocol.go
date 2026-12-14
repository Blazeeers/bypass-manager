// Package protocol — константы и типы протокола IPC v1 Go-ядра.
//
// Зеркалирует Python-эталон src/bypass_manager/daemon/protocol.py: те же
// лимиты, каналы, возможности, коды ошибок и состояния задач. Расхождения
// фиксируются в go/contracts/parity.tsv.
package protocol

// Версии контракта.
const (
	// APIVersion — версия протокола API v1.
	APIVersion = 1
	// DataSchema — схема данных профиля (план §3.2 Python-эталона).
	DataSchema = 2
	// SnapshotSchema — схема снимка UI (версионируется отдельно).
	SnapshotSchema = 1
)

// Лимиты протокола (начальные значения Python-эталона).
const (
	// MaxMessageBytes — максимум одного сообщения (JSON + завершающий LF).
	MaxMessageBytes = 1024 * 1024
	// MaxDepth — максимум вложенности JSON-контейнеров.
	MaxDepth = 32
	// MaxPendingRequests — незавершённых запросов на соединение.
	MaxPendingRequests = 16
	// MaxEventQueue — очередь событий на подписчика (переполнение → RESYNC_REQUIRED).
	MaxEventQueue = 256
	// MaxConnections — соединений на профиль.
	MaxConnections = 8
	// MaxEventBuffer — глубина общего буфера событий профиля.
	MaxEventBuffer = 1024
)

// Каналы соединения: запросы и события — два независимых канала (§2).
const (
	ChannelCommands = "commands"
	ChannelEvents   = "events"
)

// Channels — допустимые каналы.
var Channels = []string{ChannelCommands, ChannelEvents}

// Capabilities — возможности, объявляемые демоном в core.hello.
// Метод разрешается объявлять только после проверки его поведения на ОС.
var Capabilities = []string{
	"state.read",
	"events",
	"jobs",
	"settings",
	"profiles",
	"connection.read",
	"connection.select",
	"connection.control",
	"checks",
	"panic",
	"update",
}

// Типы операций реестра.
const (
	OpRead        = "read"
	OpMutate      = "mutate"
	OpLong        = "long"
	OpTransaction = "transaction"
)

// Состояния фоновых задач (§4.3).
const (
	JobQueued      = "queued"
	JobRunning     = "running"
	JobWaitingUser = "waiting_user"
	JobCommitting  = "committing"
	JobSucceeded   = "succeeded"
	JobFailed      = "failed"
	JobCancelled   = "cancelled"
	JobReconciling = "reconciling"
)

// JobStates — все состояния задач; JobTerminal — терминальные (итог сохранён).
var (
	JobStates = []string{JobQueued, JobRunning, JobWaitingUser, JobCommitting,
		JobSucceeded, JobFailed, JobCancelled, JobReconciling}
	JobTerminal = []string{JobSucceeded, JobFailed, JobCancelled}
)

// EndpointFilename — имя файла эндпоинта в каталоге данных профиля.
const EndpointFilename = "endpoint.json"

// LockFilename — имя файла межпроцессной блокировки профиля.
const LockFilename = "daemon.lock"
