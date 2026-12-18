# ADR-022 · Точка принятия Stop и порядок отмены с публикацией результата

Принято 18.12.2026 в рамках плана Qwen4 (PR 06, C01–C03). Контекст —
`internal/daemon/connection.go` (handleConnectionStart/Stop, preemptSession),
`internal/daemon/server.go` (sessionOp, beginSessionOp).

## Решение

**Точка принятия Stop** — `preemptSession` в `handleConnectionStop`, вызываемая
после предварительных проверок и до ожидания `operationMu`:

1. параметры (`operation_id`, `expected_config_rev`);
2. идемпотентный повтор завершённой операции (`checkPriorOperation` до
   отмены — повтор не отменяет чужой запуск);
3. чтение состояния, активная транзакция обновления, ревизия против
   свежего чтения.

До точки принятия отклонённая команда (INVALID_PARAMS, повтор, CONFLICT,
UPDATE_IN_PROGRESS, STALE_REVISION) не отменяет чужой запуск: все эти
отказы выполняются до `preemptSession`.

После точки принятия (Stop принят): активная попытка start/restart
отменяется, и публикация `running` из отменённой попытки запрещена.

## Регистрация попытки до видимого starting

`beginSessionOp` (регистрация `sessionCurrent`) выполняется до
`saveSessionStart` (видимый `starting`) в обоих обработчиках:

- `connection.start`: регистрация → проверка отмены → `saveSessionStart`;
- `connection.restart`: остановка прежнего исполнителя → регистрация →
  проверка отмены → `saveSessionStart` (QR07 сохраняется: прежнее
  поколение выходит до записи нового намерения).

Отмена, принятая до записи `starting`, не создаёт ложного `degraded`:
состояние сеанса не менялось, итог фиксируется в журнале как `failed` с
`WORKER_START_CANCELLED`, ответ — BUSY с той же причиной
(`failCancelledBeforeStart`).

## Единый владелец состояния

Отмена (`preemptSession` → `op.cancel()`) и проверка отмены перед
публикацией `running` упорядочены под одной блокировкой `sessionMu`
(`sessionCancelledOrdered`): `op.cancel()` вызывается под `sessionMu`,
поэтому проверка `ctx.Err()` под тем же `sessionMu` видна относительно
отмены. Блокировка `sessionMu` не удерживается при длительном I/O
(журнал/состояние пишутся вне её).

**Остаточное окно** (принято): отмена после проверки и во время записи
`running` — исполнитель уже подтверждён (эффект состоялся), публикация
`running` честна; принятый Stop останавливает сеанс и корректирует
состояние. Запрет касается отмены до завершения подтверждения, а не
после него.

## Дрейф ревизии

Разрешённый дрейф (`st.Revision == beforeRev+1` при `expected == beforeRev`)
привязан к конкретной операции: отмена (`preempted=true`) возможна только
при активной попытке start/restart (`sessionCurrent`), а единственная
активная попытка сериализована `operationMu` — дрейф на один шаг
принадлежит именно отменённой попытке (её запись `starting`). Дрейф чужой
операции невозможен: повтор/иная операция не пишет ревизию под активной
попыткой.

## Барьеры отмены

Проверка отмены установлена: до регистрации (после `beginSessionOp`, до
`saveSessionStart`); внутри Ready (`waitWorkerReady`); при запуске процесса
и пробе пути (`confirmSessionExecutor` — проверка до `Start` и после
возврата, остановка исполнителя при отмене); непосредственно перед
сохранением `running` (`sessionCancelledOrdered` под `sessionMu`).

## Реализация

`internal/daemon/connection.go`: порядок регистрации в start/restart,
`failCancelledBeforeStart`, `sessionCancelledOrdered` перед публикацией
`running`. `internal/daemon/server.go`: `op.cancel()` под `sessionMu` в
`preemptSession`. Тесты: `internal/daemon/audit_c06_test.go` (устаревшая
и актуальная ревизия Stop, запрет доступа, отказ записи, два клиента,
один ID с разными параметрами, потеря ответа Stop и повтор после
reconnect, задержка Stop под нагрузкой).

## Открытые вопросы (не закрыты этим ADR)

1. Задержка Stop под нагрузкой измерена локально (Windows, без `-race`);
   `-race -count=100` — за Linux CI runner (нет gcc локально).
2. Потеря ответа Stop и повтор после reconnect покрыты на уровне журнала
   (идемпотентный повтор); транспортный уровень повторного соединения —
   отдельная проверка (E01–E04, PR 08).