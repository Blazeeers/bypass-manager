# Сервисные модули zapret2 и tg-ws-proxy — руководство разработчика

Ветка: Go-migration. Журнал выполнения — [MODULES-ZAPRET2-TGWS.md](MODULES-ZAPRET2-TGWS.md).

Документ описывает, как ядро управляет двумя опциональными сервисными модулями,
какой контракт видят приложения (bypass-tray, bypass-omarchy) и что фактически
проверено на текущей платформе.

## 1. Архитектура

```
bypass-ctl / Tray / Omarchy
        │  JSON-RPC 2.0 (modules.runtime.*, modules.profiles.*, modules.settings.*, modules.credentials.get)
        ▼
   демон (bypass-manager serve)
        │  moduleRuntime: состояния, lease, поколение, смерть-вотчер, reconcile
        ▼
   адаптеры сервиса (internal/service/zapret2, internal/service/tgwsproxy)
        │  Detect / Profiles / ValidateProfile / PrepareLaunch / Readiness / Diagnostics
        ▼
   modulehost.Launch (изолированный процесс, приватный канал stdin для секрета)
```

Ядро не знает параметров поставщика: общий контракт — `internal/service`
(`Adapter`, `Detection`, `Profile`, `LaunchPlan`, `Readiness`, `SecretProvider`).
Специфика (обнаружение системной установки, профильные аргументы, readiness) —
в пакетах адаптеров.

### Границы микроядра (P0)

- Сервисные модули НЕ входят в перечень VPN-движков Xray/sing-box.
- Python/Lua/драйверы/ресурсы модулей не встраиваются в бинарник ядра.
- При нуле активных модулей нет фоновых процессов, таймеров опроса, слушающих
  портов и сетевых запросов этих компонентов.
- Статус без модулей (`modules.runtime.status` при пустом реестре) не создаёт
  процессов и не трогает каталог `module-run` (тест `TestModuleRuntimeStatusNoModulesNoProcesses`).

## 2. Жизненный цикл (P1)

Состояния: `stopped → starting → running → stopping → stopped`; состояния
ошибок `failed`, `degraded`, `blocked`, `unavailable`.

- `installed` — пакет в реестре; `enabled` — разрешение (modules.enable);
  `desired` — явная политика автозапуска `on` + enabled; `observed` — фактическое
  состояние рантайма; `owner` — идентификатор экземпляра демона-владельца.
- Разрешение (enable) само по себе НЕ запускает сервис. Автозапуск — только при
  явной политике `launch_policy=on` (по умолчанию `off`).
- Запуск: эксклюзивный lease на точную версию → повторная сверка под блокировкой
  (установка, enabled, платформа, подпись через `Runnable`) → приватный рабочий
  каталог → `PrepareLaunch` → `modulehost.Launch` → ожидание готовности адаптером.
- Готовность подтверждает адаптер (`Readiness`); PID и открытый порт недостаточны.
- Остановка: штатное завершение (`GracefulStop`) → ограниченное ожидание →
  завершение только собственного дерева; lease освобождается после `Wait`.
- Событие старого поколения не меняет состояние нового (сверка generation).
- При перезапуске демона — сверка журнала и владельца; чужие процессы не
  усыновляются.

## 3. Контракт IPC (P2)

| Метод | Тип | Назначение |
|---|---|---|
| `modules.runtime.status` | read | Снимок состояния с поколением и последней ошибкой, без секретов |
| `modules.runtime.start/stop/restart` | mutate | Только ID и типизированные параметры; `operation_id`, lease, журнал |
| `modules.profiles.list/validate` | read | Каталог профилей: ID, версия схемы, совместимость, ошибки |
| `modules.profiles.select` | mutate | Атомарный выбор профиля; живой сервис перезапускается, при неудаче — откат |
| `modules.settings.get/update` | read/mutate | Только разрешённые типизированные поля; проверка ревизии; без секретов |
| `modules.credentials.get` | read | Защищённая выдача параметров подключения владельцу по явному запросу |

Канонические ID: `zapret2`, `tg-ws-proxy`. Health-ключ `tgwsproxy` отображается
на `tg-ws-proxy` (`service.CanonicalID`). Мутации идемпотентны по `operation_id`
(журнал операций); повтор с тем же ключом и иным содержимым отклоняется.

## 4. Карта возможностей для приложений (P7.2)

«Действие пользователя → capability → метод → событие → состояние интерфейса».

| Действие | Capability | Метод | Событие | Состояние UI |
|---|---|---|---|---|
| Установить модуль | `modules` | `updater.modules.apply` | `module.changed` | «установлен» |
| Разрешить запуск | `modules` | `modules.enable` | `module.changed` | «разрешён» |
| Запустить | `modules` | `modules.runtime.start` | `module.runtime` | «запущен» / «готов локально» |
| Остановить | `modules` | `modules.runtime.stop` | `module.runtime` | «остановлен» |
| Выбрать профиль | `modules` | `modules.profiles.select` | `module.profiles` | профиль обновлён |
| Показать параметры TG | `modules` | `modules.credentials.get` | — (без события) | ссылка/секрет только по явному запросу |

Различия состояний (важно для интерфейса):

- **установлен** — пакет в реестре (`installed`);
- **разрешён** — есть разрешение (`enabled`), но процесс может не запускаться;
- **запущен** — процесс жив (`observed=running`), готовность может не подтверждена;
- **готов локально** — адаптер подтвердил готовность (`readiness=ready`);
- **внешний** — обнаружена системная установка вне контроля ядра (`blocked`,
  владелец — systemd/служба); второй запуск блокируется;
