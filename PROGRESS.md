# PROGRESS — QWEN-BYPASS-PLAN

- Текущий подшаг: P1.3 (pending)
- Последний зелёный коммит: eb977d0 — feat(zapret): перебор стратегий, trial, set_strategy/restart [P1.2.3]
- База проверена: go build / go vet / go test ./... / go test ./internal/depguard — зелёные на 22200aa (Windows/amd64, go1.27.4)

**P0 завершён; следующий — P1.1.** Ядро: хранит намерения (settings.patch), само строит конфиг Xray и пересобирает его, само ставит/снимает системный прокси, само меряет сервисы и само переводит YouTube/Discord на VPN при падении zapret (stream-fallback) с grace 45 с и откатом.

## Сделано (кратко, по подшагам)

- [x] P0.1.1 инвентаризация ветки/встройки, таблица совместимости (ниже), PROGRESS.md создан (3368994)
- [x] P0.2.1 internal/domain/routing: Path/Source/Settings, дефолты, SettingsFrom, ValidateKey, IsSettingsKey, NormaliseUserRoutes + табличные тесты
- [x] P0.2.2 settings.patch: маршрутные ключи через routing.IsSettingsKey/ValidateKey (в settingKey и validPatch), wakeRouting (routing_wake.go, канал в Server); тест TestSettingsPatchRoutingKeys
- [x] P0.2.3 routing.state: routing_state.go (handleRoutingState/routingSnapshot, форма P0), registry.json (+routing.state, +capability routing), IsFeatureUnavailable, handlerFor; реестр 55 методов; тесты routing_state_test.go (3)
- [x] P0.3.1 routing_input.go: EffectiveRouting, defaultEffective, buildRoutingInput (state→config.Input); тесты: таблица + голдены xray-basic/all/fallback через BuildConfig
- [x] P0.3.2 ExecutorCandidate.Routing + engineConfig (cmd/bypass-manager/engine_config.go): внешний исполнитель стартует по BuildConfig(Input); routing==nil — старое поведение; живьём не проверено (нет xray-стенда)
- [x] P0.4.1 internal/domain/routing/bypass.go: MergeBypass (чужие записи, дедуп, «<local>»), BypassEntries (локальные адреса + домены); табличные тесты
- [x] P0.4.2 Windows: ProxyState.Bypass, ProxyGet/ProxySet (ProxyOverride), Backend.RefreshWinINet (InternetSetOptionW 39+37, ленивая DLL), windows/sysproxy.go (SystemProxy Read/Apply/Restore, владелец); Linux-минимум: linux/sysproxy.go + writeIgnoreHosts (gsettings). Тесты с фейковыми Backend.
- [x] P0.4.3 daemon: sysproxy.go (SystemProxyView/Outcome/Port, SetSystemProxyPort), adapters.go (Adapters + порты §3.5), routing_loop.go (routingLoop/routingTick, эффект system_proxy, previous в routing-хранилище, подавление Foreign/Denied + reason в routing.state); Start() → go routingLoop(); тесты routing_loop_test.go (6)
- [x] P0.4.4 проводка cmd: RunWithAdapters (runService + Adapters), systemProxyPort() в platform_probe_{windows,linux,other}.go (конвертация типов), main.go → RunWithAdapters; тест конвертации с фейковым Backend (windows-тег)
- [x] P0.5.1 internal/probe: Result/Config, Socks5Dialer (RFC1928, ATYP ipv4/domain, без авторизации), HTTPClient (Proxy=nil, env игнорируется), CheckVPN (≥131072 байт, 2 попытки; url-переменная для офлайн-теста), Run; тесты с мини-SOCKS5-сервером
- [x] P0.5.2 internal/probe/sites.go: CheckYouTube (playability + Range-GET ≥64 КиБ), CheckDiscord (HTTP+TCP), CheckDeepSeek (напрямую→прокси), CheckTelegram; Run: дедлайн 60 с, Path по флагу; httptest-тесты (url/re regexp — швы для офлайна)
- [x] P0.5.3 health: policy.Level (down/degraded/ok); daemon/health.go (health-хранилище, maybeHealthCycle из routingTick, runHealthCycle, health.get/health.run — класс очереди "health" лимит 1, реестр 57 методов); routing.state.services из адаптеров; тесты health_test.go (5) + TestLevel
- [x] P0.5.4 bypass-ctl: подкоманды routing (routing.state) и health/health run (health.get/health.run, -items/-operation-id); usage + тесты аргументов
- [x] P0.6.1 internal/kernel/routing: чистый планировщик (plan.go — типы §3.5; policy_fallback.go — stream-fallback: zapretOK, yt/dcNeed с evidence, гистерезис GraceMS (45 с), намерение пользователя сразу, Groups/Reasons, telegram tgws/xray); Decision.MismatchSinceMS — состояние гистерезиса для бюджета; таблица из 20 строк + тест немутации входа
- [x] P0.6.2 интеграция планировщика: routing_planner.go (routingTickPlanner: вход из state/портов/отчёта здоровья → Plan → applyRoutingDecision: reconfigure через connection.restart с operation_id `routing-<rev>-<gen>-<ms>`, пауза 30 с, restart_failed; бюджеты Data["plan"]; события automation.action/routing.changed); effectiveRouting/healthEnv/applySystemProxy — из решения планировщика; routing.state: groups + automation{state,last_action,next_allowed_at_ms,last_change_ms,last_reason}; шов routingRestartFn; тесты routing_planner_test.go (7); фикс flake health_test (транзитная ошибка Load в waitFor)
- [x] P1.1.1 internal/domain/routing: overrides.go (Override/Layers/Effective user>escalation/zapret_off>audit, EnableServiceProxy идемпотентно, RemoveBySource), audit.go (Verdict/DecideRoute/AuditApply: user не затирается, mode=all без direct, unknown/broken сохраняют запись, full-аудит удаляет выпавшие), snapshot.go (PushSnapshot max 3, RollbackLast), services.go (ServiceDomains youtube/discord из config, telegram — локальный список); тесты: overrides_test/audit_test/snapshot_test
- [x] P1.1.2 probe/domain.go (CheckDomain: TLS local-issuer→tls_local, handshake→tls:<err>, свой Transport, env-игнор); DefaultAuditDomains (13 доменов, youtube/discord намеренно нет); daemon/routes.go (routes.list/audit/rollback/apply: job-класс "routes" лимит 1, dry_run, снимки, reconfigure через restartSession; DomainProber-порт для тестов); registry 61 метод (52 core + 9 updater), capability "routes"; buildRoutingInput: layers.User∪xray_routes → UserRoutes, effective direct/proxy → DirectDomains/PriorityProxyDomains; тесты routes_test.go (8) + TestBuildRoutingInputLayers + probe domain_test (2)
- [x] P1.2.1 тумблер zapret: ключ zapret_user_off (bool, дефолт false) в domain/routing; kernel: ZapretUserOff && Services.Zapret → ActServiceStop{zapret} первым действием; daemon: applyRoutingDecision обрабатывает service start/stop/restart через DPI-порт (routingServiceAction); routing.state: zapret.desired = !zapret_user_off; cmd zapret_wire.go: DPIController-адаптер поверх zapret2 (Status из Detect+Readiness; lifecycle/стратегии — явный отказ, modules.runtime.*), проводка в main.go (Adapters.DPI); тесты: kernel-строка, TestPlannerZapretUserOff, zapret_wire_test (2)
- [x] P1.2.2 domain/routing/network.go (NetworkKey: MAC→шлюз→SSID, префикс "net-" + хэш; Remembered); daemon/network.go (порт NetworkDetector, networks.list — реестр 62 метода, capability "networks", хранилище Data["networks"]/Data["network_key"], networkTick в routingTick: смена сети → PrevNetworkKey + сброс эскалации/гистерезиса + networks.changed); cmd netinfo_{windows,linux,other}.go (SSID netsh/nmcli, шлюз route print/ip route); тесты: network_test (2) + domain network_test
- [x] P1.2.3 zapret_sweep.go: zapret.sweep (long, job-класс "zapret" лимит 1: trial-маркер 10 мин, baseline ya.ru, LaunchTrial+замер YouTube/Discord на кандидата, рейтинг ok-по-скорости, победитель → SetStrategy+Remember+zapret.changed, все bad → восстановление прежней, restored); zapret.set_strategy (mutate: SetStrategy+Remember+событие), zapret.restart (mutate); без DPI-адаптера → FEATURE_UNAVAILABLE из обработчика; планировщик: Trial.Active из маркера (bad-evidence игнорируется); health-отчёт: trial=true при активном маркере; реестр 65 методов, capability "zapret"; StreamProbe-порт (шов тестов); тесты zapret_sweep_test (6)

