# ARCHITECTURE — целевая архитектура Go-ядра

Документ описывает **целевую** архитектуру Go-реализации (гибридная
микроядерная + гексагональная). Фактически реализовано на этапе подготовки:
`cmd/bypass-manager` (version/help) и `internal/buildinfo`. Всё остальное —
план; статусы этапов — в [ROADMAP.md](ROADMAP.md) и [STATUS.md](STATUS.md).

## 1. Принципы

- **Hybrid Microkernel**: ядро-демон содержит только реестр модулей, шину
  событий, управление состоянием и supervisor; функциональность — модули.
- **Hexagonal**: домен не знает о I/O; порты (интерфейсы) — в домене/ядра,
  адаптеры — в `internal/platform` и worker-процессах.
- **Единый daemon** (`internal/daemon`): одна точка входа приложений,
  версионируемый публичный API (JSON-RPC 2.0, преемник Python-демона).
- **Ленивая инициализация**: модули регистрируются в реестре, но поднимаются
  при первом обращении (ADR-006).
- **Изоляция**: тяжёлая/рискованная функциональность (установка компонентов,
  TUN, обход DPI) — в изолированных worker-процессах под supervisor'ом;
  лёгкая — внутрипроцессные модули.
- **Python-эталоном** поведение не диктуется blindly: известные ошибки
  Python-реализации не переносятся (ADR-011).

## 2. Компоненты и границы ответственности

| Пакет (целевой) | Ответственность | Границы |
|-----------------|-----------------|---------|
| `internal/domain` | чистые доменные модели и функции (links, xrayconfig, routes, presets, wizard, guard, health, versions, migrate) | ноль I/O, ноль зависимостей от platform |
| `internal/kernel` | реестр модулей, шина событий, оркестрация, управление состоянием | не знает о конкретных адаптерах ОС |
| `internal/daemon` | JSON-RPC сервер, диспетчер, jobs, journal, transport | не содержит бизнес-логики |
| `internal/protocol` | схемы сообщений API v1, коды ошибок, версионирование | чистые структуры |
| `internal/rpc` | клиентская часть вызовов API (для ctl/приложений) | — |
| `internal/transport` | транспорты: Unix-сокет / TCP-loopback / named pipe | — |
| `internal/client` | SDK-клиент для приложений (преемник packages/ipc-client) | — |
| `internal/supervisor` | жизненный цикл worker-процессов: запуск, перезапуск, таймауты, остановка | — |
| `internal/worker` | изолированные worker-процессы (установка компонентов, TUN, DPI, health-пробы) | каждый — отдельный процесс |
| `internal/storage` | централизованное хранение состояния (JSON, секреты, миграции) | только через порты |
| `internal/migration` | миграция данных из Python-форматов | односторонняя зависимость от storage |
| `internal/platform` | адаптеры Linux/Windows (службы, прокси, elevation, процессы) | реализация портов |
| `internal/update` | обновление ядра/компонентов (манифест, sha256, атомарная замена) | — |
| `internal/observability` | логирование, метрики, трассировка событий | — |
| `internal/testkit` | фикстуры, фейковые порты, golden-механика | только тесты |
| `cmd/bypass-manager` | точка входа демона/CLI | — |
| `cmd/bypass-ctl` | клиентская утилита управления | — |
| `cmd/bypass-updater` | самостоятельный обновлятор (преемник packages/updater) | — |
| `cmd/devcheck` | диагностика сборки/окружения | — |

## 3. Диаграммы

### 3.1 Общая архитектура

```mermaid
flowchart TB
    tray["bypass-tray (Windows)"]
    omarchy["bypass-omarchy (Linux)"]
    ctl["bypass-ctl"]

    subgraph daemon_proc["bypass-manager daemon"]
        api["Публичный API (JSON-RPC 2.0, v1)"]
        kernel["kernel: реестр модулей, шина событий, состояние"]
        sup["supervisor"]
        subgraph modules["Внутрипроцессные модули (ленивая загрузка)"]
            domain["domain: links/xrayconfig/routes/presets/wizard/..."]
            storage["storage"]
            update["update"]
        end
    end

    subgraph workers["Изолированные worker-процессы"]
        w1["worker: установка компонентов"]
        w2["worker: TUN"]
        w3["worker: DPI-обход"]
        w4["worker: health-пробы"]
    end

    platform["platform: адаптеры Linux/Windows"]
    ext["Внешние компоненты: Xray, sing-box, tun2socks, wintun, zapret, tg-ws-proxy"]

    tray --> api
    omarchy --> api
    ctl --> api
    api --> kernel
    kernel --> modules
    kernel --> sup
    sup --> workers
    modules --> platform
    workers --> platform
    platform --> ext
```

### 3.2 Зависимости пакетов

```mermaid
flowchart LR
    cmd --> daemon
    cmd --> kernel
    daemon --> protocol
    daemon --> transport
    daemon --> kernel
    daemon --> observability
    kernel --> domain
    kernel --> storage
    kernel --> supervisor
    kernel --> observability
    supervisor --> worker
    update --> storage
    update --> platform
    client --> protocol
    client --> transport
    platform --> domain
    testkit -.-> domain
```

