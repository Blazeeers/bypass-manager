# Как работает bypass-manager

[Первый запуск](quickstart.md) · [Процессы](#architecture) · [TUN](#tun) · [Диагностика](#update) · [Утилиты](#programs) · [API](#api) · [Карта кода](#repo) · [Проверки](#check)

## От нажатия «Подключить» до первого пакета

Графический клиент и CLI используют один локальный контракт. Клиент показывает состояние и отправляет команды. Демон владеет профилем, согласует изменения и управляет процессами. Сетевые пакеты идут через выбранный вход и движок. В JSON-RPC передаются только команды, данные состояния и события.

```mermaid
sequenceDiagram
    participant C as Клиент
    participant D as Демон
    participant S as Хранилище
    participant E as Исполнитель
    C->>D: core.hello
    D-->>C: Версия и возможности
    C->>D: state.get
    D-->>C: Снимок и event_seq
    C->>D: events.subscribe на отдельном канале
    C->>D: connection.start
    D->>S: Записать намерение
    D->>E: Запустить сеанс
    E-->>D: Состояние и результат проверки пути
    D->>S: Сохранить итог операции
    C->>D: core.health
    D-->>C: Сеанс и исполнитель
```

Схема показывает успешный сценарий. При разрыве связи проверьте результат по `operations.get` с исходным `operation_id`. Если сменился `instance_id` или получен `RESYNC_REQUIRED`, заново прочитайте снимок и возобновите подписку от его `event_seq`. При `STALE_REVISION` перечитайте настройки и согласуйте изменения с пользователем.

## Как проследить одно соединение

1. Проверьте вход. Приложение должно использовать прокси или попасть под маршруты TUN. Пустая статистика локального ретранслятора сама по себе ничего не говорит о доступности сервера.
2. Сопоставьте настройки из `settings.get` с фактическим режимом из `routing.state`. Учитывайте причину ограничения переключателя. При анализе правила начните с [входных данных](../internal/daemon/routing_input.go) и [планировщика](../internal/daemon/routing_planner.go).
3. Проследите исполнение в [flowproxy](../internal/component/flowproxy). Если движок запущен, а UDP не проходит, проверьте [возможности конкретной версии](../internal/component/capabilities.go) и [адаптер](../internal/component/flowproxy/adapter.go).
4. Сверьте `connections.list`, `reachability.explain` и `quality.history`. Отличайте отсутствие измерений от неудачной пробы. Оценивайте смену пути на новом соединении.
5. При остановке проверьте результат `connection.stop`, состояние собственных процессов и восстановление сетевых настроек. Правила завершения описаны в [ADR-022](adr/ADR-022-stop-acceptance.md).

## Где менять поведение

| Задача | Откуда начать | Чем проверить |
|---|---|---|
| Новое правило | [Модель](../internal/domain/routing), [исполнение](../internal/kernel/routing), [формат профиля](routing-profiles.md) | Сравнить разрешённый и запрещённый запасной путь, ручной режим и автоматический |
| Новый вызов клиента | [Реестр](../contracts/ipc/v1/registry.json), схемы, диспетчер и клиент | Проверить доступность метода, ошибку версии, повтор операции и восстановление подписки |
| Новая версия движка | [Компоненты](../internal/component), контрольные суммы и матрица транспорта | Проверить TCP и UDP отдельно, каждое семейство адресов и фактический выход |
| Сервисный модуль | [Контракт](../contracts/modules/v1), [руководство](progress/MODULES-GUIDE.md) | Проверить установку, разрешение, готовность, остановку и откат |

<a id="architecture"></a>
## Как устроено ядро

- **Один демон на профиль.** `serve` создаёт каталог, захватывает блокировку ОС, открывает локальный транспорт, пишет `endpoint.json`, запускает надзор за worker'ом. Состояние пишется в `state.json` атомарной заменой, намерения и итоги изменяющих операций — в `operations.jsonl`. Подробности — [docs/architecture.md](architecture.md).
- **Процессы.** Долгоживущий worker под надзором подтверждает готовность диагностики (заданий не получает). `checks.run` исполняется одноразовым worker-процессом. Сеанс ведёт исполнитель (роль `engine` или внешний движок); в Windows TUN-операции делегируются роли `helper` через UAC.
- **Захват трафика** задаётся `capture_mode` в настройках (`settings.patch`): `existing_proxy` — только локальный SOCKS-вход и системный прокси, без TUN; `tun_split` — TUN захватывает трафик, путь каждого потока выбирает планировщик (правила профиля/каталога); `tun_full` — строгий полный туннель, пользовательский `direct` и адаптивный выбор запрещены. `automation.capture` (`existing`/`system_proxy`/`tun`) — предпочтение автоматики.
- **Системный прокси.** В режиме без TUN при подтверждённом сеансе (`running`, путь `verified`) демон сам применяет системный прокси через платформенный адаптер (Windows — реестр HKCU, Linux — gsettings) и восстанавливает прежнее состояние при остановке. В TUN-режиме системный прокси не включается. Маршрут по умолчанию демон напрямую не меняет: маршруты TUN ставит мост sing-box (`auto_route`), на Windows — через повышенный хелпер.
- **Узлы и внешние движки.** Каталог узлов (`catalog`, `connection.nodes`) хранит `id`, `name` и приватный `endpoint` вида `external:<alias>`; через IPC передаётся только псевдоним. Сам псевдоним, движок (`xray`/`sing-box`), `outbound` и параметры проб живут в `nodes.json` каталога компонентов (UTF-8 без BOM, до 1 МиБ). Импорт многофайлового конфига не предусмотрен.
- **Политика узла (`policy` в `nodes.json`).** Работает только для трафика локального SOCKS-входа и только без TUN (`tun:true` с политикой отклоняется). Правила: `match` = `exact`/`suffix`/`ip`/`cidr`, `value`, `route` = `direct`/`proxy`/`block`, `priority` (0..); от 1 до 512 правил. Сортировка: больший `priority` выше, при равенстве `direct` раньше; по умолчанию (final) — `proxy`. Ядро компилирует правила в конфигурацию Xray (`routing.rules`, outbound'ы `proxy`/`direct`/`block`) или sing-box (`route.rules`, `reject` для `block`) и отдаёт процессу через stdin.
- **Маршрутизация по назначениям.** Ключи `routing_profiles`/`routing_active` задают правила по сервису, домену, процессу и игровому порту с путями `vpn`/`direct`/`block`/`zapret`/`tgws`/`auto` (и полем `server` для конкретного узла). `service_catalog` v1 добавляет/переопределяет группы сервисов (matchers: домены, суффиксы, IP/CIDR, порты, протоколы, процессы, игровые порты); подписанный пакет каталога ставится и откатывается через `service_catalog.import` (ed25519, ключи в `<data-dir>/service_catalog_keys.json`, проверки до сохранения). Формат и примеры — [docs/routing-profiles.md](routing-profiles.md). `routing.state` показывает снимок, `routing.respond` подтверждает `routing.action_required` одноразовым токеном (`allow_once`/`change_profile`/`ignore`).
- **Адаптивность и качество.** Ключ `automation` (пресеты `manual`/`profile`/`automatic`, переключатели с `desired`/`effective`/`source`/`reason`, `default_path`, бюджет диагностических загрузок, пул узлов `pool`) управляет автосменой пути и узла; ограничения preset и безопасности сильнее пользовательских overrides. `reachability` (`off`/`profiles`/`all_captured`) — маршрутизация по наблюдениям и пробам для новых соединений; активные проверки только по явно заданным целям и в пределах бюджета, для UDP молчание не доказывает блокировку. `quality.test` — ручная диагностическая загрузка по доверенным HTTPS-целям; `quality.nodes`/`quality.history` и `connections.list` — пассивная аналитика с маскированием адресов. В полном туннеле адаптивный прямой выход запрещён. Для split проверяйте фактический режим и ограничения конкретного транспорта. Часть автоматики по умолчанию ограничена (`ask_before_switch`); фактическое поведение смотрите в `routing.state`/`reachability.status` и [docs/routing-profiles.md](routing-profiles.md).
- **Сервисные модули.** `zapret2` и `tg-ws-proxy` — опциональные пакеты, устанавливаемые отдельно (`updater.modules.apply/rollback`, подписанный индекс) и включаемые явно (`modules.enable`); разрешение не запускает сервис — автозапуск только при `launch_policy=on`. Есть каталог/план модулей (`modules.list/get/plan`), жизненный цикл с lease и поколениями (`modules.runtime.*`), профили с откатом (`modules.profiles.*`), типизированные настройки (`modules.settings.*`) и защищённая выдача параметров (`modules.credentials.get`). Готовность подтверждает адаптер, а не PID. Значение `zapret` в конфигурации не устанавливает и не запускает модуль. Руководство — [docs/progress/MODULES-GUIDE.md](progress/MODULES-GUIDE.md).

<a id="tun"></a>
## TUN и защита

### Linux

- `tun_full`/`tun_split` поднимают мост sing-box с TUN (`bypass-tun-<4hex>`, `198.18.0.0/30`, MTU 1400, `gvisor`, `auto_route`, `strict_route`); выход — локальный SOCKS5 движка. Для `tun_full` исключаются только loopback и подсеть моста (приватные сети и адрес VPN-сервера захватываются); для `tun_split` исключается loopback, а выход выбирает планировщик.
- Нужны root (`CAP_NET_ADMIN`), `/dev/net/tun` и рабочий исходящий интерфейс; preflight отклоняет запуск без них, а также при занятом имени интерфейса или адресе `198.18.0.1`. Мост получает IPv6-адрес `fdfe:dcba:9876::1/126`, поэтому в ОС нужен работающий стек IPv6 (даже если провайдер даёт только IPv4).
- **Системного kill switch нет:** удержание — только правила `auto_route`/sing-box. При SIGKILL моста release сессии убирает добавленные правила; при SIGKILL самого демона правила `9000..9010` могут остаться до очистки. Живые прогоны и ограничения — [tun-readiness](progress/tun-readiness.md), [tun-recheck-2094398](progress/tun-recheck-2094398.md).
- Экспериментальная защита одного IPv4-адреса или всего сетевого пространства — отдельная программа `bypass-net` (nftables, выделенное netns `bypass-*`, `arm`/`status`/`bridge`/`release`; `-strict` блокирует всё, кроме loopback и выбранного адреса). Включается вручную; опционально демон с `-linux-guard`/`-require-namespace-guard` и метод `guard.arm`. См. [ADR-023](adr/ADR-023-linux-guard.md).

### Windows

- TUN-адаптеры — Wintun (`bypass-tun-*`); драйвер и адаптеры создаёт повышенный `helper`, запускаемый через UAC (`runas`). Протокол хелпера строгий: только фиксированные операции `tun_create`, `tun_remove`, `service_start`, `service_stop`; для служб разрешена только `bypass-manager`; произвольные команды, пути и конфиги отклоняются.
- Узел с `"tun": true` в `nodes.json` захватывает выбранные IPv4-адреса: IPv4 из URL проверки плюс до 63 дополнительных `/32` в `routes` (сети, IPv6 и замена маршрута по умолчанию для этого варианта не поддерживаются). Для `tun_split`/`tun_full` используется мост sing-box под хелпером; `tun_full` исключает приватные диапазоны, адрес сервера и подсеть моста.
- **UDP через TUN и Engine Capabilities.** Для Xray 26.11.9 на TUN-мосте прозрачно включается loopback-адаптер совместимости UDP ASSOCIATE (мост sing-box → адаптер в демоне → socks-inbound Xray: адаптер открывает ассоциацию к Xray с DST `0.0.0.0:0` и передаёт датаграммы с настоящим IPv6-адресом назначения дословно), поэтому IPv6 UDP через TUN на Windows поддерживается и для Xray; `health.executor` показывает `engine_version`, `udp_transport` и `udp_adapter_port`. Состояния возможностей (`supported`/`compatibility`/`unsupported`/`unknown`) привязаны к версии движка, ОС и транспорту: xray 26.11.9 → `compatibility` (адаптер включается), sing-box 1.14.9 → `supported` (адаптер не нужен); перепроверка — selfcheck/overrides в `<data-dir>/engine-capabilities.json` (учитывается только `source=selfcheck`).
- Системный прокси при активном TUN не включается; маршруты `auto_route` принадлежат мосту. Системного kill switch сверх `auto_route`/WFP-правил sing-box нет.
- Проверки: `tools/lab/live-wintun.ps1` (драйвер и два временных host-маршрута, сохранность default-маршрута), опциональный разрушительный стенд `tools/lab/live-wintun-split.ps1` / `TestWindowsSplitLab` — только `workflow_dispatch` с `run_split_lab=true` или маркер `[run-split-lab]` в коммите. Реальный интерактивный UAC, служба и перезагрузка остаются стендовыми — [CAPABILITIES](progress/CAPABILITIES.md).

<a id="update"></a>
## Обновление, откат и диагностика

- **`bypass-updater`** — отдельная программа: `serve -data-dir <профиль>` поднимает собственный локальный API (`<профиль>/updater/endpoint.json`, методы `updater.*`); `status`, `install`, `rollback` с `-simulate` работают с отдельным журналом без замены файлов, а без `-simulate` (`-kit-dir`, `-candidate-dir`, `-meta`) заменяют комплект: резерв → переключение → проверка → фиксация, откат при сбое. Демон должен быть остановлен, инвариант — по `install_id`/`operation_id`. Подпись — `verify.Metadata` по точным байтам `manifest.json` (`payload_hash`, `payload_size`), доверенный ключ — `<профиль>/updates/root.json`. Подробно — [docs/INSTALL.md](INSTALL.md).
- **Транзакция обновления ядра:** `core.prepare_update`/`abort_update`/`commit_update` (чужая транзакция — `UPDATE_IN_PROGRESS`, сеанс не прерывается без согласования; события `update.committed`/`update.aborted`).
- **`bypass-ctl doctor`** — read-only сводка по `core.health` и `state.get` (`daemon`, `storage`, `worker`, `config`, `session`, `executor`, `network`, `panic_disabled`; `instance` — при расхождении снимков, `modules` — справочно) со статусом `ok`/`degraded`/`blocked` и `next_action`; **`explain`** объясняет операцию по журналу (`operations.get`) без повторного запуска; **`operation`** — результат по `operation_id`. `events` — подписка на события (канал `events`, `after_seq`), `jobs`/`job`/`cancel` — фоновые задания, `check` — `checks.run`, `health`/`health run` — пробы, `routing`/`reachability`/`quality`/`connections` — маршрутизация и аналитика. Полная справка — `bypass-ctl help`.

<a id="programs"></a>
## Состав программ (`cmd/*`)

| Программа | Назначение |
|---|---|
| `bypass-manager` | Демон (`serve -data-dir <каталог> [-components <каталог>] [-managed-engines] [-linux-guard] [-require-namespace-guard] [-no-path-monitor] [-engine-stats] [-recommend-nodes <id,...>]`), а также внутренние роли `worker`, `engine`, `helper` (запускаются демоном, не вручную). |
| `bypass-ctl` | Клиент API v1 и диагностика: `status`, `doctor`, `state`, `settings`/`set`, `profiles`/`apply`, `nodes`/`select`, `start`/`stop`/`restart`, `panic`/`resume`, `routing` (+`respond`), `reachability` (`status`/`explain`/`reset`), `connections list`, `quality` (`nodes`/`history`/`test`), `health`, `events`, `check`, `jobs`/`job`/`cancel`, `operation`, `explain`, `elevated`, `catalog` (+`import`/`rollback`), `modules` (`list`/`get`/`plan`/`enable`/`disable`, `runtime-status`/`runtime-start`/`runtime-stop`/`runtime-restart`, `profiles-list`/`profiles-validate`/`profiles-select`, `settings-get`/`settings-update`, `credentials`, `apply`/`rollback`), `guard-arm`, `transfer-*`, `updater-status`/`updater-check`/`updater-policy`. |
| `bypass-updater` | Самостоятельный обновлятор ядра: `serve`, `status`, `install`, `rollback` (`-simulate` или реальная замена комплекта). |
| `bypass-net` | Экспериментальная защита egress в Linux amd64: `arm`, `status`, `stats`, `bridge`, `release`, `serve -namespace bypass-NAME [-strict]`. |
| `bypass-appguard` | Опциональный локальный инструмент владельца для WFP-фильтра одного приложения Windows (`preview`/`status`/`arm`/`release -app <abs .exe>`); IPC не может выдать себя за него. |
| `bypass-import` | Предпросмотр приватного списка ссылок из stdin; только `-out` пишет новый кандидат; работающий демон и профиль не меняет. |
| `devcheck` | Проверки: `arch`, `naming`, `parity`, `contracts`, `smoke`, `bench`, `recovery`, `package`, `acceptance`, `inc -id INC-0001-A\|B`, `replay`, `finalrun`. |
| `pack`, `pack-module` | Сборка комплектов ядра (`core-only`, `minimal-linux`, `desktop-windows`, `expanded`, `headless`) и пакетов сервисных модулей (manifest v1 по `contracts/modules/v1`). |

<a id="api"></a>
## API v1

Контракт — [contracts/ipc/v1/registry.json](../contracts/ipc/v1/registry.json): **79 методов** (70 методов демона и 9 семейства `updater`, включая `updater.modules.*`), 19 возможностей (`capabilities`). Протокол — JSON-RPC 2.0 поверх локального транспорта, кадры — LF-terminated JSON; лимиты: сообщение 1 МиБ, вложенность 32, 16 незавершённых запросов на соединение, 256 событий в очереди подписчика, 8 соединений на профиль, буфер событий 1024. Каналы `commands` и `events` раздельны. Возможности и доступность методов зависят от ОС, роли и сборки — проверяйте `hello.capabilities`; неподключённый адаптер даёт `FEATURE_UNAVAILABLE`, а не ложный успех. Полное описание — [docs/api.md](api.md).

| Группа | Методы | Назначение |
|---|---|---|
| Подключение и снимок | `core.hello`, `core.health`, `state.get`, `events.subscribe`, `operations.get` (5) | согласование API и capabilities, готовность (storage/worker/config/session/executor), снимок с `instance_id` и `event_seq`, подписка с `after_seq`, итог операции по `operation_id` |
| Настройки, профили, узлы | `settings.get`, `settings.patch`, `profiles.list`, `profiles.apply`, `connection.nodes`, `connection.select`, `catalog.update` (7) | маскирование секретов, патч с `expected_config_rev`, отложенное применение профиля/узла при активном сеансе, каталог узлов из локального JSON |
| Сеанс | `connection.start`, `connection.stop`, `connection.restart` (3) | переходы `stopped`/`starting`/`running`/`stopping`/`degraded`/`recovery`, поколение сеанса |
| Аварийная остановка | `panic.disable_all`, `panic.resume` (2) | останов собственных процессов и заданий; `panic_disabled` переживает перезапуск, снимается только `panic.resume` |
| Проверки и задания | `checks.run`, `jobs.list`, `jobs.get`, `jobs.cancel` (4) | очередь заданий; `checks.run` — одноразовый worker, отмена через журнал намерений |
| Маршрутизация и качество | `routing.state`, `routing.respond`, `reachability.status/explain/reset`, `connections.list`, `quality.nodes/history/test`, `health.get/run`, `routes.list/audit/rollback/apply`, `networks.list` (16) | снимок и подтверждения маршрутизации, объяснение решений, потоки relay, пассивная аналитика и диагностическая загрузка, аудит маршрутов/сетей |
| Каталог сервисов и эффекты | `service_catalog.import`, `zapret.sweep/set_strategy/restart`, `tgws.restart`, `droute.install/uninstall`, `guard.arm`, `migration.tray.plan/apply` (10) | подписанный импорт/откат каталога, обход DPI, Telegram-прокси, маршруты Droute, защита Linux, импорт Tray |
| Перенос | `transfer.analyze/export/import/restore` (4) | анализ без записи, экспорт/импорт с резервом и манифестом, восстановление новой ревизией |
| Обновление | `core.prepare_update/abort_update/commit_update`, `updater.hello/status/check/policy.get/policy.set/install/rollback`, `updater.modules.apply/rollback` (12) | транзакция ядра, политика и журнал обновлений, установка/откат комплекта и модулей |
| Сервисные модули | `modules.list/get/plan/enable/disable`, `modules.runtime.status/start/stop/restart`, `modules.profiles.list/validate/select`, `modules.settings.get/update`, `modules.credentials.get` (15) | каталог, план, разрешения, жизненный цикл с lease, профили, настройки, выдача параметров подключения |
| Elevated | `system.elevated` (1) | фиксированные `tun_create`/`tun_remove`/`service_start`/`service_stop` через хелпер (Windows — UAC; иначе `FEATURE_UNAVAILABLE`) |

**Ревизии и идемпотентность.** Мутации принимают `expected_config_rev` (или `expected_revision` у модулей): расхождение — `STALE_REVISION` до записи. `operation_id` — ключ идемпотентности: повтор с тем же отпечатком возвращает сохранённый результат, иной отпечаток — `OPERATION_CONFLICT`, незавершённое намерение — `OUTCOME_UNKNOWN` (без слепого повтора эффекта). `state.get`/события несут `instance_id`/`event_seq`; после `RESYNC_REQUIRED` читайте новый снимок. Ошибки передаются кодом JSON-RPC и стабильным `error.data.kind` (`STALE_REVISION`, `BUSY`, `PERMISSION_DENIED`, `VERIFY_FAILED`, `FEATURE_UNAVAILABLE` и др.).

<a id="repo"></a>
## Устройство репозитория

| Каталог | Содержимое |
|---|---|
| [cmd](../cmd) | Точки входа: демон, CLI, updater, `bypass-net`, `bypass-appguard`, `bypass-import`, упаковщики, `devcheck` |
| [contracts](../contracts) | Схемы IPC v1 и примеры, контракт модулей v1, поведение сеанса (`behavior/session.json`/`.mmd`), матрица `parity.tsv` |
| [internal/domain](../internal/domain) | Чистая логика: `routing`, `config` (генерация Xray/sing-box), `automation`, `servicecatalog`, `links`, `routes` |
| [internal/kernel](../internal/kernel) | Очереди и задания, сеанс, события, операции, маршрутизация (`routing`), статистика, `transfer` |
| [internal/daemon](../internal/daemon), [client](../internal/client), [transport](../internal/transport), [protocol](../internal/protocol), [rpc](../internal/rpc) | Сервер API, клиентская библиотека, локальные соединения, DTO/лимиты, диспетчер RPC |
| [internal/storage](../internal/storage), [migration](../internal/migration), [observability](../internal/observability) | `state.json`, журнал операций, защищённое хранилище секретов, миграции, логи |
| [internal/component](../internal/component) | Внешние движки и `nodes.json`, политика узла, `flowproxy` (TCP/UDP relay), `pathquality`, TUN-мосты |
| [internal/service](../internal/service), [modulehost](../internal/modulehost), [modulestore](../internal/modulestore), [modulelimits](../internal/modulelimits) | Адаптеры `zapret2`/`tg-ws-proxy`, запуск модулей, реестр и лимиты |
| [internal/helper](../internal/helper), [platform](../internal/platform), [guardipc](../internal/guardipc) | Повышенный хелпер W2, системные адаптеры Linux/Windows, канал `bypass-net` |
| [internal/update](../internal/update), [packaging](../packaging), [third_party/wintun](../third_party/wintun) | Проверка подписи и комплекта, установка/откат, формат пакетов, лицензия Wintun |
| [tests](../tests), [testdata](../testdata), [tools](../tools), [examples](../examples) | Интеграционные тесты (`tests/integration`), процессные/стендовые (`tests/system`), синтетические данные, лаборатория (`tools/lab`, `tools/module-tgws`, рецепты сборки), примеры манифестов модулей |
| [docs](../docs) | Архитектура, API, маршрутизация, установка, внешние движки, ADR (`docs/adr`), журналы и матрицы (`docs/progress`), [GO-PLAN](GO-PLAN.md) |

<a id="check"></a>
## Проверка изменений

Команды из CI (`go-ci.yml`, `process-tests.yml`) и [CONTRIBUTING.md](../CONTRIBUTING.md):

```sh
gofmt -l .
go mod verify
go mod tidy -diff
go run ./cmd/devcheck arch
go run ./cmd/devcheck parity
go test -count=1 ./internal/depguard
go vet -tags integration ./...
go test -count=1 -timeout 180s ./...
go test -tags integration -count=1 -timeout 180s ./tests/integration
go test -race -tags integration -count=1 -timeout 300s ./...          # Linux, cgo
go build ./... && go build -trimpath -o bin/ ./cmd/...
go run ./cmd/devcheck inc -id INC-0001-A && go run ./cmd/devcheck inc -id INC-0001-B
go test -tags system -count=1 -timeout 5m -v -run '^TestHosted$' ./tests/system
```

Дополнительно (часть есть в `go-ci.yml`, остальное — из ADR-025 и отчётов стендов): `go vet -tags 'integration components' ./...`, `go run ./cmd/devcheck contracts|recovery|smoke|package`, стенды `tools/lab/*` (Windows Wintun, Linux netns) — только на одноразовых VM; изолированный IPv6-direct стенд через адаптер (реальный Xray 26.11.9, loopback, без TUN): `BM_UDP6_LAB=1 BM_COMPONENTS=<каталог> go test -tags 'integration components' -run TestUDP6DirectLab -count=1 ./tests/integration`. Рабочее дерево на Windows может быть CRLF (`core.autocrlf=true`), формат проверяет Linux CI; для Windows PowerShell 5.1 (файлы `.ps1`) сохраняйте UTF-8 с BOM. `-tags system` — только на отдельной VM.

[Как сообщить об уязвимости](../SECURITY.md) · [Лицензия MIT](../LICENSE) · [Установка и передача](INSTALL.md) · [Внешние движки](EXTERNAL.md) · [Матрица готовности](progress/READINESS.md)
