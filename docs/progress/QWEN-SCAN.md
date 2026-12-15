# QR03 — проверяемый объём выпуска (инвентарь)

База: `807ae98673f023382b4c588f247fc2f0753f892e` (origin/Go-migration). Хосты: Windows-ПК владельца (W0), QEMU Omarchy 4.6.1 live (`D:\bypass-vm-stand`, вне Git). Методика: `go list -deps` по каждому cmd, чтение реестра и диспетчеризации, сверка `contracts/parity.tsv`. Сырые результаты вне Git: `%LocalAppData%\bypass-manager-lab\qr-20261216-002239-9\results\`.

## 1. Граф зависимостей cmd (внутренние пакеты)

| cmd | пакетов | состав |
|---|---:|---|
| bypass-manager | 23 | daemon, protocol, rpc, transport, supervisor, worker, storage, observability, kernel{,+jobs,+operations,+transfer,+transfer/fs}, domain{config,links,routes,secrets}, update{install,policy,verify}, buildinfo, contracts/ipc/v1 |
| bypass-updater | 23 | тот же состав, что у bypass-manager (включая internal/daemon) |
| bypass-ctl | 5 | client, protocol, transport, buildinfo |
| devcheck | 3 | depguard, buildinfo |

Выводы:

- `bypass-updater` линкует весь стек демона, включая `internal/daemon` и worker. Один владеющий установкой процесс (QR11) должен этот граф сузить или обосновать.
- Пакеты, недостижимые из установленного бинарника (только тесты или не подключены): `migration`, `kernel/leases`, `kernel/reconcile`, `kernel/recovery`, `kernel/subscriptions`, `domain/model`, `domain/policy`, `domain/state`, `update/maintenance`, `update/recovery`, `platform/*` (кроме linux через DI-пробу), `testkit`. Это согласуется с DEEPSEEK-TRACE: подключение к реальным операциям — QR08.
- `internal/platform/windows/adapter.go` существует, но в сборке `!linux` проба возвращает nil (`cmd/bypass-manager/platform_probe_other.go`): health честно даёт `platform.available=false`. Настоящий Windows Backend — QR10.
- На Linux связывание живёт в `cmd/bypass-manager/platform_probe_linux.go` (DI, depguard сохранён).

## 2. Реестр IPC: 34 метода, фактическая диспетчеризация

`contracts/ipc/v1/registry.json` — 34 метода. Диспетчеризация (`internal/daemon/server.go`):

- 32 метода получают валидатор схемы и обработчик из `handlerFor` (полный список случаев совпадает с реестром, включая transfer.* и catalog.update).
- `events.subscribe` зарегистрирован отдельно: на канале команд — отказ `InvalidRequest` («нужен канал events»); обслуживание — канал событий.
- `updater.install`, `updater.rollback` — `IsFeatureUnavailable` → обработчик `FEATURE_UNAVAILABLE` без валидатора. Подключение к реальному исполнителю — QR12.

Обработчики, лишь сохраняющие флаги (по DEEPSEEK-TRACE, перепроверить по коду на QR07/QR08): connection.start/stop/restart меняют состояние JSON и состояние диагностирующего worker'а; реального внешнего исполнителя сеанса нет. Ready подтверждает запуск процесса; наблюдаемого подтверждения соединения нет — QR07.

## 3. CLI bypass-ctl: покрытие

Имеющиеся команды: `version`, `help`, `status` (hello+health), `check` (checks.run), `jobs` (jobs.list), `job` (jobs.get), `cancel` (jobs.cancel), `operation` (operations.get). Машинный JSON в stdout, коды выхода 0/1/2/3/4/5 различают классы отказа.

Не покрыты CLI (методы есть в реестре и диспетчеризации): `state.get`, `settings.get/patch`, `profiles.list/apply`, `connection.nodes/select/start/stop/restart`, `panic.disable_all`, `events.subscribe` (нужен канал events), `transfer.analyze/export/import/restore`, `catalog.update`, `updater.*` (отдельная служба/эндпоинт). Расширение — QR04.

## 4. Worker и готовность

`internal/worker` — изолированный дочерний процесс диагностики (протокол Ready/Run/Progress/Cancel/Result/Shutdown, закреплённый доверенный бинарник с фиксированной ролью). `internal/daemon/readiness.go` разделяет readiness.api/storage/worker/diagnostics_worker/config/session; сеанс подтверждается живым worker'ом надзора, сохранённый running без worker'а — degraded. Реальный исполнитель сеанса и контрольная точка — QR07.

## 5. Матрица parity (355 строк)

Категории: setting=75, gui-action=72, agent-method=71, cli-command=48, ipc-method=29, gui-menu=23, format=10, system-component=8, user-scenario=7, background-scenario=5, event=4, agent-api=1, gui-api=1, gui-panel=1.

Владелец (source_app): tray=146, omarchy=71, omarchy (agent)=71, core (daemon)=37, apps=15, core=10, core+apps=5.

Статусы port_status: DONE=28, IN_PROGRESS=9, DIVERGENCE_OK=2, NOT_STARTED=316. test_status: TESTED=31, GOLDEN=7, NOT_TESTED=317.

316 NOT_STARTED — это в основном GUI-действия и CLI-команды старых приложений (владельцы tray/omarchy/apps) и строки, зависящие от реальных ОС-адаптеров и исполнителя (DS2-04 BLOCKED: критерии не снижались). Ядро-строки (ipc-method 29, format 10) покрыты тестами или золотыми fixtures; строки `agent-method`/`cli-command` старых приложений требуют матрицы QR14 и источников старых приложений (bypass-tray-audit доступен на хосте только на чтение).

## 6. Внешние компоненты

Xray и sing-box — внешние бинарники клиентов (ADR-017: «ядро только генерирует конфиг»; ADR-016: манифест может нести sha256 бинарников, не код ядра). Ядро: генерация конфига Xray (FMT-XRAY-CONFIG, GOLDEN-тест `TestGoldenXrayConfigs`), ссылки VMess/VLESS/Trojan/SS/SOCKS (`internal/domain/links`), каталог узлов, правила маршрутов (`internal/domain/routes`). В репозитории нет кода запуска Xray/sing-box — это режим клиентов; фактические версии компонентов и условия распространения запросить у владельца (обезличенные образцы), остальные задачи не блокируются.

## 7. Приёмка QR03

Для каждого обязательного поведения ядра есть точка реализации и проверка: IPC-методы — диспетчеризация + integration-тесты; перенос — transfer/fs + тесты; каталог — catalog_update + тесты; готовность — readiness + тесты; обновление — policy/journal + тесты (install/rollback — QR12). Пробелы зафиксированы выше с карточками назначения. DONE по наличию файла не ставился.