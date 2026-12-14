# go/ — новое ядро bypass-manager на Go

Новая реализация ядра bypass-manager (миграция с Python, ветка `Go-migration`).
Python-реализация (`src/`, `packages/`, `apps/`) сохранена без изменений и
является историческим эталоном поведения; подробности — в
[docs/go/BASELINE.md](../docs/go/BASELINE.md).

Документация новой реализации: [docs/go/](../docs/go/README.md). План
разработки: [docs/GO-PLAN.md](../docs/GO-PLAN.md) (добавлен 14.12.2026);
журнал выполнения — [docs/progress/NEXT.md](../docs/progress/NEXT.md).

## Текущее состояние

Реализовано (каркас + фаза B плана docs/GO-PLAN.md):

- `cmd/bypass-manager` — точка входа: команды `version`, `help`, `serve`
  (демон JSON-RPC API v1); коды выхода (0 — успех, 2 — неверные аргументы);
- `cmd/devcheck` — проверочные команды (GO-PLAN §6): реализована `arch`
  (границы импортов); остальные подкоманды появляются по карточкам плана;
- `internal/buildinfo` — сведения о сборке (версия `dev`, commit, версия API,
  ОС, архитектура, версия Go); ldflags-переменные задокументированы в пакете;
- `internal/protocol`, `internal/transport`, `internal/kernel`,
  `internal/storage`, `internal/daemon`, `internal/client` — каркас ядра
  (этап 2 ROADMAP, см. docs/go/STATUS.md);
- `internal/depguard` — правила границ импортов и разбор графа `go list`;
- `internal/observability` — структурированные события (ограниченный набор
  атрибутов) и маскирование секретов (карточка B04);
- `internal/testkit` — изоляция профилей/каналов/среды/часов, помощник из
  тестового бинарника (карточка B03);
- `tests/integration` — интеграционные тесты (build-tag `integration`).

Остальные каталоги целевой структуры (`internal/domain`, `internal/rpc`,
`internal/supervisor`, `internal/worker`, `internal/migration`,
`internal/platform`, `internal/update`, `cmd/bypass-ctl`,
`cmd/bypass-updater`, `sdk/`, `packaging/`) **пока не созданы**: пустые
Go-пакеты не плодим, создаём по мере появления функциональности. Целевая
структура зафиксирована в [docs/go/ARCHITECTURE.md](../docs/go/ARCHITECTURE.md).

## Зависимости и лицензии

Внешних зависимостей нет: только стандартная библиотека и пакеты модуля.
Лицензия проекта — MIT (корневой LICENSE). CI (задание `deps`) роняет
сборку при появлении внешнего модуля без записи лицензии — при добавлении
зависимости обновите этот раздел и `.github/workflows/go-ci.yml`.

## Сборка и тесты

Все команды выполняются из каталога `go/`:

```bash
go build ./...
go test -count=1 ./...
go run ./cmd/bypass-manager version
go run ./cmd/bypass-manager help
go run ./cmd/devcheck arch        # границы импортов (GO-PLAN §6)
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