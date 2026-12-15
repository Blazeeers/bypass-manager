# Архитектура ядра

[Точки входа и схема процессов](../README.md#architecture) · [Публичный контракт](api.md)

## Запуск и остановка

Один экземпляр `bypass-manager serve` обслуживает один каталог профиля. Демон создаёт каталог, захватывает блокировку ОС, открывает локальный транспорт, записывает `endpoint.json` и запускает надзор за worker. При остановке демон прекращает приём соединений, освобождает блокировку и завершает дочерний процесс.

Клиент читает адрес, выполняет `core.hello` и проверяет версию и возможности. Команды и подписки используют разные соединения. Потеряв подписку, клиент сверяет идентификатор запуска и номер события со снимком. Чтение статуса не инициирует подключение к внешнему сервису.

## Владение состоянием

- `internal/domain` обрабатывает значения и не управляет процессами.
- `internal/kernel` содержит очереди, журнал логических операций, правила разрешения конфликтов и шину событий. Очередь и буфер событий находятся в памяти.
- `internal/daemon` проверяет запросы и связывает обработчики с хранилищем и очередью. Перечень поддержанных методов приведён в [API](api.md).
- `internal/storage` записывает `state.json` через временный файл и замену. Журнал отмен хранит намерение и результат в `operations.jsonl`. Он не восстанавливает содержимое очереди.
- `internal/supervisor` отслеживает готовность и завершение worker. Текущий обработчик проверяет обмен сообщениями. Выполнение системных операций остаётся задачей интеграции.
- `internal/update` и `packaging` содержат проверки пакетов и модель фаз установки. CLI обновления запускается как отдельный процесс. В режиме симуляции он работает с отдельным журналом.

## Карта исполнения (Q4-R01)

Сквозной вызов от CLI до результата:

```
cmd/bypass-ctl (runStatus)
  → internal/client.Dial/Call (endpoint.json → unix/TCP, hello + запрос)
  → internal/transport (соединение, блокировка профиля, токен)
  → internal/daemon.Server.serve → serveCommands → handleMessage → dispatch
      (реестр internal/daemon/registry.go из contracts/ipc/v1/registry.json)
  → обработчики: jobs.list/get/cancel → internal/kernel/jobs.Queue
      (Submit/Cancel/Get/List; состояния queued…terminal, терминальный
      результат пишет один владелец)
  → отмена: handleJobsCancel фиксирует намерение в internal/storage.Journal
      (operations.jsonl) до Cancel, итог — повторной записью
  → worker: internal/supervisor.Run держит долгоживущий процесс
      (internal/daemon/worker_spawn.go: Ready-рукопожатие, Wait, Kill)
```

Владелец ресурсов:

| Ресурс | Владелец | Механизм |
|---|---|---|
| Процесс worker'а | `internal/supervisor` | spawn-инъекция, ReadyTimeout, бюджет перезапусков, backoff |
| Ожидание завершения worker'а | `workerHandle` (daemon) | одиночный `cmd.Wait` в горутине spawn'а |
| Отмена задания | `internal/kernel/jobs.Queue.Cancel` | ctx задания; до запуска — queued→cancelled сразу |
| Дедлайн соединения | `internal/client` | `SetDeadline` от CLI; на стороне демона пределов нет |
| Дедлайн worker-задания | `internal/worker.Runner.Run` | ReadyTimeout/RunTimeout/ShutdownTimeout (в пути демона не используется) |
| Терминальный результат задания | горутина работы в `Queue.Submit` | `setTerminal` один раз; `SetResult` игнорируется после терминала |
| Намерение и итог отмены | `internal/storage.Journal` | pending → completed/conflict, повтор по operation_id |
| Состояние профиля | `internal/storage.Store` | state.json через временный файл и замену |

Точки подключения (разрывы, закрываются карточками R02–R06):

1. ~~`Queue.Submit` не вызывается из публичного API~~ — закрыто в Q4-R03:
   `checks.run` принимает задание в ту же очередь с фиксацией намерения в
   журнале; `connection.start/stop/restart` пока FEATURE_UNAVAILABLE
   (тест `TestExecutionMapGap`).
2. ~~Обработчик worker'а — echo~~ — закрыто в Q4-R02: типизированная
   диагностика (probe с проверкой версии, вида, цели и лимитов).
   `internal/worker.Runner` подключён к заданиям `checks.run` (одноразовый
   запуск на цель, ADR-017); долгоживущий worker под надзором остаётся
   только для рукопожатия Ready (готовность в health).
3. `internal/rpc.Registry.Dispatch` (бюджет запросов, валидаторы, маппинг
   ошибок) дублируется собственной диспетчеризацией `internal/daemon`
   (см. Q4-G01).
4. `jobs.New(context.Background(), 0, nil)`: лимит очереди и лимиты классов
   не заданы (см. Q4-R05).
5. Журнал операций пополняется отменами и запусками `checks.run`; прочие
   мутации не фиксируются (см. Q4-D03, Q4-D04).

## Решения

- [Реестр встроенных реализаций](adr/ADR-016-plugins.md)
- [Граница между демоном и worker](adr/ADR-017-worker-placement.md)
- [Симуляция обновлений](adr/ADR-018-updater-simulation.md)
- [Повтор отмены и подписки](adr/ADR-019-operation-replay.md)