## P0.1 — приёмка встройки Qwen (запись)

Ветка `Go-migration`, HEAD до начала: `22200aa` (15 коммитов поверх базы плана `d55b095`).
Встройка есть: это работа предыдущей сессии (модули zapret2/tg-ws-proxy, коммиты 85d00b8…22200aa).

### Таблица «есть у Qwen → наш порт/тип»

| Что добавил Qwen (пакет/функция/метод) | Какой наш порт он реализует / чего не хватает |
|---|---|
| `internal/service` — Adapter, Detection, Profile, LaunchPlan, Readiness, SecretProvider | Основа для `DPIController`/`TgwsController`: Detect→Status, PrepareLaunch→Start, runtime stop→Stop. Чего не хватает: Strategies/SetStrategy/LaunchTrial (P1.2.3), сетевой детект (P1.2.2) |
| `internal/service/zapret2` — Detect (external/managed), Profiles, ValidateProfile, PrepareLaunch, Readiness | Адаптер `DPIController` для zapret: Status из Detect+runtime, Start/Stop через `modules.runtime.*`. Стратегий нет — нужны `.bat`-каталог/адаптер (P1.2.3) |
| `internal/service/tgwsproxy` — Detect, EnsureSecret, PortConflict, Readiness, ConnectionParams | Адаптер `TgwsController`: Status (порт 1443, MTProto), Start/Stop/Restart через `modules.runtime.*` |
| `internal/daemon/module_runtime.go` — жизненный цикл (lease, поколение, death-watcher, reconcile) | Механизм Start/Stop/Restart сервисов; рестарт демона не плодит второй процесс и не усыновляет чужой (критерий 6) |
| `internal/daemon/module_ipc.go` — `modules.runtime.*`, `modules.profiles.*`, `modules.settings.*`, `modules.credentials.get` | Готовый путь управления из оболочек; operation_id+журнал (критерий 4) |
| `internal/modulehost` — Launch (stdin-канал секрета), GracefulStop | Исполнение сервисов вне Xray-контура (критерий 2: не «узел») |
| `tools/module-tgws/run_proxy.py`, `cmd/pack-module`, рецепты сборки | Поставка пакетов; вне области трафикового ядра |

