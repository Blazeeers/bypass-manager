# go/ — новое ядро bypass-manager на Go

Новая реализация ядра bypass-manager (миграция с Python, ветка `Go-migration`).
Python-реализация (`src/`, `packages/`, `apps/`) сохранена без изменений и
является историческим эталоном поведения; подробности — в
[docs/go/BASELINE.md](../docs/go/BASELINE.md).

Документация новой реализации: [docs/go/](../docs/go/README.md). План
разработки: [docs/GO-PLAN.md](../docs/GO-PLAN.md) — **на момент подготовки
репозитория план не создан** (см. [docs/go/progress/NEXT.md](../docs/go/progress/NEXT.md)).

## Текущее состояние

Реализовано (этап подготовки):

- `cmd/bypass-manager` — точка входа: команды `version`, `help`, коды выхода
  (0 — успех, 2 — неверные аргументы);
- `internal/buildinfo` — сведения о сборке (версия `dev`, commit, версия API,
  ОС, архитектура, версия Go); ldflags-переменные задокументированы в пакете.

Остальные каталог целевой структуры (`internal/domain`, `internal/kernel`,
`internal/daemon`, `internal/protocol`, `internal/rpc`, `internal/transport`,
`internal/client`, `internal/supervisor`, `internal/worker`, `internal/storage`,
`internal/migration`, `internal/platform`, `internal/update`,
`internal/observability`, `internal/testkit`, `cmd/bypass-ctl`,
`cmd/bypass-updater`, `cmd/devcheck`, `sdk/`, `tests/`, `packaging/`,
`scripts/`, `fixtures/`) **пока не созданы**: пустые Go-пакеты не плодим,
создаём по мере появления функциональности. Целевая структура зафиксирована
в [docs/go/ARCHITECTURE.md](../docs/go/ARCHITECTURE.md).

## Сборка и тесты

Все команды выполняются из каталога `go/`:

```bash
go build ./...
go test -count=1 ./...
go run ./cmd/bypass-manager version
go run ./cmd/bypass-manager help
```

Форматирование — `gofmt` (проверка `gofmt -l .` должна быть пустой).
Стратегия тестирования — [docs/go/TESTING.md](../docs/go/TESTING.md).

## Module path и будущий перенос в корень

Сейчас module path — `github.com/Blazeeers/bypass-manager/go` (каталог `go/`
внутри репозитория). После завершения миграции содержимое `go/` планируется
перенести в корень репозитория; тогда module path сменится на
`github.com/Blazeeers/bypass-manager`. Порядок обновления (отдельный этап,
вне текущей подготовки):

1. `git mv go/* .` (сохранением истории), удаление пустого `go/`;
2. `go mod edit -module github.com/Blazeeers/bypass-manager`;
3. массовая замена префикса импортов
   `github.com/Blazeeers/bypass-manager/go/` → `github.com/Blazeeers/bypass-manager/`
   (например, `gofmt`-независимая замена по всем `*.go`);
4. `go mod tidy && go build ./... && go test ./...`;
5. обновление CI (working-directory) и документации.

Горизонтальный каталог `go/` в module path — временная мера до переноса.