Правило: `domain` не зависит ни от чего, кроме stdlib; `platform` не зависит
от `daemon`; циклы запрещены (проверяется ревью, в перспективе — статическим
анализом).

### 3.3 Жизненный цикл модуля

```mermaid
stateDiagram-v2
    [*] --> Registered: регистрация в реестре (при старте)
    Registered --> Initializing: первое обращение (ленивая загрузка)
    Initializing --> Ready: инициализация успешна
    Initializing --> Failed: ошибка инициализации
    Failed --> Initializing: повторное обращение (retry по политике)
    Ready --> Disabled: выключен политикой/платформой
    Disabled --> Initializing: включение
    Ready --> [*]: остановка демона
```

### 3.4 Жизненный цикл worker

```mermaid
stateDiagram-v2
    [*] --> Spawned: supervisor запускает процесс
    Spawned --> Running: handshake с демоном
    Running --> Healthy: heartbeat OK
    Healthy --> Running: работа
    Healthy --> Crashed: падение/таймаут heartbeat
    Crashed --> Spawned: перезапуск (backoff, лимит попыток)
    Crashed --> Failed: лимит исчерпан
    Running --> Stopped: команда остановки
    Stopped --> [*]
    Failed --> [*]
```

### 3.5 Взаимодействие клиента с daemon

```mermaid
sequenceDiagram
    participant App as Приложение (tray/omarchy/ctl)
    participant Client as internal/client
    participant Daemon as daemon (JSON-RPC)
    participant Kernel as kernel
    participant Worker as worker

    App->>Client: вызов API (hello, connection.control, ...)
    Client->>Daemon: запрос v1 (unix-socket/tcp/named pipe)
    Daemon->>Daemon: hello: capabilities по реестру модулей
    Daemon->>Kernel: диспетчеризация
    Kernel->>Worker: делегирование (если worker-задача)
    Worker-->>Kernel: результат
    Kernel-->>Daemon: ответ/событие
    Daemon-->>Client: ответ (или FEATURE_UNAVAILABLE)
    Client-->>App: результат + подписка на события
```

### 3.6 Процесс обновления ядра

```mermaid
flowchart LR
    check["Проверка обновлений"] --> fetch["Загрузка артефакта (манифест: версия+sha256)"]
    fetch --> verify{"sha256 совпал?"}
    verify -- нет --> abort["Отказ, состояние не изменено"]
    verify -- да --> stage["Stage: распаковка в теневой каталог"]
    stage --> commit["Commit: атомарная замена (setpublish-принцип)"]
    commit --> running{"Daemon перезапущен?"}
    running -- да --> ok["Новая версия работает"]
    running -- нет --> rollback["Rollback к предыдущему поколению"]
```

### 3.7 Восстановление после сбоя

```mermaid
flowchart TB
    crash["Сбой (модуль/worker/демон)"] --> detect["Supervisor/журнал фиксируют сбой"]
    detect --> state{"Целостность состояния?"}
    state -- нарушена --> restore["Восстановление из последнего подтверждённого состояния (журнал/бэкап)"]
    state -- цела --> retry["Перезапуск по политике (backoff, лимит)"]
    restore --> retry
    retry --> limit{"Лимит попыток?"}
    limit -- не исчерпан --> detect
    limit -- исчерпан --> degraded["Деградированный режим + событие/сообщение пользователю"]
```

## 4. Выбор средства исполнения

| Ситуация | Решение |
|----------|---------|
| Чистая логика «данные → данные» | обычная Go-функция (domain) |
| Короткая фоновая операция без изоляции | goroutine (с context и отменой) |
| Долгоживущая лёгкая подсистема (реестр, шина, storage) | внутрипроцессный сервис (модуль ядра) |
| Рискованная/тяжёлая операция, требующая изоляции падения и прав | самостоятельный worker-процесс (supervisor) |
| Сторонний бинарник (Xray, sing-box, tun2socks) | внешняя программа (запуск через platform-адаптер) |

Критерий worker-процесса: падение не должно ронять демон; нужны отдельные
права/жизненный цикл; операция долгая (> секунд) и отменяемая.

## 5. Платформенные адаптеры

Linux и Windows — через порты `internal/platform` (преемник Python-портов
`core/services/ports.py`): Clock, Fs, Http, Net, Process, Paths, SecretsStore,
Notify, Locks. Платформозависимое поведение — только в адаптерах; сборочные
теги/интерфейсы решаются на этапе реализации (ADR-010).

## 6. Реестр модулей и управление состоянием

- Реестр модулей: имя, capabilities, зависимости, политика загрузки
  (ленивая/при старте), владелец (процесс/worker).
- Единое состояние: одна точка записи (storage), журнал операций (преемник
  daemon/journal.py), транзакционность и восстановление (ADR-008).