### Критерии приёмки (P0.1)

1. Реализация не в `internal/daemon` как бизнес-логика: адаптеры в `internal/service/*`, в daemon — только рантайм-оркестрация; `depguard` зелёный — **да**.
2. zapret/tgws не проходят как «узел» через `component.Load`/`Node.Compile`/`SessionExecutor` (KindService, не движок) — **да**.
3. Привилегии: только read-проверки (Windivert.sys, isAdmin через advapi32); произвольных команд нет — **да**.
4. Мутации с `operation_id` и журналом операций — **да** (`moduleOpJournal`).
5. Состояние видно через API (`modules.runtime.status`) — **да**.
6. Рестарт демона не плодит второй winws и не гасит чужой (reconcile: lease-сверка, external→blocked) — **да**.
7. Пути/конфиг не принимаются от клиента (только module_id/profile_id/типизированные настройки) — **да**.
8. tgws — MTProto-порт 1443, не SOCKS-инбаунд — **да**.
9. 44 старых метода и тесты зелёные; изменения аддитивны — **да** (реестр сейчас 54: 44 базы + 10 аддитивных модульных методов предыдущей сессии; контрактные тесты согласованы).
10. Нет второго генератора Xray-конфига мимо `config.BuildConfig` — **да** (модули конфиг Xray не строят).

Вывод: встройка пригодна как адаптерный слой для P1.2 (zapret) и P1.5 (tgws); порты `DPIController`/`TgwsController` оборачивают её в `cmd/bypass-manager`; стратегий zapret у встройки нет — P1.2.3 фиксирует это как «адаптер нужен».

## Отклонения от плана

