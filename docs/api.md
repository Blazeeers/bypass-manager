# Публичный API ядра bypass-manager (v1)

Карточка G04. Протокол — JSON-RPC 2.0 поверх локального транспорта
(unix-сокет на Linux, TCP-loopback на Windows), кадры — LF-terminated
JSON. Источник истины — [contracts/ipc/v1/](../contracts/ipc/v1/) (registry.json,
схемы request/response/event/snapshot/error) и [docs/IPC.md](IPC.md).

## Версионирование

- Версия протокола API — `v1` (`protocol.APIVersion = 1`).
- Версии данных: `DataSchema = 2`, `SnapshotSchema = 1` (независимо версионируются).
- Согласование: клиент передаёт `api_versions` (список поддерживаемых); демон
  выбирает максимальную общую в диапазоне `[1..supportedAPI]`. Нет общей —
  отказ `API_INCOMPATIBLE` (объяснимый, see G02).
- Политика: мажорная версия протокола меняется только с ADR и миграцией;
  минорные изменения — аддитивные (новые методы/поля без слома старых клиентов).

## Транспорты и лимиты

| Лимит | Значение | Источник |
|---|---|---|
| Макс. сообщение | 1 МиБ | `protocol.MaxMessageBytes` |
| Макс. вложенность JSON | 32 | `protocol.MaxDepth` |
| Незавершённых запросов на соединение | 16 | `protocol.MaxPendingRequests` |
| Очередь событий на подписчика | 256 | `protocol.MaxEventQueue` |
| Соединений на профиль | 8 | `protocol.MaxConnections` |
| Буфер событий профиля | 1024 | `protocol.MaxEventBuffer` |

Каналы: `commands` (запросы), `events` (подписка). Превышение лимита сообщения
или очереди событий — разрыв соединения / `RESYNC_REQUIRED` (переподписка с
`after_seq`).

## Доступность в Go

Демон встраивает схемы 29 методов из contracts/ipc/v1/registry.json. После изменения контракта выполните `go generate ./internal/daemon` из каталога go/ и закоммитьте обновлённый registry.v1.json. TestContractV1 проверяет совпадение файлов. Исполняются восемь методов. Остальные возвращают FEATURE_UNAVAILABLE до подключения нужной службы или адаптера.

- core.hello открывает канал. core.health сообщает состояние хранилища и готовность worker.
- state.get возвращает revision, data, instance_id и event_seq. Курсор считывается перед снимком. При совпадении чтения и изменения возможна повторная доставка события.
- events.subscribe требует отдельного канала events, instance_id и after_seq. Для первой подписки используйте instance_id и event_seq из снимка. Для продолжения сохраните идентификатор и номер последнего обработанного события. При RESYNC_REQUIRED прочитайте снимок заново. SDK поддерживает ResumeEvents.
- jobs.list принимает state и limit (по умолчанию 50, диапазон 1–500). jobs.get принимает job_id. Внешних методов создания системных заданий пока нет.
- jobs.cancel требует job_id и operation_id. Повтор идентичного запроса возвращает сохранённый ответ, включая повтор после перезапуска. Иной job_id для того же ключа даёт OPERATION_CONFLICT. Если сохранилось только намерение, повтор вернёт OUTCOME_UNKNOWN. Не отправляйте новую отмену вслепую.
- operations.get принимает operation_id. Возвращает status и result. При отсутствии записи status равен unknown. Для известной операции также возвращается method. Сейчас журнал пополняется только при отменах.

## Целевые семейства методов

Реестр — [contracts/ipc/v1/registry.json](../contracts/ipc/v1/registry.json)
(29 методов: 22 core + 7 updater). Отдельный пакет `internal/rpc` ещё нужно связать с демоном.

| Семейство | Методы | Назначение |
|---|---|---|
| core | core.hello, core.health, core.prepare_update, core.abort_update, core.commit_update | рукопожатие, готовность, транзакция обновления |
| state | state.get | снимок состояния профиля |
| events | events.subscribe | подписка на события (after_seq, RESYNC_REQUIRED) |
| jobs | jobs.list, jobs.get, jobs.cancel | фоновые задания |
| operations | operations.get | результат последней подтверждённой операции |
| settings | settings.get, settings.patch | чтение/точечное изменение настроек |
| profiles | profiles.list, profiles.apply | профили маршрутов/настроек |
| connection | connection.nodes, connection.select, connection.start, connection.stop, connection.restart | управление соединением |
| checks | checks.run | проверки (долгая задача) |
| panic | panic.disable_all | аварийная остановка |
| updater | updater.hello, updater.status, updater.check, updater.install, updater.rollback, updater.policy.get, updater.policy.set | самостоятельный обновлятор |

Возможности (capabilities): `state.read`, `events`, `jobs`, `settings`,
`profiles`, `connection.read`, `connection.select`, `connection.control`,
`checks`, `panic`, `update`. Метод разрешается объявлять только после проверки
его поведения на ОС (готовность платформ — карточки H).

## Коды ошибок

Зеркало Python-эталопа (`protocol.ErrorCodes`):

| Код | Имя | Смысл |
|---|---|---|
| -32001 | API_INCOMPATIBLE | нет общей версии / недостающие возможности |
| -32002 | BUSY | занятость / бюджет запросов |
| -32003 | STALE_REVISION | устаревшая ревизия (конкурентная правка) |
| -32004 | PERMISSION_DENIED | отказ по правам |
| -32005 | RESYNC_REQUIRED | пропуск событий / чужой instance_id |
| -32006 | OPERATION_CONFLICT | конфликт операций |
| -32007 | OUTCOME_UNKNOWN | результат неизвестен (требует сверки) |
| -32008 | UPDATE_IN_PROGRESS | обновление уже выполняется |
| -32009 | DATA_INCOMPATIBLE | данные несовместимы |
| -32010 | VERIFY_FAILED | проверка артефакта не пройдена |
| -32011 | FEATURE_UNAVAILABLE | возможность недоступна на платформе |
| -32012 | RESPONSE_TOO_LARGE | ответ превышает лимит |

Внутренние ошибки диспетчер переводит в код без стек-трейса; отказ по
правам/конфликту отличим от транспортного сбоя (G01).

## Идемпотентность и конкурентность

- Мутации требуют `expected_config_rev` / `expected_catalog_rev`; гонка —
  `STALE_REVISION` (не тихая перезапись чужого).
- Ключ операции (область владельца, вид команды, отпечаток параметров, целевое
  поколение) — повтор завершённой операции возвращает историю без эффекта
  (D03).
- События: очередь 256 на подписчика; пропуск → `RESYNC_REQUIRED`; одно событие
  не доставляется дважды (D07).

## Миграция с Python

Python-демон — эталон поведения (не правил продукта). Отличия Go-реализации
фиксируются в [go/contracts/parity.tsv](../go/contracts/parity.tsv). Клиенты
Python-приложений импортируют ядро напрямую (известное ограничение Q04);
переход на публичный API — фаза J.