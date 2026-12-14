# SETUP-REPORT — отчёт о подготовке репозитория к Go-миграции

- **Исходный commit SHA:** `6c354b78ef5580f36fa00ebe1c3b1f518d20b246`
- **Ветка:** `Go-migration` (локально создана через fetch из
  `origin/Go-migration`; на remote указывала на тот же SHA, что main)
- **Дата:** 14.12.2026
- **Режим:** по решению владельца — «без плана (GO-PLAN.md отсутствует),
  только фундамент»; Go-тулчейн установлен с разрешения владельца.

## Выполненные работы

1. Аудит: ветка, git status, remote, структура, workflows, документация,
   инвентаризация Python-ядра (BASELINE.md).
2. Go-модуль `go/`: go.mod (go 1.27), `cmd/bypass-manager` (version/help,
   exit codes 0/2), `internal/buildinfo` (версия dev, commit, API v1, ОС,
   arch, версия Go; ldflags), тесты.
3. Документация `docs/go/`: README, BASELINE, ARCHITECTURE (7 Mermaid-
   диаграмм), adr/ (шаблон + ADR-001…ADR-015), DEVELOPMENT, TESTING, ROADMAP,
   STATUS, progress/ (NEXT.md, tasks.tsv, HISTORY.md), SETUP-REPORT.
4. `go/contracts/parity.tsv` — заголовок матрицы совместимости (инвентари-
   зация отложена: нет GO-PLAN.md).
5. CI: `.github/workflows/go-ci.yml` (push Go-migration, PR, workflow_dispatch;
   ubuntu+windows; gofmt, go mod verify, go vet, go test, go build, проверка
   go.mod/go.sum после tidy, race на Linux, cross-build, артефакт отчёта;
   permissions: contents: read).
6. `.gitignore` — Go-секция (бинарники, coverage, профили, test-report,
   временные каталоги, локальные логи/секреты); Python-правила сохранены;
   go.mod/go.sum не игнорируются. `.editorconfig`/`.gitattributes` в
   репозитории отсутствуют — не создавались.
7. `README.md` — компактный раздел о ветке Go-migration в начале.
8. `QWEN.md` — создан (правила Go-миграции; в репозитории ранее отсутствовал).

## Созданные файлы

- `go/go.mod`, `go/README.md`, `go/contracts/parity.tsv`
- `go/cmd/bypass-manager/{main.go,main_test.go}`
- `go/internal/buildinfo/{buildinfo.go,buildinfo_test.go}`
- `docs/go/{README.md,BASELINE.md,ARCHITECTURE.md,DEVELOPMENT.md,TESTING.md,ROADMAP.md,STATUS.md,SETUP-REPORT.md}`
- `docs/go/adr/{TEMPLATE.md,ADR-001…ADR-015}` (16 файлов)
- `docs/go/progress/{NEXT.md,tasks.tsv,HISTORY.md}`
- `.github/workflows/go-ci.yml`, `QWEN.md`

## Изменённые файлы

- `.gitignore` (добавлена Go-секция)
- `README.md` (добавлен раздел о ветке Go-migration)

Python-реализация, существующие тесты, документация и workflows не
изменялись и не удалялись.

## Принятые архитектурные решения

Accepted: ADR-001 (Go), ADR-003 (один модуль), ADR-011 (Python-эталон),
ADR-013 (ветка Go-migration). Proposed: ADR-002, 004–010, 012, 014, 015
(ожидают подтверждения реализацией/измерениями).

## Результаты сборки и тестов (14.12.2026, windows/amd64)

| Проверка | Результат |
|----------|-----------|
| `go version` | go1.27.4 windows/amd64 |
| `go mod tidy` / `go mod verify` | OK / all modules verified |
| `gofmt -l .` | пусто (после `gofmt -w`; исходная запись была CRLF) |
| `go vet ./...` | OK |
| `go test -count=1 ./...` | ok cmd/bypass-manager, ok internal/buildinfo (10 кейсов) |
| `go build ./...` | OK |
| `go test -race ./...` | **недоступен**: нет gcc/cgo на Windows (блокирующее обстоятельство; CI гоняет race на Linux) |
| cross-build GOOS=linux / GOOS=windows | OK (кросс-компиляция не заменяет тесты на ОС) |
| `go run ./cmd/bypass-manager version` | `bypass-manager dev (unknown, api v1, go1.27.4, windows/amd64)` |
| `go run ./cmd/bypass-manager help` | справка, exit 0 |
| `go run ./cmd/bypass-manager bogus` | ошибка + справка, exit 2 |
| Python-ядро: `.venv` pytest (Python 3.12.10) | **1716 passed, 33 skipped, 86 subtests passed, 33.64s** |

## Результаты инвентаризации

См. [BASELINE.md](BASELINE.md). Ключевое: ядро (core/domain 20 модулей,
services, daemon 13 модулей, manifest, platforms), packages (ipc-client,
updater), apps (tray, omarchy), tools, ~60 тест-модулей, CI-матрица.
Ограничения: системные адаптеры демона не подключены (FEATURE_UNAVAILABLE),
приложения не на IPC-клиенте, релиз v0.2.0 не опубликован.

## Обнаруженные проблемы и блокирующие обстоятельства

1. **docs/GO-PLAN.md отсутствует** (репозиторий + диски). Задачи A01–K04 не
   переносимы; tasks.tsv намеренно пуст. Решение владельца: работать без плана.
2. **Ветка Go-migration отсутствовала локально** — создана из origin.
3. **race-детектор недоступен на рабочей машине** (нет gcc).
4. CI-ревизия: существующий ci.yml не публикует релизы автоматически
   (релиз — ручная процедура docs/RELEASE.md); риск отсутствует. PR из
   Go-migration триггерит Python-CI (стоимость раннера — принято, ADR-013).

## Невыполненные проверки

- `go test -race` локально (см. выше).
- Полные тесты приложений (tray/omarchy) — не запускались (только ядро).
- CI в GitHub — не запускался (push запрещён; workflow проверен только
  синтаксически).

## Рекомендации перед началом разработки

1. Создать/восстановить docs/GO-PLAN.md и заполнить tasks.tsv/parity.tsv.
2. Установить mingw (или строить race-проверки только в CI) для локального
   `go test -race`.
3. Первую проверку go-ci.yml выполнить push'ем ветки (по решению владельца).

## Следующая задача согласно GO-PLAN.md

Не определима: план отсутствует. См. [progress/NEXT.md](progress/NEXT.md) —
первый шаг: создание GO-PLAN.md.