> Историческая запись. [Действующий журнал](../../progress/NEXT.md).

# NEXT — входная точка новой сессии

Дата: 14.12.2026 (вечер). Ветка: Go-migration. Читать перед работой: этот
файл, docs/go/README.md, DEVELOPMENT.md, docs/go/progress/tasks.tsv.

## Контекст одной строкой

Этап 0 (подготовка) и этап 2 ROADMAP (ядро-каркас) выполнены: Go-модуль с
protocol/transport/kernel/storage/daemon/client, CLI (version/help/serve),
юнит- и интеграционные тесты зелёные.

## Блокеры

1. **docs/GO-PLAN.md отсутствует** (решение владельца от 14.12.2026 —
   работать без плана по этапам ROADMAP). Идентификаторы задач R2-xx —
   временные; при появлении плана сопоставить с A01–K04.
2. **Race-детектор недоступен на рабочей машине Windows** (нет gcc/cgo);
   гонки проверяются только в CI на Linux.

## Что уже сделано

- Этап 0: go/-модуль, документация docs/go/ (включая ADR-001…015),
  go-ci.yml, .gitignore, README, QWEN.md — см. SETUP-REPORT.md.
- Этап 2 (ядро-каркас): internal/{protocol,transport,kernel,storage,daemon,
  client}, CLI serve, интеграционные тесты (build-tag `integration`).
  Протокол зеркалит Python-эталон (LF-кадры, строгий разбор, kind-коды
  ошибок, hello/negotiate, endpoint.json, блокировка профиля).

## Проверенное окружение

- Go 1.27.4 windows/amd64, git 2.55.0.windows.3.
- Из go/: gofmt -l (пусто), go vet ./..., go test ./... — ok;
  go test -tags integration ./tests/integration/ — ok;
  cross-build linux/windows — ok; smoke `serve` — endpoint.json создан.
- go test -race — недоступен локально (см. блокеры).

## Следующий шаг

R2-09 (канал событий IPC: events.subscribe) — первая незавершённая задача
с удовлетворёнными зависимостями. Либо дождаться GO-PLAN.md и пересобрать
приоритеты из него.

## Правила сессии

Полный список — в корневом QWEN.md. Кратко: ветка Go-migration, команды Go
из go/, без push/merge/commit без просьбы, прогресс обновлять в конце.