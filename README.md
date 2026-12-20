# bypass-manager

> Ветка разработки. [Состояние приёмки, команды модулей, импорт и ограничения](docs/progress/ACCEPTANCE-97bf412.md). Выпуск пока не одобрен.

[Экспериментальный Linux TUN и Kill Switch для одного адреса или сетевого пространства](docs/adr/ADR-023-linux-guard.md) работают в выделенном сетевом пространстве. Включение и снятие защиты выполняются отдельно.


[![Go CI](https://github.com/Blazeeers/bypass-manager/actions/workflows/go-ci.yml/badge.svg?branch=Go-migration)](https://github.com/Blazeeers/bypass-manager/actions/workflows/go-ci.yml?query=branch%3AGo-migration)
[![Go 1.27](https://img.shields.io/badge/Go-1.27-007D9C?logo=go&logoColor=white)](go.mod)
[![MIT](https://img.shields.io/badge/license-MIT-356849)](LICENSE)

**Локальное ядро на Go для управления сетевыми профилями в Linux и Windows.** Оно запускается отдельным процессом. CLI и будущие интеграции Tray и Omarchy обращаются к нему через JSON-RPC 2.0. Версия API согласуется при подключении, поэтому клиент может проверить совместимость с запущенной сборкой.

**Статус — разработка в `Go-migration`.** Демон управляет профилями и задачами, проверяет контрольный HTTP-путь и поддерживает обновление из подписанного локального комплекта. Для Xray и sing-box доступны локальный SOCKS5 и выборочная IPv4-маршрутизация через Windows TUN. [Настройка компонентов](docs/EXTERNAL.md). [Установка и откат](docs/INSTALL.md). Матрица возможностей по ОС, архитектурам и режимам — [CAPABILITIES](docs/progress/CAPABILITIES.md).

[Быстрый старт](#start) · [Архитектура](#architecture) · [API v1](docs/api.md) · [Возможности по ОС](docs/progress/CAPABILITIES.md) · [Матрица готовности](docs/progress/READINESS.md) · [Решение о передаче](docs/progress/CORE-ACCEPTANCE.md) · [Очередь работ](docs/progress/NEXT.md) · [План разработки](docs/GO-PLAN.md)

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
| `bypass-ctl` | Клиент API и диагностика: `version`, `status`, `doctor` (read-only проверка готовности), `state`, `settings`/`set`, `profiles`/`apply`, `nodes`/`select`, `start`/`stop`/`restart`, `panic`/`resume`, `elevated`, `events`, `catalog`, `transfer-*`, `updater-*`, `jobs`/`job`/`cancel`, `operation`, `explain` (read-only объяснение операции по ID: причина и безопасное следующее действие). Полная справка и коды выхода — `bypass-ctl help`. |
| `bypass-updater` | Два режима: (1) `serve -data-dir <профиль>` и `-simulate` — отдельный API/проверка логики и журнала без замены бинарников; (2) реальная установка/откат без `-simulate` — `install -data-dir ... -install-id ... -version ... -kit-dir ... -candidate-dir ... -meta ...` и `rollback ...` заменяют комплект, требуют остановленного демона и отдельного updater-каталога; пример — [docs/INSTALL.md](docs/INSTALL.md). |
| `devcheck` | Проверяет границы импортов командой `arch` и структуру матрицы совместимости командой `parity`. |

## Что доступно через API

В [контракте v1](contracts/ipc/v1/registry.json) описано 54 метода (45 core и 9 updater). Проверяйте `hello.capabilities` при подключении. Доступность зависит от платформы и роли процесса. Для `system.elevated` требуется Windows.

| Задача | Методы | Поведение |
|---|---|---|
| Подключение и диагностика | `core.hello`, `core.health` | Согласование версии, возможности сервиса, готовность хранилища и worker |
| Снимок и подписка | `state.get`, `events.subscribe` | Снимок содержит `instance_id` и `event_seq`. События приходят по отдельному соединению. При смене экземпляра клиент обновляет снимок. |
| Проверки | `checks.run` | Задание в очереди с `operation_id` и целями http/https; исполнитель — worker-процесс. Повтор с тем же ключом не создаёт вторую работу. |
| Настройки | `settings.get`, `settings.patch` | Чтение (маскирование секретов) и патч с проверкой ревизии (`STALE_REVISION`); повтор с тем же ключом не удваивает эффект. |
| Профили | `profiles.list`, `profiles.apply` | Список профилей и выбор с проверкой ревизии настроек. |
| Соединение | `connection.nodes`, `connection.select` | Узлы каталога с ревизией; выбор узла с проверкой ревизий настроек и каталога. |
| Сеанс | `connection.start`, `connection.stop`, `connection.restart` | При запуске через engine проверяется HTTP-путь. Текущее состояние доступно в `core.health.readiness.http_path`. |
| Аварийная остановка | `panic.disable_all`, `panic.resume` | Останов собственных действий (надзор, сеанс) сохраняется после перезапуска; `panic.resume` явно возобновляет worker. Повтор безопасен. |
| Перенос профиля | `transfer.analyze`, `transfer.export`, `transfer.import`, `transfer.restore` | Анализ, защищённый экспорт/импорт с резервом и манифестом, восстановление резерва новой ревизией; повтор по `operation_id` идемпотентен. |
| Каталог узлов | `catalog.update` | Фоновое обновление каталога из локального JSON-файла с проверкой кандидата до замены и отменой задания. |
| Сервисные модули | `modules.runtime.status/start/stop/restart`, `modules.profiles.list/validate/select`, `modules.settings.get/update`, `modules.credentials.get` | Опциональные сервисные пакеты (zapret2, tg-ws-proxy): жизненный цикл с lease и поколениями, каталог профилей с откатом, типизированные настройки с ревизией, защищённая выдача параметров подключения. Готовность подтверждает адаптер, не PID. |
| Elevated-операции | `system.elevated` | Фиксированные `tun_create`/`tun_remove`/`service_start`/`service_stop` через помощника; на Windows — UAC-делегирование, на других ОС — `FEATURE_UNAVAILABLE`. |
| Обновление | `updater.hello`, `updater.status`, `updater.check`, `updater.policy.get/set`, `updater.install`, `updater.rollback` | Проверка подписи, установка комплекта и возврат предыдущей версии через самостоятельный обновлятор при остановленном демоне. |
| Транзакция обновления | `core.prepare_update`, `core.abort_update`, `core.commit_update` | Подготовка/отмена/фиксация транзакции; чужая транзакция отклоняется, сеанс не прерывается. |
| Фоновые задания | `jobs.list`, `jobs.get`, `jobs.cancel` | Фильтрация, чтение и отмена заданий той же очереди. Запуск других системных заданий ещё в разработке. |
| Результат операции | `operations.get` | Поиск по `operation_id` по журналу всех изменяющих операций (не только отмен): `completed`, `failed` с `reason_code`, `pending` (повтор → `OUTCOME_UNKNOWN`/`UNKNOWN`). |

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
