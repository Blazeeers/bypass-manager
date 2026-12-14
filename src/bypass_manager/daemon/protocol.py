"""Константы протокола IPC v1 (план §3).

Единый источник правды для демона. Клиентский пакет
``bypass_manager_ipc`` держит свою копию (он самостоятелен и ядро не
импортирует); расхождение ловит ``tests/compat/test_compat.py``.

Лимиты приняты из плана как начальные для испытаний: 1 МиБ на сообщение с
разделителем, вложенность до 32 уровней, 16 незавершённых запросов на
соединение, очередь до 256 событий на подписчика. Суммарная память и число
соединений на профиль ограничены отдельно.
"""

from __future__ import annotations

#: Версия протокола API v1.
API_VERSION = 1
#: Схема данных профиля, которую сервис читает и пишет (план §3.2).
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
#: Число соединений на один профиль (команды + события у нескольких окон).
MAX_CONNECTIONS = 8
#: Глубина общего буфера событий профиля.
MAX_EVENT_BUFFER = 1024
#: Максимальная задержка переподключения клиента (план §3.3: до 30 секунд).
RECONNECT_MAX_DELAY_SECONDS = 30.0

#: Каналы соединения: запросы и события — два независимых канала (§2).
CHANNEL_COMMANDS = "commands"
CHANNEL_EVENTS = "events"
CHANNELS = (CHANNEL_COMMANDS, CHANNEL_EVENTS)

#: Возможности (capabilities), которые демон объявляет в ``core.hello``.
#: Метод разрешается объявлять только после проверки его поведения на ОС.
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

#: Коды ошибок JSON-RPC (план §4.4). Стандартные — для разбора/запроса/
#: метода/параметров/внутренней ошибки; ``-320xx`` — стабильные причины в
#: ``error.data.kind``. Клиентская ``CORE_OFFLINE`` кода не имеет: это
#: локальная ошибка клиента (связь с сервисом отсутствует).
ERROR_PARSE = -32700
ERROR_INVALID_REQUEST = -32600
ERROR_METHOD_NOT_FOUND = -32601
ERROR_INVALID_PARAMS = -32602
ERROR_INTERNAL = -32603

#: kind → код. kind стабилен для клиента; текст сообщения локализуем.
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
#: Код → kind (обратное отображение; для стандартных кодов kind = имя).
CODE_TO_KIND: dict[int, str] = {code: kind for kind, code in ERROR_CODES.items()}

#: Локальная ошибка клиента (не код сервера): сервис недоступен.
CORE_OFFLINE = "CORE_OFFLINE"

#: Типы операций реестра: чтение, изменение, долгая задача, транзакция.
OP_READ = "read"
OP_MUTATE = "mutate"
OP_LONG = "long"
OP_TRANSACTION = "transaction"

#: Состояния фоновых задач (план §4.3).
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
#: Терминальные состояния: итог сохранён, повтор запрещён автоматически.
JOB_TERMINAL = (JOB_SUCCEEDED, JOB_FAILED, JOB_CANCELLED)
