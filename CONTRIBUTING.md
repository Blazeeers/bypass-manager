# Разработка bypass-manager

Исправления ядра ведём в `Go-migration`. Проверьте текущую ветку командой `git branch --show-current` и состояние дерева командой `git status --short`. Все команды ниже выполняются в корне модуля с Go 1.27.

[Путеводитель по коду](docs/DEVELOPERS.md) · [Сборка](docs/quickstart.md) · [Указатель документации](docs/README.md)

## Проверка изменений

Воспроизведите дефект на временном профиле. Добавьте регрессионный тест к затронутому пакету. После правки выполните проверки.

```sh
gofmt -l .
go mod verify
go mod tidy -diff
go vet -tags integration ./...
go test -count=1 -timeout 180s ./...
go test -tags integration -count=1 -timeout 180s ./tests/integration
go run ./cmd/devcheck arch
go run ./cmd/devcheck parity
go build -trimpath -o bin/ ./cmd/...
git diff --check
```

На Linux с cgo и C-компилятором запустите `go test -race -tags integration -count=1 -timeout 180s ./...`. Интеграционные тесты требуют локального IPC. Тесты архитектуры и SHA-256 в `internal/component` не зависят от архитектуры хоста; `go test ./...` должен проходить и на не-amd64. Проверки с тегом `system` проводить только на отдельной VM со снимком. Пропуск не подтверждает работоспособность.

## Контракты и тестовые данные

- Публичные параметры меняются в [registry.json](contracts/ipc/v1/registry.json). Файл встраивается при сборке. Обновите схемы, примеры и [описание API](docs/api.md) вместе с кодом.
- Новый метод остаётся недоступным, пока у него нет обработчика и проверок. Изменение совместимости оформите в [архитектурных решениях](docs/adr).
- В [материалах для тестов](testdata) используйте только синтетические профили. Проверяйте миграцию повторно на уже преобразованных данных.
- В [матрице](contracts/parity.tsv) отмечайте реализованные сценарии по результатам тестов. `devcheck parity` проверяет структуру таблицы, уникальность ID и согласованность статусов. Он не подтверждает выполнение всех сценариев.
- Изменение поведения сеанса (состояния, переходы, события) обновляйте в [contracts/behavior/session.json](contracts/behavior/session.json) и [session.mmd](contracts/behavior/session.mmd); `TestSessionBehavior` проверяет полноту 24 пар state×action и актуальность Mermaid-графа, а `TestSessionSequenceInvariants` — детерминированные последовательности с фиксированными seed (1, 2, 3, 42) и инварианты revision/generation.

Список приоритетов находится в [NEXT.md](docs/progress/NEXT.md).
