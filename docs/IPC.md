# IPC API v1 — самостоятельный сервис bypass-manager

Документация локального протокола между клиентом (окно/меню/CLI), демоном
`bypass-managerd` и обновлятором `bypass-manager-updater`. Источник правды
для методов — `contracts/ipc/v1/registry.json` (зеркало Python-реестра
`bypass_manager.daemon.registry`, генерируется `tools/gen_ipc_registry.py`).

## 1. Границы процессов

| Процесс | Ответственность | Запрещено |
|---|---|---|
| Клиент + адаптер совместимости | Окно, подтверждения, выбор файлов, локализация, перевод команды в запрос | Импортировать ядро, писать рабочие настройки параллельно сервису |
| `bypass-managerd` | Проверять запросы, управлять данными и заданиями, исполнять операции ОС, отдавать снимки и события | Заменять свой исполняемый файл, запускать GUI, доверять пути из запроса |
| `bypass-manager-updater` | Обнаруживать, проверять, устанавливать и восстанавливать версию сервиса | Изменять приложение при обновлении только ядра |

Каждый профиль подключается к своему локальному экземпляру сервиса. Внешний
сервер, сетевой порт и интернет для локального управления не нужны.

## 2. Транспорт

Одно сообщение — один JSON-объект UTF-8 с завершающим LF. Платформенный
эндпоинт публикуется в `endpoint.json` каталога данных профиля:

- **Linux** — Unix-сокет (`$XDG_RUNTIME_DIR/bypass-manager/core.sock` или
  каталог профиля), файл с правами владельца;
- **Windows** — именованный канал/локальный сокет; в первой реализации —
  TCP-loopback `127.0.0.1` со случайным портом и токеном в `endpoint.json`.

Пример `endpoint.json`:

```json
{"transport": "tcp", "host": "127.0.0.1", "port": 47123, "token": "..."}
```

### Лимиты протокола

| Параметр | Значение |
|---|---|
| `MAX_MESSAGE_BYTES` | 1 МиБ (с разделителем) |
| `MAX_DEPTH` | 32 уровня вложенности |
| `MAX_PENDING_REQUESTS` | 16 незавершённых запросов на соединение |
| `MAX_EVENT_QUEUE` | 256 событий на подписчика |
| `MAX_CONNECTIONS` | 8 соединений на профиль |
| `MAX_EVENT_BUFFER` | 1024 события общего буфера |
| `RECONNECT_MAX_DELAY_SECONDS` | 30 с (максимум задержки переподключения) |

Пакетные запросы не поддерживаются. Превышение лимита разрывает только
проблемное соединение.

## 3. Рукопожатие `core.hello`

Первое сообщение соединения — `core.hello` с объявлением канала
(`commands` или `events`). Сервер согласует общую версию API и проверяет
обязательные возможности.

Запрос:

```json
{"jsonrpc":"2.0","id":"r1","method":"core.hello","params":{
  "client":"bypass-tray","client_version":"2.0.6",
  "api_versions":[1],"required":["state.read","events"],"channel":"commands"}}
```

Ответ:

```json
{"jsonrpc":"2.0","id":"r1","result":{
  "api_version":1,"core_version":"0.2.0","profile_id":"default",
  "instance_id":"run-71","data_schema":2,"snapshot_schema":1,
  "capabilities":["state.read","events","jobs","settings","profiles",
                  "connection.read","connection.select","connection.control",
                  "checks","panic","update"],"mode":"ready"}}
```

Нет общей версии или не хватает возможности — `API_INCOMPATIBLE` до первой
записи. `instance_id` меняется при перезапуске сервиса: клиент обязан
перечитать снимок (`RESYNC_REQUIRED`).

## 4. Каналы

- **commands** — запрос/ответ по методам реестра;
- **events** — `events.subscribe` и потоковая передача событий профиля.

Каналы независимы: обрыв канала событий не задерживает команды и наоборот.

### События

Событие — уведомление JSON-RPC с темой и монотонным `seq` внутри запуска:

```json
{"jsonrpc":"2.0","method":"event","params":{
  "instance_id":"run-71","seq":141,"topic":"job.finished",
  "job_id":"j82","operation_id":"op-4f91","status":"succeeded",
  "config_rev":18,"changed":["connection.selected"]}}
```

Подписка атомарно готовит пропущенные события (`after_seq`). Пропуск,
переполнение очереди или чужой `instance_id` — `RESYNC_REQUIRED`: клиент
перечитывает снимок и продолжает с нового `seq`.

## 5. Методы первого набора

Полная схема параметров и допустимых ошибок — в `registry.json`. Здесь —
назначение.

### Обнаружение
- `core.hello` — согласование версии и возможностей.
- `core.health` — готовность хранилища и обработчиков (без интернета).

### Наблюдение
- `state.get` — согласованный снимок профиля (`instance_id`, `seq`,
  `config_rev`, `catalog_rev`, `level`, `connection`, активные `jobs`).
- `events.subscribe` — подписка на события (канал событий).
- `jobs.list` / `jobs.get` / `jobs.cancel` — наблюдение и отмена заданий.
- `operations.get` — последний подтверждённый результат операции.

### Данные
- `settings.get` / `settings.patch` — чтение и точечное изменение настроек
  (требует `expected_config_rev`).
- `profiles.list` / `profiles.apply` — профили маршрутов/настроек.
- `connection.nodes` — каталог узлов (требует `catalog_rev` при выборе).

