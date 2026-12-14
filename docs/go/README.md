# Документация Go-реализации (docs/go/)

Документация новой Go-реализации ядра bypass-manager (ветка `Go-migration`).
Python-реализация сохранена в существующих путях (`src/`, `packages/`,
`apps/`, `tests/`) и служит эталоном поведения.

## Действующие документы

| Документ | О чём |
|----------|-------|
| [BASELINE.md](BASELINE.md) | инвентаризация исходного состояния Python-проекта (эталоном) |
| [ARCHITECTURE.md](ARCHITECTURE.md) | целевая гибридная микроядерная архитектура, границы, диаграммы |
| [adr/](adr/TEMPLATE.md) | архитектурные решения (ADR-001…ADR-015) и шаблон |
| [DEVELOPMENT.md](DEVELOPMENT.md) | инструкции по разработке на Go |
| [TESTING.md](TESTING.md) | стратегия тестирования |
| [ROADMAP.md](ROADMAP.md) | этапы развития Go-реализации |
| [STATUS.md](STATUS.md) | текущее состояние проекта |
| [progress/NEXT.md](progress/NEXT.md) | что делать дальше (входная точка новой сессии) |
| [progress/tasks.tsv](progress/tasks.tsv) | реестр задач |
| [progress/HISTORY.md](progress/HISTORY.md) | история выполненных этапов |
| [SETUP-REPORT.md](SETUP-REPORT.md) | отчёт о подготовке репозитория |

Планируемые документы (создаются по мере появления соответствующей
функциональности, на этапе подготовки не созданы): MIGRATION.md,
SECURITY.md, COMPATIBILITY.md, PERFORMANCE.md, `api/`, `releases/`.

## Связанные документы вне docs/go/

- [docs/GO-PLAN.md](../GO-PLAN.md) — основной план разработки Go-ядра
  (добавлен 14.12.2026). Журнал выполнения по плану — `docs/progress/`
  (корень репозитория); этот каталог `docs/go/progress/` — история прежней
  работы по ROADMAP (R2-xx).
- [docs/CONTRACT.md](../CONTRACT.md), [docs/IPC.md](../IPC.md) — контракты
  Python-ядра (эталон API/IPC для переноса).
- [docs/decisions.md](../decisions.md) — журнал решений Python-проекта
  (D-001…D-060); ADR Go-реализации нумеруются отдельно (ADR-001…).
- [go/contracts/parity.tsv](../../go/contracts/parity.tsv) — матрица
  функциональной совместимости.

## Правила

- Вся документация Go-реализации — в `docs/go/`; основной план — `docs/GO-PLAN.md`.
- Все пути исходного кода Go в документации относительны каталога `go/`.
- Команды Go выполняются из каталога `go/`, если явно не указано иное.
- Запланированное и фактически реализованное различается явно.