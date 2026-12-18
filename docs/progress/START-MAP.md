# Карта Start и базовая реакция (PR 01, этап 0)

База — `ac68175` (origin/Go-migration), замеры сняты на HEAD `a77ff7e`
(локальные коммиты PR 00/A1/A2 до замера). Ветка `Go-migration`.

## Таблица платформ

Матрица «ОС × архитектура × режим» — [CAPABILITIES.md](CAPABILITIES.md).
Кратко: заявлены Linux amd64 и Windows amd64 (демон/CLI/IPC); linux/arm64 и
Windows arm64 — только сборка/не поддерживаются; W1/W2 и живой TUN — стенд.

## Цепочка connection.start

Шаги по коду `internal/daemon/connection.go` (handleConnectionStart),
`internal/daemon/readiness.go`, `internal/supervisor/supervisor.go`.

| # | Шаг | Писатель | Необратимый эффект | Таймер | Отмена | Журнал | После crash |
|---|-----|----------|--------------------|--------|--------|--------|-------------|
| 1 | Диспетчеризация RPC | rpc.Registry | нет | нет | нет | нет | нет |
| 2 | Проверка параметров (operation_id, expected_config_rev) | handler | нет (INVALID_PARAMS) | нет | нет | нет | нет |
| 3 | operationMu | handler | нет (сериализация) | нет | нет | нет | нет |
| 4 | Поиск ID и digest (checkPriorOperation) | журнал (чтение) | нет | нет | нет | чтение | нет |
| 5 | Ревизия и профиль (update_transaction, expected_config_rev, panic_disabled, переходные состояния, supervisorReady, already, missing) | handler | нет (отказ до записи) | нет | нет | нет | нет |
| 6 | Намерение pending | журнал | намерение на диске | нет | нет | append pending | pending остаётся; повтор → OUTCOME_UNKNOWN/UNKNOWN (сверка) |
| 7 | starting и поколение сеанса | storage (Save/Update) | новая ревизия, generation+1 | нет | нет | нет | starting → при рестарте демона recovery (observation=startup_reconcile) |
| 8 | Операция сеанса (beginSessionOp) | handler | отменяемый ctx | нет | Stop/panic/connection.stop (preemptSession) | нет | нет |
| 9 | RestartContext (надзор) | supervisor | процесс worker'а (spawn/kill) | ReadyTimeout+3s (ожидание результата) | ctx, Halt | нет | worker-дочерний процесс переживает crash демона до сверки |
| 10 | Ready (waitWorker) | наблюдение (supervisor.State + workerGen) | нет | sessionConfirmTimeout 5s | ctx, stopCh | нет | нет |
| 11 | confirmSessionExecutor | исполнитель (engine-процесс) | процесс исполнителя + маркер владельца | sessionConfirmTimeout (100s для external:) | ctx | нет | маркер владельца → reaper при согласовании старта |
| 12 | running | storage (Save/Update) | новая ревизия | нет | нет | нет | сохранённый running без worker → health degraded; рестарт демона → stopped |
| 13 | Итог completed | журнал | результат на диске | нет | нет | append completed | completed → повтор возвращает результат |
| 14 | Ответ | handler | нет | нет | нет | нет | нет |

Отказ на шагах 9–11: типизированные причины надзора
(`supervisor.ErrSpawnFailed`, `ErrExitedBeforeReady`, `ErrReadyTimeout`,
`ErrStopOldFailed`) преобразуются в `reason_code`
(`WORKER_RESTART_FAILED`, `WORKER_EXIT_BEFORE_READY`, `WORKER_READY_TIMEOUT`,
`EXECUTOR_STOP_FAILED`/`EXECUTOR_START_FAILED`); отмена —
`WORKER_START_CANCELLED`; итог отказа — degraded + failed в журнале;
двойной сбой (журнал/состояние) — OUTCOME_UNKNOWN с `journal_error`/
`state_error` и pending на диске.

### workerGen и поколение сеанса

- `workerGen` (atomic.Int64 в Server) — счётчик **наблюдённых Ready** worker'ов
  надзора; растёт в `OnReady`. Используется ожиданием Ready (`minGen`) и
  отсечкой запоздалого Ready старого поколения.
- Поколение сеанса — `state.Data.connection.generation`; растёт только при
  входе в `starting` (`transitionSession`). Публикуется в ответе и снимке.
- Это разные счётчики: Ready старого worker'а не подтверждает новое поколение
  сеанса (S06).

## Базовая реакция Start/Stop (замер 18.12.2026)

Условия: ОС windows/amd64, Go go1.27.4, CPU=16, SHA `a77ff7e`.
Харнесс: `tests/system/startstop_perf_test.go` (тег `perf`), реальный
бинарник и IPC; зависший worker — in-process демон, надзор по умолчанию.

| Метрика | Прогонов | p50 | p95 | p99 |
|---|---|---|---|---|
| connection.start (реальный демон, worker-процесс) | 20 | 44.9ms | 48.0ms | 48.0ms |
| connection.stop | 20 | 17.0ms | 18.5ms | 18.5ms |
| Отказ start при зависшем worker | 3 | 8.03s | 8.03s | 8.03s |

Холодный старт демона: ~100–116ms. Длительность отказа при зависшем worker
ограничена ожиданием подтверждения RestartContext (ReadyTimeout 5s + 3s), а не
исчерпанием бюджета надзора (~15.3s): пользовательский итог приходит раньше,
надзор доисчерпывает бюджет в фоне.

Повтор: `go test -tags perf -count=1 -timeout 300s ./tests/system -run "TestPerfStartStopLatency|TestPerfHungWorkerStart"`.

## INC-0001-A/B — исходная реакция (пробел зафиксирован)

Источник факта — внешний наблюдатель `cmd/bypass-manager/external.go`
(`watch`): тикер 5s, `ProbePath` одной цели; отказ → `Path=unavailable` +
`Reason`, успех → `verified`. На `readiness`/`health` и повторный Start с
новым ID не влияет автоматически.

- **INC-0001-A** (обе цели молчат после успеха, процесс жив): через ≤5s
  наблюдатель ставит `Path=unavailable`; сеанс остаётся `running`, авто-
  вмешательства нет (решение этапа 4: наблюдатель только измеряет).
  **Пробел:** нет suspect/перепроверки/degraded-политики и ориентиров пути.
- **INC-0001-B** (HEAD успешен, ожидаемые данные не поступают): `ProbePath` —
  HTTP-проверка; успех → `verified`, система и дальше рапортует `verified`.
  **Пробел:** телеметрии потока данных нет — качество передачи неизвестно;
  один недоступный адрес не доказывает общий отказ.

Оба пробела закрываются этапом 4 (PR 09/10), не этапом 0.