- План говорит «44 существующих метода»; факт: реестр содержит 54 (44 базы d55b095 + 10 аддитивных `modules.*` из предыдущей сессии). Старые 44 не менялись; новые правила плана (аддитивность) соблюдаем.
- План (§1.1) ожидает встройку «Qwen» — фактически это коммиты той же ветки от предыдущей сессии (22200aa). Считаем встройку присутствующей.
- P0.2.1: существующий формат `xray_routes` поддерживает объектную запись `{"route","server"}` (routes.NormaliseRoutes); сигнатура плана `NormaliseUserRoutes → map[string]string` сервер не хранит — объектная форма принимается, поле `server` отбрасывается (серверные правила пользовательского маршрута — возможный follow-up).
- P0.4.2 Linux-минимум: `ignore-hosts` только запись (чтение списка gsettings не парсится — `Bypass` в `Read()` пусто); `PAC` не поддерживается; интерфейс `linux.Backend` не расширен (writeIgnoreHosts — метод ExecBackend через type-assert). Windows `RefreshWinINet` — реальная реализация (не заглушка).
- P0.5.3: типы `HealthEnv/HealthProbeResult/HealthProber` объявлены в `adapters.go` (не в `health.go`, как в плане) — чтобы не дублировать; период проб — константа `healthCycleMinutes=5` (настройка `health_minutes` — P1.3); `tun`-пункт в P0 всегда `off` (TUN — P1.4).
- P0.6.1: `Input` без поля `Overrides` (слои `routing.Layers` — P1.1.1); `Decision.MismatchSinceMS` добавлен (состояние гистерезиса для сохранения демоном — в §3.5 Decision его нет, но планировщик не мутирует вход); `Budgets.LastUserYouTube/LastUserDiscord` — намерение пользователя прошлого такта, чтобы возврат fallback-решения не считался «изменением пользователя» (иначе гистерезис обходился при возвращении zapret); `Trial.Active` игнорирует evidence (probe-данные недостоверны), но не блокирует переход при точно выключенном zapret; `GraceMS=0` трактуется как «не задан» → дефолт 45 с.
- P0.6.2: шов `routingRestartFn` (тесты; по умолчанию — `handleConnectionRestart`); бюджет `Data["plan"]` расширен полями `last_user_youtube/discord`, `last_action`, `last_reason`; `servicesForPlan`: нет DPI-адаптера → `Zapret=false` (запасной путь переводит потоки на VPN — согласуется с health-пунктом «адаптер не подключён» → bad); `routing.changed` публикуется при изменении решения, включая первый такт; после отказа reconfigure отсчёт гистерезиса начинается заново (планировщик сбрасывает MismatchSinceMS при действии).
- P1.1.1: сигнатура `AuditApply` дополнена параметром `full bool` (правило «full=true удаляет выпавшие домены» требует знать полноту; в §3.5 параметра нет); `ServiceDomains` возвращает простые домены (без префиксов «domain:»/«geosite:»); telegram-список продублирован локально (в config есть только неэкспортируемый `serviceDomains`).
- P1.1.2: `xray_routes` временно сливается в user-слой для `AuditApply` (в хранилище сохраняется исходный user-слой); шов `restartSession` (через `routingRestartFn`) используется планировщиком и routes.audit/rollback/apply; `DomainProber`-порт (`SetDomainProber`, по умолчанию `probe.CheckDomain`) — шов тестов аудита; `CheckDomain` при недоступном прокси не отличается от отказа соединения (detail — текст ошибки).
- P1.2.1: у встройки zapret2 нет Start/Stop (жизненный цикл — модульный рантайм), поэтому `zapretWire` реализует только Status; ActServiceStop через DPI-порт вернёт отказ (ok=false в automation.action) — полноценное управление жизненным циклом zapret и стратегии — P1.2.3; `zapret.desired` в routing.state не учитывает TUN (всегда false до P1.4).
- P1.2.2: MAC шлюза не определяется (подбор адаптера по маршруту без живой проверки ненадёжен) — ключ сети строится по шлюзу (приоритет MAC→шлюз→SSID это допускает); парсинг netsh/route/nmcli живьём не проверен (нет разрешения); `rememberNetwork` готов, вызывается из P1.2.3 (применение стратегии); после сброса гистерезиса при смене сети планировщик может начать отсчёт заново (расхождение не зависит от сети).
- P1.2.3: рейтинг кандидатов — по времени пробы YouTube (меньше мс — лучше), а не по байтам: `probe.Result` не несёт объём, порог ≥64 КиБ уже внутри CheckYouTube; baseline (ya.ru) замеряется и попадает в итог задания, но на рейтинг не влияет; `zapret.*` объявлены в IsFeatureUnavailable (доступны), а проверка адаптера — в обработчике (FEATURE_UNAVAILABLE при nil), как предписывает план; capability "zapret" объявляется всегда (IsFeatureUnavailable статичен).

## Открытые вопросы к пользователю

- нет

## Живые проверки, которые не выполнялись (и почему)

- Живые проверки не выполнялись: пользователь явного разрешения не давал; по правилам плана — только временный профиль и только по явному разрешению. Все проверки — юнит/интеграционные с фейками.