### Соединение
- `connection.select` — выбор узла (требует `expected_config_rev` и
  `catalog_rev`).
- `connection.start` / `connection.stop` / `connection.restart` — управление
  соединением (требуют `expected_config_rev`).

### Проверки и аварийная остановка
- `checks.run` — долгая задача с итогом каждого шага.
- `panic.disable_all` — аварийная остановка (приоритет над очередью).

### Обслуживание (транзакция обновлятора)
- `core.prepare_update` / `core.abort_update` / `core.commit_update` —
  координация транзакции обновления. Одновременно активна одна транзакция.

### Обновлятор (отдельный процесс, свой канал)
- `updater.hello` / `updater.status` / `updater.check` — обнаружение и
  проверка кандидатов.
- `updater.install` / `updater.rollback` — установка и откат.
- `updater.policy.get` / `updater.policy.set` — политика обновлений.

## 6. Изменение состояния и идемпотентность

Мутация (`settings.patch`, `connection.select` и др.) принимает
`operation_id`, создаваемый клиентом один раз на действие пользователя.

Порядок приёма (план §4.2):
1. Проверить форму запроса и ревизии (`expected_config_rev`, `catalog_rev`).
2. Найти `operation_id` в журнале: тот же метод и параметры — вернуть прежний
   результат или ту же задачу **до** проверки ревизии; иные параметры —
   `OPERATION_CONFLICT`. Чувствительные параметры сверяются по отпечатку
   (sha256), исходные значения в журнал не пишутся.
3. Под блокировкой сверить состояние/ревизию и зафиксировать принятую
   операцию до внешнего действия.
4. Внешнее действие — фоновое задание; событие публикуется **после** фиксации
   эффекта.

Ответ на принятую мутацию:

```json
{"jsonrpc":"2.0","id":"r12","result":{
  "operation_id":"op-4f91","job_id":"j82","status":"queued"}}
```

При потере ответа клиент повторяет с тем же `operation_id` — сервис не
создаёт вторую задачу. Расхождение ревизии — `STALE_REVISION` с текущим
`config_rev` в `data`.

## 7. Ошибки

Ответ с ошибкой содержит стандартный код JSON-RPC и стабильный `kind` в
`error.data` (клиент решает о повторе по `kind`, а не по тексту):

```json
{"jsonrpc":"2.0","id":"r13","error":{
  "code":-32003,"message":"Настройки изменились. Обновите данные перед сохранением.",
  "data":{"kind":"STALE_REVISION","current_config_rev":18,"retryable":false}}}
```

| kind | Код | Смысл |
|---|---|---|
| `PARSE_ERROR` | -32700 | Не удалось разобрать сообщение |
| `INVALID_REQUEST` | -32600 | Неверная форма запроса |
| `METHOD_NOT_FOUND` | -32601 | Неизвестный метод |
| `INVALID_PARAMS` | -32602 | Неверные параметры |
| `INTERNAL_ERROR` | -32603 | Внутренняя ошибка сервиса |
| `API_INCOMPATIBLE` | -32001 | Нет общей версии/возможностей |
| `BUSY` | -32002 | Ресурс занят (повтор осмыслен) |
| `STALE_REVISION` | -32003 | Ревизия изменилась — обновите данные |
| `PERMISSION_DENIED` | -32004 | Нет прав на операцию |
| `RESYNC_REQUIRED` | -32005 | Пропуск событий — перечитайте снимок |
| `OPERATION_CONFLICT` | -32006 | Тот же `operation_id` с иными параметрами |
| `OUTCOME_UNKNOWN` | -32007 | Итог операции неизвестен — нужна сверка |
| `UPDATE_IN_PROGRESS` | -32008 | Уже идёт обновление |
| `DATA_INCOMPATIBLE` | -32009 | Нечитаем/несовместим формат данных |
| `VERIFY_FAILED` | -32010 | Не прошла проверка после установки |

Локальная ошибка клиента `CORE_OFFLINE` (сервис недоступен) кода сервера не
имеет. Секреты в ответы, события и журнал не попадают.

## 8. Состояния заданий

`queued → running → succeeded/failed/cancelled`, плюс `waiting_user`,
`committing`, `reconciling`. Терминальные — `succeeded`/`failed`/
`cancelled` (итог сохранён, автоповтор запрещён). Отмена — самостоятельный
запрос: принятая просьба отменить не означает, что работа прекращена; во
время `committing` обычная отмена недоступна.

## 9. Транзакция обновления

Фазы установки: `checking → staging → draining → backed_up → switching →
verifying → committed`; сбой после `draining` — откат `rolling_back →
rolled_back`. Демон координирует через `core.prepare_update`/`commit_update`/
`abort_update`; файлы подменяет отдельный обновлятор. Состояние транзакции
хранится независимо от процесса ядра.

## 10. Клиентский пакет

`packages/ipc-client/` (`bypass_manager_ipc`) — самостоятельный клиент: не
импортирует ядро, держит копию констант протокола (расхождение ловит
`tests/compat/test_compat.py`). Подключается по `endpoint.json`, проходит
`core.hello`, выполняет запросы командного канала и подписывается на события
отдельным соединением; при обрыве переподключается с растущей задержкой до
30 с.

```python
from bypass_manager_ipc import IpcClient

client = IpcClient("~/.local/share/bypass-manager/default")
client.connect()
snapshot = client.call("state.get")
client.close()
```