- **связь не проверена** — локальный сервис готов, но удалённое соединение
  (например, с DC Telegram) не проверялось и не должно менять маршрут трафика.

Старые фоновые процессы приложений (zapret первого поколения, BAT-файлы tray,
`Flowseal/zapret-discord-youtube`) должны перестать запускаться после явной
передачи управления ядру: ядро не усыновляет чужие процессы и не переключает
владение автоматически.

## 5. zapret2 (P3)

- **Linux**: `nfqws2`, системная служба `zapret2.service` (юниты в `/etc/systemd/system`,
  `/usr/lib/systemd/system`, `/usr/local/lib/systemd/system`, `/lib/systemd/system`;
  каталог установки `/opt/zapret2`). Состояния: нет systemd / нет unit / inactive /
  failed / active без подтверждённой готовности / готовность. Чужие unit, таймеры,
  хуки NetworkManager и сетевые правила не изменяются.
- **Windows**: `winws2` (Cygwin), драйвер WinDivert, права администратора, Low
  integrity. Разрядность PE сверяется с хостом (amd64/arm64 → x64-сборка Cygwin).
  Драйвер не устанавливается автоматически; отсутствие зависимости показывается
  до запуска.
- **Профили**: каталог доверенных профилей `profiles.json` (ID, версия, поколение
  движка, ОС, диапазон версий, ресурсы, несовместимости, контрольные суммы).
  Ресурсы (включая Lua) входят в состав пакета. Сырые скрипты, пути вне пакета и
  свободные аргументы IPC запрещены. Профиль zapret первого поколения НЕ
  подменяется профилем zapret2 заменой имени файла.
- **Смена профиля**: кандидат проверяется до остановки; сохраняется последняя
  исправная конфигурация; перезапускается только нужный сервис; при неудаче —
  восстановление прежнего профиля с явным результатом отката.

### Аудит упоминаний zapret в конфигурации (P3.7)

`NormaliseDiscordVia` и выбор маршрута YouTube (`internal/domain/config`)
используют значение `zapret` как метку маршрута (Discord/YouTube вне VPN). Это
**не** согласие на установку zapret2: ни один путь кода не устанавливает и не
включает модуль zapret2 по значению конфигурации. Установка — только явный
`updater.modules.apply`, включение — только явный `modules.enable`. Логика
маршрутов не зависит от состояния модулей; тихого перехода в direct нет; прежние
явные настройки direct сохраняются.

`internal/daemon/session_plan.go` (намерения запуска сеанса: worker, журнал,
поколение) и пакет `internal/kernel/session` просмонены: упоминаний zapret или
модулей нет — план сеанса не связывает значение `zapret` в конфигурации с
установкой/запуском модуля zapret2.

## 6. tg-ws-proxy (P4)

- Headless-пакет Flowseal/tg-ws-proxy (снимок `22e3bb1`, пин в
  `tools/module-tgws/UPSTREAM.json` и `internal/service/tgwsproxy/upstream.go`).
- Секрет: 16 случайных байт → 32 hex (формат снимка); создаётся один раз
  криптографическим генератором, хранится в защищённом хранилище
  (`internal/storage/secrets.go`), экземпляру передаётся приватным каналом stdin.
  В argv, окружении, открытых файлах и журнале не появляется.
- Настройки: `host` (только loopback), `port` (1–65535, по умолчанию 1443),
  `launch_policy` (off/on). Внешние адреса и wildcard исключены.
- Готовность: сигнал экземпляра (ready-файл) + локальная проверка привязки.
  Недоступность Telegram не меняет маршрут остального трафика и не перезапускает VPN.
- `modules.credentials.get` — защищённая выдача параметров владельцу по явному
  запросу; ответ исключён из журнала операций, событий, кеша и диагностики.

## 7. Платформенные границы системной интеграции (P3 приёмка)

| ОС | zapret2 | tg-ws-proxy |
|---|---|---|
| Linux | nfqws2 + systemd unit; чтение чужих unit запрещено; предпосылки: root + модули ядра nfnetlink_queue/nf_queue | локальный процесс, только loopback; системной интеграции нет |
| Windows | winws2 (Cygwin) + WinDivert (драйвер не ставится автоматически) + администратор | локальный процесс, только loopback; системной интеграции нет |

## 8. Сборка пакетов (P5)

- Общий упаковщик: `cmd/pack-module` (manifest v1, digest/размер, пределы 256
  файлов / 256 МиБ).
- Рецепты: `tools/build-module-tgws.{ps1,sh}` (PyInstaller onefile —
  vendored-зависимости ~300 файлов превышают лимит 256, штатная автономная
  сборка), `tools/build-module-zapret2.{ps1,sh}` (сборка из исходников на
  закреплённом SHA `b2be05b`, `profiles.json` с digest ресурсов).
- Валидируемые примеры манифестов: `examples/modules/*.manifest.json`.
- Цепочка доверия: `module-roots.json → подписанный index.json → манифест →
  digest файлов → проверенный слот`. Продакшен не принимает тестовый ключ;
  тесты используют временный корень доверия в изолированном каталоге
  (`testkit.ModulePublisher`).

## 9. Команды проверки статуса

```sh
go vet -tags integration ./...
go test -count=1 -timeout 5m ./...
go test -count=1 -tags integration -timeout 5m ./tests/integration
go run ./cmd/devcheck arch
go run ./cmd/devcheck contracts
go run ./cmd/devcheck parity
go run ./cmd/devcheck finalrun -scope current
```