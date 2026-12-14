# ROADMAP — этапы развития Go-реализации

Этапы подготовки и разработки. Детальный план задач (идентификаторы A01–K04)
должен быть зафиксирован в **docs/GO-PLAN.md** — на момент подготовки
репозитория план не создан (см. [progress/NEXT.md](progress/NEXT.md));
до его появления детальные задачи не декларируются.

## Этап 0 — Подготовка репозитория (выполнен, 14.12.2026)

Каталог `go/`, module, минимальный CLI, buildinfo, документация, ADR,
CI go-ci.yml, правила прогресса. Отчёт — [SETUP-REPORT.md](SETUP-REPORT.md).

## Этап 1 — План и контракт (заблокирован отсутствием GO-PLAN.md)

- Создать/восстановить docs/GO-PLAN.md (фазы, задачи A01–K04).
- Заполнить progress/tasks.tsv из плана.
- Инвентаризация parity.tsv по Python-функциям.
- Контракт API v1 (protocol) на основе docs/IPC.md/CONTRACT.md эталона.

## Этап 2 — Ядро-каркас

- internal/{kernel,protocol,transport,daemon}: реестр модулей, шина
  событий, JSON-RPC сервер, hello/capabilities.
- internal/storage: состояние, журнал, атомарность.
- Integration-тесты daemon↔client.

## Этап 3 — Домен (перенос с дифференциальными тестами)

- internal/domain: links, xrayconfig, xraygeneration, routes, presets,
  wizard, guard, health, versions, migrate, transfer, secrets, blocked.
- fixtures/legacy из Python-корпусов; differential-тесты (ADR-012).

## Этап 4 — Worker и supervisor

- internal/{supervisor,worker}: жизненный цикл, handshake/heartbeat,
  перезапуск, graceful shutdown. Платформенные worker'ы (установка, TUN,
  DPI, health-пробы) — internal/platform.

## Этап 5 — Update и миграция приложений

- internal/update + cmd/bypass-updater (фазы, откат).
- cmd/bypass-ctl; перевод приложений на API (ADR-015).

## Этап 6 — Паритет и удаление Python

- Подтверждение паритета (parity.tsv — все DONE), этап удаления Python-кода
  (отдельное решение владельца).

Публикация релизов — только ручная процедура, не из Go-migration.