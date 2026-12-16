# bypass-manager

[![Go CI](https://github.com/Blazeeers/bypass-manager/actions/workflows/go-ci.yml/badge.svg?branch=Go-migration)](https://github.com/Blazeeers/bypass-manager/actions/workflows/go-ci.yml?query=branch%3AGo-migration)
[![Go 1.27](https://img.shields.io/badge/Go-1.27-007D9C?logo=go&logoColor=white)](go.mod)
[![MIT](https://img.shields.io/badge/license-MIT-356849)](LICENSE)

**Локальное ядро на Go для управления сетевыми профилями в Linux и Windows.** Оно запускается отдельным процессом. CLI и будущие интеграции Tray и Omarchy обращаются к нему через JSON-RPC 2.0. Версия API согласуется при подключении, поэтому клиент может проверить совместимость с запущенной сборкой.

**Статус — разработка в `Go-migration`.** Уже можно собрать демон, проверить его готовность, прочитать состояние и получать события. Управление реальным подключением, применение системных настроек и смена версии ядра через updater пока недоступны. Этот репозиторий содержит один Go-модуль без внешних зависимостей.

[Быстрый старт](#start) · [Архитектура](#architecture) · [API v1](docs/api.md) · [Матрица готовности](docs/progress/READINESS.md) · [Решение о передаче](docs/progress/CORE-ACCEPTANCE.md) · [Очередь работ](docs/progress/NEXT.md) · [План разработки](docs/GO-PLAN.md)

<a id="start"></a>
## Быстрый старт

Нужен Go 1.27. Все команды выполняются из корня репозитория. Для проверки используйте отдельный каталог профиля.

```sh
git clone --branch Go-migration --single-branch https://github.com/Blazeeers/bypass-manager.git
cd bypass-manager
go build -trimpath -o bin/ ./cmd/...
```

### Linux · Bash

В первом терминале запустите демон.

```bash
./bin/bypass-manager serve -data-dir "$PWD/.run/demo"
```

Во втором терминале из того же каталога проверьте состояние.

```bash
./bin/bypass-ctl status -data-dir "$PWD/.run/demo" -timeout 5s
```

### Windows · PowerShell

В первом окне запустите демон.

```powershell
.\bin\bypass-manager.exe serve -data-dir "$PWD\.run\demo"
```

Во втором окне откройте тот же каталог репозитория и выполните команду.

```powershell
.\bin\bypass-ctl.exe status -data-dir "$PWD\.run\demo" -timeout 5s
```

Команда возвращает JSON с объектами `hello` и `health`. Значение `health.status = "ok"` означает, что доступны хранилище и дочерний процесс. При `degraded` проверьте `health.readiness.storage` и `health.readiness.worker`. Для остановки нажмите **Ctrl+C** в окне демона. Второй экземпляр с тем же профилем получит отказ.

<a id="architecture"></a>
## Архитектура

```mermaid
flowchart TD
    CLI["bypass-ctl"] --> IPC["Локальный API v1"]
    Apps["Tray и Omarchy"] -.-> IPC
    IPC --> Daemon["bypass-manager serve"]
    Daemon --> State["Состояние профиля и журнал"]
    Daemon --> Jobs["Задания и события"]
    Daemon --> Supervisor["Надзор за процессом"]
    Supervisor --> Worker["bypass-manager worker"]
    Updater["bypass-updater"] -.-> Daemon
```

Пунктир показывает планируемые интеграции. В Linux клиент подключается через Unix-сокет, в Windows — через TCP на `127.0.0.1` с токеном сеанса. Параметры подключения хранятся в `endpoint.json` внутри каталога профиля. Не публикуйте этот файл.

| Программа | Назначение |
|---|---|
| `bypass-manager` | Запускает демон и управляет жизненным циклом диагностического worker. Роль `worker` предназначена для внутреннего запуска. |
| `bypass-ctl` | Версия клиента (`version`), сведения о демоне (`status`), запуск проверок (`check`), чтение и отмена заданий (`jobs`, `job`, `cancel`), результат операции (`operation`). Коды выхода — в справке команды. |
| `bypass-updater` | Запускает отдельный API через `bypass-updater serve -data-dir <профиль>`. Читает журнал и проверяет подпись локальных метаданных. Для проверки логики установки и возврата предусмотрен отдельный режим `-simulate`. Бинарники он не заменяет. |
| `devcheck` | Проверяет границы импортов командой `arch` и структуру матрицы совместимости командой `parity`. |

## Что доступно через API

В [контракте v1](contracts/ipc/v1/registry.json) описано 35 методов. В текущей сборке есть тридцать три обработчика (добавлены transfer.analyze/export/import/restore, catalog.update и system.elevated — W2 elevated-операция через помощника: Windows делегирует повышенному хэлперу через UAC, другие ОС возвращают `FEATURE_UNAVAILABLE`). Неподключённые методы возвращают `FEATURE_UNAVAILABLE`. При согласовании версий клиенту следует проверять `hello.capabilities`.

| Задача | Методы | Поведение |
|---|---|---|
| Подключение и диагностика | `core.hello`, `core.health` | Согласование версии, возможности сервиса, готовность хранилища и worker |
| Снимок и подписка | `state.get`, `events.subscribe` | Снимок содержит `instance_id` и `event_seq`. События приходят по отдельному соединению. При смене экземпляра клиент обновляет снимок. |
| Проверки | `checks.run` | Задание в очереди с `operation_id` и целями http/https; исполнитель — worker-процесс. Повтор с тем же ключом не создаёт вторую работу. |
| Настройки | `settings.get`, `settings.patch` | Чтение (маскирование секретов) и патч с проверкой ревизии (`STALE_REVISION`); повтор с тем же ключом не удваивает эффект. |
| Профили | `profiles.list`, `profiles.apply` | Список профилей и выбор с проверкой ревизии настроек. |
| Соединение | `connection.nodes`, `connection.select` | Узлы каталога с ревизией; выбор узла с проверкой ревизий настроек и каталога. |
| Сеанс | `connection.start`, `connection.stop`, `connection.restart` | Запись состояния сеанса и перезапуск worker с ожиданием готовности. Реальное сетевое подключение пока недоступно. |
| Аварийная остановка | `panic.disable_all` | Останов собственных действий (надзор, сеанс); повтор безопасен. |
| Обновление | `updater.hello`, `updater.status`, `updater.check`, `updater.policy.get/set` | Наблюдение и политика обновлений; проверка с переносом при недоступности источника. |
| Транзакция обновления | `core.prepare_update`, `core.abort_update`, `core.commit_update` | Подготовка/отмена/фиксация транзакции; чужая транзакция отклоняется, сеанс не прерывается. |
| Фоновые задания | `jobs.list`, `jobs.get`, `jobs.cancel` | Фильтрация, чтение и отмена заданий той же очереди. Запуск других системных заданий ещё в разработке. |
| Результат операции | `operations.get` | Поиск по `operation_id`. Результат отмены можно повторно получить после перезапуска. |

## Устройство репозитория

| Каталог | Содержимое |
|---|---|
| [cmd](cmd) | Точки входа программ |
| [contracts](contracts) | Схемы IPC, примеры сообщений и матрица совместимости |
| [internal/domain](internal/domain) | Разбор ссылок и подписок, маршрутизация, генерация конфигураций, политики и маскирование секретов |
| [internal/kernel](internal/kernel) | Очереди, события, операции, согласование состояния и перенос настроек |
| [internal/daemon](internal/daemon), [client](internal/client), [transport](internal/transport) | Сервер, клиентская библиотека и локальные соединения |
| [internal/storage](internal/storage), [migration](internal/migration) | Состояние профиля, журнал и преобразования данных |
| [internal/platform](internal/platform), [update](internal/update), [packaging](packaging) | Адаптеры ОС, проверка пакетов и логика обновления на разных стадиях интеграции |
| [tests](tests), [testdata](testdata) | Интеграционные сценарии, тестовые профили и эталонные JSON |

## Проверка изменений

```sh
go vet -tags integration ./...
go test -tags integration -count=1 -timeout 180s ./...
go run ./cmd/devcheck arch
go run ./cmd/devcheck parity
```

В Linux с включённым cgo и C-компилятором дополнительно выполните `go test -race -tags integration ./...`. Тесты с изменением системных настроек предназначены для одноразовых виртуальных машин. Подробности есть в [руководстве по разработке](CONTRIBUTING.md).

[Как сообщить об уязвимости](SECURITY.md) · [Лицензия MIT](LICENSE)
