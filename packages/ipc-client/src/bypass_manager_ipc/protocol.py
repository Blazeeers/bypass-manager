"""Константы протокола IPC v1 — самостоятельная копия для клиента.

Пакет ``bypass_manager_ipc`` НЕ импортирует ядро ``bypass_manager``: он
держит собственную копию констант, чтобы работать с демоном по протоколу
даже без установленного ядра. Расхождение с ``bypass_manager.daemon.protocol``
ловит ``tests/compat/test_compat.py`` — править нужно оба файла согласованно.
"""

from __future__ import annotations

#: Версия протокола API v1.
API_VERSION = 1
#: Схема данных профиля, которую сервис читает и пишет.
DATA_SCHEMA = 2
#: Схема представления снимка UI (версионируется отдельно от данных).
SNAPSHOT_SCHEMA = 1

#: Максимальный размер одного сообщения (JSON + завершающий LF), байт.
MAX_MESSAGE_BYTES = 1024 * 1024
#: Максимальная вложенность JSON-контейнеров.
MAX_DEPTH = 32
#: Число незавершённых запросов на одно соединение.
MAX_PENDING_REQUESTS = 16
#: Очередь событий на одного подписчика (переполнение → RESYNC_REQUIRED).
MAX_EVENT_QUEUE = 256
#: Число соединений на один профиль.
MAX_CONNECTIONS = 8
#: Глубина общего буфера событий профиля.
MAX_EVENT_BUFFER = 1024
#: Максимальная задержка переподключения клиента.
RECONNECT_MAX_DELAY_SECONDS = 30.0

#: Каналы соединения: запросы и события — два независимых канала.
CHANNEL_COMMANDS = "commands"
CHANNEL_EVENTS = "events"
CHANNELS = (CHANNEL_COMMANDS, CHANNEL_EVENTS)

#: Возможности, которые демон объявляет в ``core.hello``.
CAPABILITIES = (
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
)

#: Коды ошибок JSON-RPC.
ERROR_PARSE = -32700
ERROR_INVALID_REQUEST = -32600
ERROR_METHOD_NOT_FOUND = -32601
ERROR_INVALID_PARAMS = -32602
ERROR_INTERNAL = -32603

ERROR_CODES: dict[str, int] = {
    "PARSE_ERROR": ERROR_PARSE,
    "INVALID_REQUEST": ERROR_INVALID_REQUEST,
    "METHOD_NOT_FOUND": ERROR_METHOD_NOT_FOUND,
    "INVALID_PARAMS": ERROR_INVALID_PARAMS,
    "INTERNAL_ERROR": ERROR_INTERNAL,
    "API_INCOMPATIBLE": -32001,
    "BUSY": -32002,
    "STALE_REVISION": -32003,
    "PERMISSION_DENIED": -32004,
    "RESYNC_REQUIRED": -32005,
    "OPERATION_CONFLICT": -32006,
    "OUTCOME_UNKNOWN": -32007,
    "UPDATE_IN_PROGRESS": -32008,
    "DATA_INCOMPATIBLE": -32009,
    "VERIFY_FAILED": -32010,
    # Аудит c2dbaa8, D05: функция не подключена (системный адаптер — этап
    # P7). Явный отказ вместо правдоподобного «успеха» симулятора.
    "FEATURE_UNAVAILABLE": -32011,
    # Аудит d5d0ed4, C12: ответ превышает лимит протокола — клиент не смог бы
    # его разобрать, поэтому вместо переполненного ответа отдаём явный отказ.
    "RESPONSE_TOO_LARGE": -32012,
}
CODE_TO_KIND: dict[int, str] = {code: kind
                                for kind, code in ERROR_CODES.items()}

#: Локальная ошибка клиента (не код сервера): сервис недоступен.
CORE_OFFLINE = "CORE_OFFLINE"

#: Типы операций реестра.
OP_READ = "read"
OP_MUTATE = "mutate"
OP_LONG = "long"
OP_TRANSACTION = "transaction"

#: Состояния фоновых задач.
JOB_QUEUED = "queued"
JOB_RUNNING = "running"
JOB_WAITING_USER = "waiting_user"
JOB_COMMITTING = "committing"
JOB_SUCCEEDED = "succeeded"
JOB_FAILED = "failed"
JOB_CANCELLED = "cancelled"
JOB_RECONCILING = "reconciling"
JOB_STATES = (JOB_QUEUED, JOB_RUNNING, JOB_WAITING_USER, JOB_COMMITTING,
              JOB_SUCCEEDED, JOB_FAILED, JOB_CANCELLED, JOB_RECONCILING)
JOB_TERMINAL = (JOB_SUCCEEDED, JOB_FAILED, JOB_CANCELLED)
