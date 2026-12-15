> Историческая сводка. [Текущий аудит](AUDIT-3f0709f.md).

# STATUS — состояние проекта Go-реализация

Дата: 14.12.2026 (вечер). Ветка: Go-migration (SHA 6c354b7 + изменения
рабочего дерева этапа 0 и 2, не закоммичены по правилу сессии).

## Сводка

| Область | Состояние |
|---------|-----------|
| Подготовка репозитория (этап 0) | выполнено (см. SETUP-REPORT.md) |
| План (docs/GO-PLAN.md) | **отсутствует** — работа по этапам ROADMAP |
| Go-модуль, CLI (version/help/serve), buildinfo | реализовано, тесты зелёные |
| Ядро-каркас (этап 2 ROADMAP): protocol/transport/kernel/storage/daemon/client | реализовано, тесты зелёные |
| Микроядро (модули, supervisor, worker'ы), домен | не начато (этапы 3–4 ROADMAP) |
| Дифференциальные тесты | не начаты |
| CI Go | go-ci.yml создан, не запускался в GitHub (нет push) |

## Числа

- Go-юнит-тесты: 8 пакетов (protocol, transport, kernel, storage, daemon,
  client, cmd, buildinfo) — все зелёные (прогон 14.12.2026, windows/amd64;
  linux build/vet — cross-компиляция).
- Интеграционные тесты (build-tag `integration`): 5 — зелёные.
- Задачи в progress/tasks.tsv: 8 VERIFIED (R2-01…R2-08), 2 TODO (R2-09,
  R2-10). Идентификаторы временные до появления GO-PLAN.md.

## Известные расхождения с Python-эталоном (каркас)

- `core.health.readiness.worker` — условный `true` (worker-процессов в
  каркасе нет); при переносе health зафиксировать в parity.tsv.
- Канал событий (events.subscribe) не реализован (R2-09).
- Реестр методов — подмножество API v1 (обнаружение + state.get).

## Источники правды

- Задачи: [progress/tasks.tsv](progress/NEXT.md).
- История: [progress/HISTORY.md](progress/HISTORY.md).
- Следующий шаг: [progress/NEXT.md](progress/NEXT.md).