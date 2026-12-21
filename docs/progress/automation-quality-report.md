# automation-quality-report — маршрутизация, качество каналов и автоматика

Дата: 21.12.2026. Ветка `Go-migration`. База: `508d2d1d97c25119e63a6062357eed0f32d399b8`
(`origin/Go-migration`). Изменения не закоммичены и не отправлены в GitHub — рабочее
дерево содержит незакоммиченные правки и новые файлы (см. «Состав изменений»).
Прошлый отчёт `docs/progress/reachability-report.md` (f80363b) — историческое состояние.

**Главная честная рамка.** Сделано ядро и вертикальный срез: режимы автоматики
(`internal/domain/automation`) с валидацией, эффективной политикой и миграцией; пассивное
качество, классификатор деградации, рейтинг (score/rank) и пул узлов как чистые пакеты с
тестами; decision-контур flowproxy с `Allowed`-путями вместо безусловного резерва `proxy`;
живые счётчики relay и события UDP; нагрузочный стенд A/B/C; пассивный сбор качества
в боевом `AdaptiveSession` (закрытие потока → `quality.Tracker`, открытия и RTT) и
read-only RPC `connections.list`, `quality.nodes`, `quality.history` с `bypass-ctl`.
**Срез 21.12.2026:** классификатор деградации подключён к `AdaptiveSession` — по
пассивным окнам `Tracker` (download) фоновая оценка переводит **новые** потоки
`direct→proxy` (`reason=quality_degraded`) и возвращает их после удержания 120 с и
двух независимых здоровых наблюдений; публикуются события `quality.degraded`,
`quality.recovered`, `routing.action_required`. Контрольная передача (`speed_confirm`)
**не выполняется** — только классификатор; посекундные байты и спрос (`OnDemand`) в
production-трекер подаёт фоновая оценка из `Flows()` (кумулятивные RX/TX живых TCP-потоков,
см. «Срез 21.12.2026 (сэмплирование живых потоков)» и оговорки ниже).
**Срез 21.12.2026 (продолжение):** добавлены RPC `routing.respond` (одноразовый токен в
`routing.action_required`, дедупликация 10 мин, `allow_once`/`change_profile`/`ignore`,
разделы 8/10 плана) и `quality.test` с бюджетом диагностических загрузок за скользящий
час (`internal/domain/quality/budget.go`, `internal/daemon/quality_test_rpc.go`,
разделы 6/10 плана) — см. «Срез «routing.respond»» и «Срез «quality.test и бюджет»».
Контрольная передача (`speed_confirm`) в пути принятия решения о деградации
**по-прежнему не выполняется**: `quality.test` — отдельная ручная диагностика, её
результат маршрут не меняет.
**Не сделано**: подача спроса из очереди отправки ОС (сейчас `OnDemand` — эвристика по
приросту кумулятива), привязка `Score/Rank` и `nodepool` к смене узла в
`executor/connection`, событие `node.changed`,
изменения TUN/Zapret2/TGWS, полевой прогон из РФ, полный прогон стенда A/B/C
(каталог сервисов v1, компиляция не-доменных matchers в Xray/sing-box и
доверенный импорт пакета с подписью/размером/откатом — см. матрицу и срез
«Доверенный импорт каталога»). Оговорки
`quality.test`: детектор лимитной сети к демону не подключён (`SetQualityTestMetered`
по умолчанию `false`, в `cmd` не вызывается); идемпотентность `operation_id` — в памяти
сервера (после перезапуска — новая задача); режим `full` на полные 20 МиБ и внешний
HTTPS не гонялись (тесты — на `httptest.NewTLSServer` с тестовым адаптером).
Отдельного хука kill switch у `routing.respond` нет — проверка идёт по
effective-решению и policy-флагам.

## Состав изменений

Изменены (M): `cmd/bypass-manager/adaptive.go`, `cmd/bypass-ctl/main.go`, `cmd/bypass-ctl/main_test.go`,
`contracts/ipc/v1/registry.json`, `docs/api.md`, `docs/routing-profiles.md`,
`internal/component/flowproxy/{relay,server,udp}.go`,
`internal/daemon/{adaptive,contract_test.go,reachability,registry,routing_state,server,settings}.go`.

Новые (??): `cmd/bypass-manager/adaptive_decide_test.go`, `docs/adr/ADR-025-automation-modes.md`,
`docs/progress/automation-lab-results.md`, `docs/progress/automation-quality-report.md`,
`internal/component/flowproxy/{flow.go,live_test.go}`,
`internal/daemon/{adaptive_plan_test.go,automation.go,automation_settings_test.go,quality_analytics.go,quality_degrade.go,quality_degrade_test.go,quality_rpc.go,quality_rpc_test.go,quality_sample.go,quality_sample_test.go}`,
`internal/domain/automation/` (automation.go, settings.go, effective.go, migrate.go, тесты, fuzz),
`internal/domain/quality/` (types.go, passive.go, degrade.go, score.go, тесты, fuzz, bench),
`internal/kernel/nodepool/` (pool.go, pool_test.go), `tools/lab/bench/` (тег `lab`, 13 файлов).

Срез 21.12.2026 (продолжение) добавил новые файлы:
`internal/domain/quality/{budget.go,budget_test.go}`,
`internal/daemon/{routing_respond.go,routing_respond_test.go,quality_test_rpc.go,quality_test_rpc_test.go}`;
изменены `cmd/bypass-ctl/main.go`, `cmd/bypass-ctl/main_test.go`,
`contracts/ipc/v1/registry.json` (78 методов: `routing.respond` и `quality.test`),
`internal/daemon/{contract_test.go,registry.go,server.go,adaptive.go,quality_degrade.go,settings.go,routing_wake.go,network.go}`,
`docs/api.md`.

## Как включить три режима

Объект `automation` — ключ настроек, принимается в `settings.patch` (строгая валидация,
`INVALID_PARAMS` при неизвестном ключе/типе/конфликте) и возвращается в `settings.get`
(нормализованный, плюс верхнеуровневый блок `automation` с `preset`, `custom`,
`switches{desired,effective,source,reason}`, `budget_bytes`, `pool`, `capture`, `compatibility`).
Читают его также `reachability.status` (`automation.preset/custom/effective`, `budget_bytes`),
`reachability.explain` (`automation_preset`, `decision_source`) и `routing.state`.

- **manual**: всё, что может изменить путь/узел/модули, выключено и не включается
  override'ом (`use_catalog`, `unknown_destinations=default_path`, `select_path`, `fallback`,
  `select_node`, `switch_node`, `multi_node`, `select_strategy`, `restore_direct`,
  `heal_modules`). Пассивные измерения (`passive/goodput/latency/loss/jitter`) независимы и
  по умолчанию включены, но права на автодействия не дают.
- **profile**: только явные правила профиля (`routing_profiles`) и ручные маршруты.
- **automatic**: переключатели включены; `unknown_destinations=auto`; `speed_confirm=on_suspicion`;
  `heal_modules` — только разрешённые модули (область задаёт профиль/каталог).

Пример (automatic с явными overrides и бюджетом):

```json
{"operation_id":"auto-1","expected_config_rev":7,"patch":{"automation":{
  "version":1,"preset":"automatic","default_path":"direct",
  "overrides":{"notify_switches":true},
  "budget":{"level":"balanced"},
  "pool":{"allow":["node-a","node-b"],"max_ready":2},
  "capture":"existing"}}}
```

Смена preset сбрасывает overrides **только** при `"reset_overrides":true` в том же patch;
иначе явные overrides пользователя сохраняются. Несовместимый old/new в одном patch —
`INVALID_PARAMS`. Старые настройки мигрируют компоновщиком `Migrate` (идемпотентно,
копия исходных `reachability`/`routing_profiles` кладётся в `automation_backup` в той же
записи): `profiles→profile`, `all_captured→automatic`, `off` с встроенным fallback→
`automatic`, `off` без него→`manual`; чужие ключи не теряются. Противоречие старых
`reachability.mode` и нового `automation.preset` (`ResolveLegacy`) → `INVALID_PARAMS`,
ничего не сохраняется.

Пример блокировки автосмены (automatic, но узел не переключать и спрашивать):

```json
{"operation_id":"auto-2","expected_config_rev":8,"patch":{"automation":{
  "version":1,"preset":"automatic",
  "overrides":{"switch_node":false,"ask_before_switch":true}}}}
```

Откат: вернуть `"preset":"manual"` (или `"profile"`) тем же `settings.patch`; полностью —
`settings.patch` с прежним объектом `automation` либо удалить ключ (тогда снова действует
компоновщик совместимости). Бэкап `automation_backup` в `storage.State.Data` хранит
исходные legacy-значения. При отключённых пробах (`active_checks=off`) планировщик не
создаётся, а поздние результаты отбрасываются по epoch/armed-проверке (`Arm`/`Retire`).

## Проверка по требованиям (PASS/FAIL/SKIP/BLOCKED/FIELD_NOT_RUN)

| Требование | Файлы / точка подключения | Тест | Результат | Статус |
| --- | --- | --- | --- | --- |
| Режимы manual/profile/automatic, overrides, reset_overrides, конфликты, источники | `internal/domain/automation/*` | `go test ./internal/domain/automation` | матрица Effective ×3 preset, приоритеты, конфликты, round-trip, fuzz | PASS |
| Миграция legacy, идемпотентность, бэкап, конфликт old/new | `migrate.go`, `daemon/settings.go`, `daemon/automation.go` | `TestAutomation*` в `internal/daemon` | миграция всех legacy-сочетаний; `INVALID_PARAMS` без записи | PASS |
| Тумблеры реально управляют решениями | `daemon/adaptive.go` (`Plan`, `Ready/Retire`, `ObserveAt`) | `adaptive_plan_test.go`, `adaptive_decide_test.go` | `active_checks=off` → нет планировщика; `passive=false` → события игнорируются; `unknown_destinations=default_path` → default; `fallback=true` → `[direct proxy]`, `false` → `[direct]`; manual/VPN-only → без direct | PASS для этих тумблеров; `heal_modules/select_node/switch_node/multi_node/strategy` в боевом исполнении не подключены — PARTIAL |
| Убрать безусловный резерв `proxy` в flowproxy | `flowproxy/server.go` (`Decide`, `Allowed`) | `flowproxy/live_test.go` | при `Decide` пробуются только `Allowed`; пустой набор → отказ с причиной; ошибка direct при `Allowed=[direct]` не уводит на proxy | PASS |
| Пассивные измерения: полезные байты после записи, ring 30×1с, история 5 мин, goodput, RTT/jitter EWMA 0.2, потери только по подтверждениям, coverage/null | `internal/domain/quality/passive.go`; `daemon/quality_analytics.go` (`recordQuality`, ключ наблюдения), `daemon/quality_sample.go` (`sampleQualityFlows`) | `passive_test.go`, `fuzz_test.go`, `bench_test.go`, `TestQualityPassiveCollector`, `TestQualityLiveSampling*` | окна/переполнение/reset/двойной проход/`null` вместо 0; живые TCP-потоки `Flows()` сэмплируются каждую секунду (`OnBytesOnce` по FlowID, кумулятивные RX→upload/TX→download), закрытие `ObserveCloseFlow` добавляет только остаток дельты; `OnOpenOK/Error`, `OnRTT` из `ObserveAt/Probe`; guard'ы `passive=true`, epoch, active session | PASS (пакет и боевой сбор: TCP — посекундно и по закрытию, UDP — только по закрытию) |
| Деградация: 3 окна ≥80% при спросе, пауза/backpressure не деградация, локализация, 120 с удержание, ≤2 переключений/10 мин, node rotation отдельно | `quality/degrade.go`; `daemon/adaptive.go` (`Plan`, `Ready/Retire`), `daemon/quality_degrade.go`, `daemon/quality_analytics.go`, `daemon/quality_sample.go` | `degrade_test.go`, `bench_test.go`, `quality_degrade_test.go` (fake clock: a/c/d/e/f/g/h + бюджет + passive-бюджет), `quality_sample_test.go` (непрерывный поток 8 МиБ/с→1024 Б/с, пауза, закрытие без двойного счёта), `flowproxy/switch_test.go` | fake-clock: пауза/без спроса не деградация; throttle suspect→degraded; shared network; budget. Боевой срез: тикер 1 с (Ready→Retire) сэмплирует `Flows()` → `OnBytesOnce` + `OnDemand` по приросту TCP, download-окна Tracker → `Classifier.Evaluate`, новые потоки direct→proxy с `reason=quality_degraded`, гейты `select_path/switch_node/fallback/ask_before_switch/manual/VPN-only/block`, hold 120 с, 2 здоровых наблюдения с разносом ≥10 с, `SwitchBudget` ≤2/10 мин, события `quality.degraded/recovered` + `routing.action_required`, дедуп 30 с | PASS для пассивного классификатора и переключения новых потоков (в т.ч. на непрерывном потоке без sleep, fake clock); контрольная передача (`speed_confirm`) не делается; `OnDemand` — эвристика по приросту кумулятива, а не очередь отправки ОС — PARTIAL |
| Рейтинг: штрафы 35/25/30/0/10 и т.д., масштабы, сравнение по общему набору, ≥5 отсчётов, выигрыш ≥20% и ≥5 пунктов, `prefer_direct`, pinned | `quality/score.go` | `score_test.go`, `BenchmarkScore` | 37 ns, 0 allocs; pinned/prefer_direct/allowSwitch | PASS (пакет); в боевом выборе узла не подключён — FAIL |
| NodePool: Acquire/Release/Snapshot/Drain/Close, lease, поколения, статусы, max_ready 2 (до 4), 1 starting, pinned не вытесняется, cooldown, drain 60 с | `internal/kernel/nodepool/pool.go` | `pool_test.go` (25 тестов) | все переходы; Close освобождает lease | PASS (пакет); к `executor/connection` не подключён — FAIL |
| UDP-события: дейтаграммы/байты, первый ответ, последняя активность, причина завершения (`idle/control_closed/epoch_changed/server_closed`), фрагменты/чужой источник/нет ассоциации — drop | `flowproxy/udp.go`, `flow.go` | `live_test.go`, `fuzz_test.go` | FirstReply несёт RX/TX/UDPRX/UDPTX; исправлена гонка учёта RX (мьютекс `txMu`), 30/30 прогонов | PASS |
| Захват Windows/Linux TUN, VPN-only, смена сети, петли | — | — | в этой сессии не менялось и не проверялось | FAIL (не сделано) |
| RPC read: `connections.list`, `quality.nodes`, `quality.history` (op_type read, capability routing, маскированная цель, без payload/путей/URL) | `daemon/quality_rpc.go`, `daemon/server.go`, `daemon/registry.go`, `contracts/ipc/v1/registry.json`, `cmd/bypass-ctl/main.go` | `TestConnectionsListRPC`, `TestQualityNodesRPC`, `TestQualityHistoryRPC`, `TestQualityRPCRegistry`, `TestContractV1`, `TestAllMethodsReachable`, `TestConnectionsQualityArgs` | методы в REGISTRY и не в FEATURE_UNAVAILABLE; пустой `liveReach` → пустые массивы; `quality.nodes`: поля node/host/port/protocol/rx_bps/tx_bps/coverage/last_seen_ms/source=passive; `generated_at` RFC3339 UTC, `collected_at_ms` unix ms | PASS |
| RPC `routing.respond` (раздел 8/10): одноразовый токен в `routing.action_required` для мягкого ограничения (`crypto/rand` hex, `policy_revision`, `generation`, `scope` `"протокол://host:port"`, `reason`, `allowed_actions` allow_once/change_profile/ignore, `ttl_ms=120000`), дедуп события 10 мин по сети/назначению/причине; `allow_once` атомарно гасит токен под `actionMu` и даёт ровно один новый `Plan` `proxy` с `reason=action_required_allow_once`; `change_profile` через общий `applySettingsPatch`; `ignore`; идемпотентность `operation_id` | `internal/daemon/routing_respond.go`, `daemon/quality_degrade.go`, `daemon/adaptive.go`, `daemon/registry.go` (`handlerFor`), `contracts/ipc/v1/registry.json`, `cmd/bypass-ctl/main.go` | `routing_respond_test.go` (11 тестов: токен/allow_once, идемпотентность, дедуп 10 мин и чистка, истёкший токен, ревизия/поколение/сеть, строгий отказ, событие без токена, change_profile, ignore, конкурентность, плохой токен), `TestRoutingRespondArgs` (`cmd/bypass-ctl`), `TestContractV1`, `TestAllMethodsReachable` | все зелёные; `allow_once` не обходит строгий `block`, VPN-only, `ProxyAllowed=false`, manual/`select_path=false`; первый новый Plan → `proxy`, следующий снова `direct`; потребление в момент выдачи решения; смена настроек/сети/`wakeRouting` аннулирует токены и разрешения; отдельного хука kill switch нет — проверка по effective-решению и policy-флагам | PASS (с оговорками: см. срез «routing.respond») |
| RPC `quality.test` + бюджет (раздел 6/10): отменяемая задача `start/status/cancel`, режимы small/extended/full, цели только из `quality_test_targets`, лимит байт даже без `Range`, скользящий час бюджета | `internal/domain/quality/budget.go`, `daemon/quality_test_rpc.go`, `daemon/registry.go` (`handlerFor`), `contracts/ipc/v1/registry.json` (78 методов), `cmd/bypass-ctl/main.go`, `docs/api.md` | `budget_test.go` (4 теста), `quality_test_rpc_test.go` (11 тестов: small, игнор `Range`, бюджет и гейты, cancel, тайм-аут partial, редирект/статусы, цели и валидация, служебные адреса, идемпотентность/конфликт, параллельный старт, персист бюджета через рестарт), `TestContractV1`, `TestAllMethodsReachable` | все зелёные на `httptest.NewTLSServer` + тестовый адаптер | PASS (с оговорками: metered-шов `SetQualityTestMetered` не подключён в `cmd`; идемпотентность `operation_id` в памяти; полный 20 МиБ не гонялся; внешний HTTPS не проверялся) |
| Расширение `reachability.reset` | — | — | метод есть с HEAD без изменений; расширение в этих срезах не делалось | FAIL (не сделано) |
| События `quality.degraded`/`quality.recovered`/`routing.action_required` через шину `Server.bus` (type, timestamp, reason, correlation_id, old/new decision, scope, allowed_actions, ttl_ms=120000; дедуп 30 с; неблокирующая публикация) | `daemon/quality_degrade.go`, `kernel/events.go` | `quality_degrade_test.go` (a/d/g/h) | `Publish` использует `select/default` + resync, медленный клиент не блокирует; host маскирован; `routing.action_required` при `switch_node=false`/`ask_before_switch=true`/`shared_network_problem`/`switch_budget_exhausted` | PASS (события); дедуп `quality.degraded/recovered` 30 с; `routing.action_required` для мягкого ограничения несёт токен и дедуплицируется 10 мин (срез `routing.respond`); `node.changed` не делался |
| Каталог сервисов v1 (`service_catalog`): встроенные `proxy/youtube/discord/telegram/audit/demo_media`, matchers, allow-list механизмов, `ordered_paths`, `fallback`, `probe_policy`, строгая валидация → `INVALID_PARAMS` без сохранения; планировщик/state/health/генераторы по id из эффективного каталога; смена цепочки `demo_media` и новая группа через `settings.patch` без пересборки; legacy-ключи совместимы; не-доменные matchers (`domains/suffixes/ips/cidrs/protocols/ports/port_ranges/processes/game_ports`) компилируются в оба генератора | `internal/domain/servicecatalog/{catalog,match}.go`, `domain/routing/{settings,profiles}.go`, `kernel/routing/{plan,policy_fallback,policy_zapret,policy_escalation}.go`, `daemon/{routing_planner,routing_modules,routing_state,routing_loop,routing_input,health,settings}.go`, `domain/config/{config,service_matchers}.go`, `cmd/bypass-manager/engine_sing.go`, `docs/routing-profiles.md`, `docs/api.md` | `servicecatalog/{catalog_test,matchers_test}.go`, `kernel/routing/catalog_plan_test.go`, `domain/config/{service_routes_test,service_matchers_test}.go`, `daemon/{service_catalog_test,service_catalog_matchers_test}.go`, `cmd/bypass-manager/{engine_config_test,service_matchers_engine_test}.go` | demo_media: `zapret` → `vpn`/`direct` по патчу и обратно; custom `custom.example` → `vpn`/proxy, старые группы не меняются; пользовательская группа с ip_cidr+port+port_range+protocol+process+game_port даёт ожидаемые поля в Xray (`domain`/`ip`/`port`/`network`/`processName`) и sing-box (`domain`/`domain_suffix`/`ip_cidr`/`port`/`port_range`/`network`/`process_name`), в т.ч. сквозь `settings.patch` → `config.Input`; строгий `block`/VPN-профиль стоит раньше каталожного process/port правила; невалидный IP/CIDR, порт/диапазон, протокол, процесс, лишние поля → INVALID_PARAMS, ревизия 0; golden Xray (`demo.invalid`) без изменений; тесты без сети/DNS | PASS для компиляции matchers и доверенного импорта пакета (подпись ed25519, sha256, размер 256 КиБ/64 группы/8192 matchers, version_conflict/downgrade, компиляция Xray `BuildConfig` + sing-box `CompileSingServiceRules` до сохранения, атомарный `Store.Save`, бэкап и откат, идемпотентность operation_id через журнал, ключи только из `<data-dir>/service_catalog_keys.json`, нет URL/ключей в production-коде); PARTIAL: порт/протокол matchers каталога действуют в правилах движка, а не в `AdaptiveSession.match` (адаптивный выбор — по явному профилю), цепочки legacy-групп `youtube/discord/telegram` меняются только старыми ключами, полная сборка `singConfig` с узлом при импорте не вызывается (проверена чистая функция правил + структурное покрытие), сетевого источника/автообновления нет намеренно |
| Нагрузочный стенд A/B/C (раздел 11) | `tools/lab/bench` (тег `lab`) | `go test -tags lab ./tools/lab/bench` (7 тестов), быстрый прогон | см. ниже | PASS для стенда; целевые цифры на полном масштабе не подтверждены — FAIL/не запускался |
| Полевой прогон из РФ (раздел 12) | сценарий ниже | — | не выполнялся | FIELD_NOT_RUN |
| `go test -race` | — | — | в окружении нет C-компилятора (CGO_ENABLED=0, gcc/clang/zig отсутствуют) | BLOCKED |
| `TestExternalComponents` | — | — | `BM_COMPONENTS` не задан, внешние компоненты не предоставлены | SKIP |

Функции, существующие только в тестах/стенде: `quality.Score/Rank` вне
тестов/стенда, `nodepool.Pool` вне тестов, `flowproxy`-роли bench
(echo/limiter/upstream/gen). `quality.Classifier` в боевом `AdaptiveSession` уже
влияет на решения `Plan` для новых потоков (пассивные окна download); `Score/Rank`
и `nodepool` на решения не влияют. `quality.Budget` и `quality.test` живут только в
RPC-слое демона (`quality_budget.json` профиля, ручной вызов), `routing.respond` —
боевой RPC, но `SetQualityTestMetered` в `cmd/bypass-manager` не вызывается.
`quality.Tracker` в бою собирает пассивные данные
посекундно из `Flows()` для живых TCP-потоков (и остаток — при закрытии) и отдаёт их
через `quality.nodes/history` (в `quality.nodes` добавлено поле `state` — состояние
классификатора по download; `confidence` есть только в событиях перехода). UDP-поток
учитывается только при закрытии. В стенде (роль C) трекер запитан покадрово.

## Срез «деградация → новые потоки на резервный путь» (21.12.2026)

- **Оценка.** `AdaptiveSession.Ready()` запускает тикер 1 с (`startQualityLoop`),
  `Retire()` останавливает и ждёт выхода (`stopQualityLoop`); часы сессии —
  `a.clock` (nil → `time.Now`), в тестах fake clock + ручной такт
  `evaluateQuality(now)` (`qualityNoLoop`). Такт: `Classifier.Evaluate(now)` по
  ключам `Tracker`, рассматриваются переходы `download` для `path=direct`.
  Пассивный сбор идёт только при effective `passive=true`.
- **Переключение новых потоков.** При `KindDegraded` и разрешённых гейтах
  (`select_path`, `switch_node`, `fallback`, `ask_before_switch=false`,
  `ProxyAllowed`, не `shared_network_problem`, бюджет `SwitchBudget` ≤2/10 мин)
  `Plan()` для новых потоков возвращает `primary=proxy`, `allowed=[proxy]`,
  `reason=quality_degraded`. Явное правило профиля (`policy_forced`) не
  переопределяется; `block` и VPN-only (`DirectAllowed=false`) не обходятся;
  `allowed` не расширяется сверх политики. Открытые потоки не трогаются:
  `flowproxy` решает путь один раз на CONNECT/ASSOCIATE (тест
  `TestDecideExistingFlowKeepsUpstream`: старый поток продолжает обмен через
  direct после смены решения, новый идёт через proxy).
- **Возврат.** Только после удержания 120 с и `KindRecovered` классификатора
  (2 здоровых окна с подтверждённым спросом и разносом стартов ≥10 с), при
  `DirectAllowed=true` и разрешённой автосмене; переход тоже учитывается в
  бюджете. `quality.recovered` несёт `old_decision=proxy`, `new_decision=direct`.
  Если бюджет исчерпан, состояние остаётся на proxy (`pendingRecover` повторяет
  попытку на следующих тактах, публикуется `routing.action_required`).
- **Гейты и предупреждения.** `switch_node=false` или
  `ask_before_switch=true`: `Plan` остаётся direct с прежним reason,
  публикуются `quality.degraded` (`new_decision=direct`, `blocked_by`) и
  `routing.action_required` (`reason`, `scope=adaptive`, `allowed_actions`,
  `ttl_ms=120000`). `manual` (`select_path=false`): переключения нет, только
  `quality.degraded`, без `action_required`. Общая проблема
  (`shared_network_problem`): без переключения, `action_required` с
  `allowed_actions=[keep_direct]`. Важно: `Classifier.Localize` возвращает
  `shared_network_problem` и когда активен только direct; поэтому daemon считает
  проблему общей только если локализация shared **и** наблюдается медленная
  альтернатива (не-direct ключ в состоянии suspect/degraded/recovering за 60 с).
- **События.** Публикуются через `Server.bus.Publish` (существующая шина;
  `Publish` неблокирующий: переполнение подписки → resync). Формат: `type`,
  `timestamp` (RFC3339Nano), `timestamp_ms`, `reason`, `correlation_id`,
  `scope`, `old_decision`, `new_decision`, маскированный `host`, `port`,
  `protocol`, `direction`, `confidence`, доказательства (`window_goodput_bps`,
  `baseline_bps`, `drop`, `slow_windows`), `blocked_by`/`localization`;
  у `routing.action_required` — `allowed_actions`, `ttl_ms`, `ttl_s`.
  Дедупликация — не чаще раза в 30 с на тему/причину/блокировку/цель.
- **Честные ограничения.** (1) Контрольная передача не выполняется вообще:
  решение принимается только пассивным классификатором; `speed_confirm` и
  активные пробы для подтверждения не используются, бюджет `passive` (0 байт)
  не тратится. (2) Посекундные байты и спрос теперь подаются в runtime из
  `Flows()` (см. следующий срез): это кумулятивные полезные байты после
  успешной записи; `OnDemand` — эвристика «за эту секунду был прирост > 0»,
  а не реальная очередь отправки ОС, поэтому backpressure на стороне
  приложения целиком этим не моделируется. В тестах окна и спрос подаются
  с fake clock. (3) `ask_before_switch` по умолчанию `true`
  во всех preset, поэтому авто-переключение пути работает только при явном
  `overrides.ask_before_switch=false`. (4) `routing.action_required` —
  только событие; RPC `routing.respond` на момент этого среза не был добавлен
  (добавлен позже — см. срез «routing.respond»). (5) `confidence` в
  `quality.nodes` не добавлен (только `state`). (6) UDP-ассоциация не
  сэмплируется посекундно (цель может меняться, спрос встречной стороной не
  подтверждён) — её байты учитываются только при закрытии, спрос для UDP не
  выставляется.

Тесты среза: `internal/daemon/quality_degrade_test.go` — (a) direct→proxy и
событие, (c) пауза/без спроса, (d) `switch_node=false`/`ask_before_switch=true`,
(e) manual, (f) VPN-only, (g) восстановление после hold и 2 наблюдений,
(h) shared network, лимит бюджета переключений, старт/стоп тикера, passive
бюджет без активных проб; `internal/component/flowproxy/switch_test.go` — (b)
открытый поток не мигрирует. Прогон `-count=10` новых тестов — PASS.

## Срез 21.12.2026 (сэмплирование живых потоков)

- **Такт.** В `evaluateQuality(now)` перед `Classifier.Evaluate` вызывается
  `sampleQualityFlows(now)`: снимок `a.Flows()` (в бою —
  `flowproxy.Server.Flows()`), те же fake-clock тесты, без sleep. Берутся
  только TCP-потоки с совпадающим `Epoch` и непустым `Upstream`.
- **Байты.** Для каждого потока `OnBytesOnce(flowID, key, upload, RX, now)` и
  `OnBytesOnce(flowID, key, download, TX, now)`: RX — клиент→цель,
  TX — цель→клиент (полезные байты после успешной записи, без заголовков
  SOCKS; как в `LiveStats`, сверх `FlowInfo` ничего не приписывается). Ключ —
  тот же `qualityKey(target, upstream, udp)` с scope `adaptive`, path/node =
  upstream, generation = epoch, что и у `ObserveCloseFlow`/`ObserveAt`.
  Двойной проход (сэмпл + закрытие) не дублирует байты: закрытие идёт через
  `ObserveCloseFlow(flowID, …)` и добавляет только остаток дельты; поток
  чужого epoch и потоки разных ключей не смешиваются.
- **Спрос.** `OnDemand(key, dir, true)` вызывается только при приросте
  кумулятивного счётчика направления за такт (`OnBytesOnce` вернул >0) и
  только для TCP; при отсутствии прироста (пауза/простой/backpressure) спрос
  снимается (`OnDemand(..., false)`), в том числе когда поток исчез из снимка.
  Это эвристика по приросту кумулятива, а не очередь отправки ОС.
- **UDP.** UDP-ассоциации в сэмплирование не входят: у них меняется цель, а
  односторонняя передача/тишина не подтверждают ограничение. Для UDP
  остаётся прежний учёт по закрытию без `OnDemand`.
- **Тесты.** `internal/daemon/quality_sample_test.go`: непрерывный поток
  8 МиБ/с 5 с → 1024 Б/с 20 с (fake clock, по такту в секунду) даёт
  `quality.degraded`, `slow_windows=3` и Plan нового потока `proxy [proxy]`
  (`reason=quality_degraded`), байты учтены ровно один раз; пауза 20 с без
  прироста — нет `OnDemand`/деградации; закрытие посреди потока с хвостом
  байт и повторным `EventFlowClose` — сумма равна финальному кумулятиву,
  `Overflow=0`.

## Срез «routing.respond» (21.12.2026, раздел 8/10 плана)

- **Событие с токеном.** `routing.action_required` для **мягкого** ограничения
  (политика разрешает `direct` и `proxy`, `select_path=true`) кроме прежних полей
  несёт одноразовый `token` (`crypto/rand`, hex), `policy_revision`, `generation`,
  `scope` (`"протокол://host:port"`), `reason`, `allowed_actions`
  (`allow_once`/`change_profile`/`ignore`), `ttl_ms=120000`, `expires_at_ms`.
  Строгие случаи (`block`, VPN-only, `manual`/`select_path=false`, `ProxyAllowed=false`)
  токена не получают — только прежние `allowed_actions`. Дедупликация события —
  10 минут по сети/назначению/причине; повтор не плодит токены, истёкшие чистятся.
- **RPC `routing.respond{operation_id, token?, action, patch?, expected_config_rev?}`**
  (`internal/daemon/routing_respond.go`), идемпотентен по `operation_id` (иной
  отпечаток — `OPERATION_CONFLICT`).
  - `allow_once`: токен проверяется (существует, `now <= expires_at`, не погашен и не
    отменён, действие в `allowed_actions`, совпадают `policy_revision`, сеть,
    `generation`) и атомарно гасится под `actionMu`; кладётся одноразовое разрешение.
    Первый новый `Plan` для совпадающего назначения (TCP connect или UDP ASSOCIATE)
    даёт `primary=proxy`, `allowed=["proxy"]`, `reason=action_required_allow_once`;
    следующий снова `direct`. Разрешение потребляется в момент выдачи решения: если
    соединение не состоялось, оно всё равно считается использованным; открытые потоки
    не трогаются.
  - `change_profile`: `patch` применяется через общий `applySettingsPatch` (та же
    валидация, `STALE_REVISION`, журнал `operation_id`, `wakeRouting`) и аннулирует
    все pending-токены и одноразовые разрешения.
  - `ignore`: помечает токен погашенным/отклонённым (`status:"ignored"`), дальше
    работает обычная дедупликация 10 минут.
- **Инвалидация.** Смена настроек, сети или `wakeRouting` аннулирует токены и
  разрешения (плюс ленивая проверка по ревизии/поколению). Строгий `block`,
  VPN-only, `ProxyAllowed=false`, `manual` с `select_path=false` одноразовым
  разрешением не обходятся — `INVALID_PARAMS` с понятным текстом. Отдельного хука
  kill switch нет: проверка идёт по effective-решению и policy-флагам.
- **Регистрация и CLI.** `registry.json` (77 методов на тот момент, затем 78 после
  `quality.test`), `registry.go`, `handlerFor`, `contract_test`; `docs/api.md`.
  CLI:

  ```
  bypass-ctl routing respond -data-dir <каталог> -operation-id <id> -action allow_once -token <токен>
  bypass-ctl routing respond -data-dir <каталог> -operation-id <id> -action change_profile -patch-file patch.json -expected-rev <n>
  bypass-ctl routing respond -data-dir <каталог> -operation-id <id> -action ignore -token <токен>
  ```

- **Тесты.** `internal/daemon/routing_respond_test.go` (11 тестов, включая
  конкурентный `allow_once` и отказ строгим политикам), `TestRoutingRespondArgs` в
  `cmd/bypass-ctl`.

## Срез «quality.test и бюджет» (21.12.2026, раздел 6/10 плана)

- **Бюджет** (`internal/domain/quality/budget.go` + `budget_test.go`): скользящий час
  из 60 минутных корзин; `Reserve` (резерв верхней оценки `2×limit` на обе стороны
  A/B), `Commit`, `Refund`; персист в JSON (`quality_budget.json` профиля); часы
  инъецируются (ход назад не освобождает лимит). Лимиты по `automation.budget`:
  `passive` 0 / `economy` 2 МиБ / `balanced` 10 МиБ / `extended` 50 МиБ.
- **RPC `quality.test{operation_id, action: start|status|cancel, mode: small|extended|full, target?, bytes?}`**
  (`internal/daemon/quality_test_rpc.go`).
  - Цели — только из нового ключа настроек `quality_test_targets` (список https URL,
    строгая валидация, до 8 записей); loopback допускается только тестовым адаптером;
    пустой список → понятная ошибка «не настроены тестовые ресурсы». Редиректы
    запрещены (`redirect_not_allowed`), cookies не шлются (`Jar=nil`), dial
    закреплённым публичным IP (без повторного резолва), TLS с проверкой сертификата.
  - Режимы: `small` — 64 КиБ по умолчанию (жёсткий предел 256 КиБ), тайм-аут 5 с;
    `extended` — до 2 МиБ, 12 с; `full` — только ручным вызовом и с явным `bytes`
    ≤ 20 МиБ, 60 с. Лимит соблюдается, даже если сервер игнорирует `Range`; отказ при
    любом служебном/приватном/loopback адресе. Тайм-аут с уже полученными данными →
    `partial=true`, `confidence=low`. Считаются полезные байты после заголовков,
    `ttfb_ms`, устойчивая скорость.
  - Гейты: effective `active_checks=off` → отказ `active_checks_disabled` без
    загрузок; `metered` → отказ `metered` (шов `SetQualityTestMetered(func() bool)`,
    по умолчанию `false`, в `cmd` не подключён — детектора лимитной сети в демоне
    нет); нехватка бюджета → `budget_exhausted`. После завершения
    `Commit(прочитанное×2)` и возврат остатка резерва.
  - Одна активная задача; `cancel` с ожиданием завершения; идемпотентность
    `operation_id` — в памяти сервера (после перезапуска демона это новая задача);
    повтор с другими параметрами — `OPERATION_CONFLICT`.
- **Регистрация и CLI.** `registry.json` (78 методов), `contract_test`, `docs/api.md`.
  CLI:

  ```
  bypass-ctl quality test -data-dir <каталог> -operation-id <id> -action start -mode small
  bypass-ctl quality test -data-dir <каталог> -operation-id <id> -action start -mode extended -target <URL из quality_test_targets>
  bypass-ctl quality test -data-dir <каталог> -operation-id <id> -action status
  bypass-ctl quality test -data-dir <каталог> -operation-id <id> -action cancel
  ```

  Тайм-аут клиента `quality test` по умолчанию 10 с; для `extended`/`full` добавляйте
  `-timeout 75s`.

- **Оговорки (честно).** (1) `metered`-шов не подключён: без внешнего вызова
  `SetQualityTestMetered` демон лимитную сеть не распознаёт, отказ `metered`
  проверен только тестом. (2) Идемпотентность `operation_id` не переживает
  перезапуск демона (журнал `operations` не задействован). (3) Полный объём
  `full` 20 МиБ не гонялся, только малые лимиты в тестах. (4) Внешний HTTPS не
  проверялся: тесты — `httptest.NewTLSServer` + тестовый адаптер с `AllowLoopback`
  и своим `TLSConfig`; боевой dial закреплённым публичным IP и проверка сертификата
  покрыты кодом, но не живым прогоном. (5) `quality.test` — ручная диагностика: на
  решения `Plan` и на `speed_confirm` она не влияет.

## Срез «Каталог сервисов v1» (21.12.2026)

- **Сделано.** Доменный пакет `internal/domain/servicecatalog`: встроенный
  каталог из текущего поведения (`proxy`, `youtube`, `discord`, `telegram`,
  `audit`, `demo_media` → `demo.invalid`, цепочка `["zapret","vpn"]`),
  `version: 1`, ревизия, matchers (`domains/suffixes/ips/cidrs/protocols/ports/
  processes/game_ports`), allow-list механизмов (`direct/proxy/vpn/zapret/
  tgws/xray`), `ordered_paths`, `fallback`, `probe_policy`, `requires`, строгая
  валидация (ошибка → `INVALID_PARAMS`, состояние не меняется). Ключ
  `service_catalog` добавлен в `routing.IsSettingsKey/ValidateKey`,
  `Settings.ServiceCatalog`, `settings.get` (эффективный каталог с ревизией).
  Планировщик оценивает stream/messenger-группы по `ordered_paths` из каталога;
  daemon (`routing_planner`, `routing_modules`, `routing_state`,
  `routing_loop`, `health`, `routing_input`) берёт группы по id; пути
  не-legacy stream-групп компилируются в Xray (`config.ServiceRoutes`) и
  sing-box (`engine_sing.go`). Устаревшие ключи и `routing_profiles` работают
  через compatibility-привязку `LegacyKind` встроенных групп.
- **Проверено (локально, без сети/DNS).** `go test ./internal/domain/...
  ./internal/kernel/routing ./internal/daemon ...` (см. итоговый прогон ниже);
  тесты: смена цепочки `demo_media` настройками (zapret → vpn/direct → zapret),
  новая группа `custom.example → vpn`, валидация (неизвестный механизм,
  shell-команды, пустой id/цепочка, мусорные matchers, удаление legacy),
  legacy-совместимость (`youtube_via_vpn`, `discord_via`, `telegram_mode`,
  `routing_profiles`). Золотые конфиги Xray (`testdata/domain/expected/xray`)
  обновлены точечно: добавлен `demo.invalid` в соответствующие правила/DNS.
- **Не сделано / PARTIAL.** Нет обновления каталога из доверенного источника
  с проверкой подписи/размера и откатом (каталог живёт только в настройках,
  `version` — версия формата). Цепочки встроенных legacy-групп
  `youtube`/`discord`/`telegram` через каталог не меняются — только старыми
  ключами. Автоматический fallback zapret→vpn не-legacy групп проверен
  юнит-тестами планировщика/подготовки конфигурации, не на живом zapret2.
  **Обновление 21.12.2026:** не-доменные matchers больше не «только
  валидируются» — `config.ServiceRoute` расширен полями точных доменов,
  суффиксов, IP/CIDR, протоколов, портов/диапазонов, процессов и игровых
  портов; `config.XrayServiceRules` и `config.CompileSingServiceRules`
  компилируют их в правила обоих генераторов, `servicecatalog.Matchers.Matches`
  даёт чистый матчинг назначений (IP/CIDR/порт/протокол/процесс/игровой
  порт), `Catalog.Targets` переносит домены/суффиксы/IP/CIDR в профильные
  правила по `service`. Golden-конфиги встроенных/legacy-групп не изменились.
  Доверенный импорт пакета с подписью/откатом добавлен позже — см. срез
  «Доверенный импорт каталога» ниже. Остаётся: порт/протокол-матчеры каталога
  не участвуют в `AdaptiveSession.match` (там только `routing_profiles`).
  Итого статус: PASS для компиляции matchers в оба генератора и доверенного
  импорта/отката, PARTIAL по адаптивному выбору по порту/протоколу.

## Срез «Доверенный импорт каталога» (21.12.2026, п. 5 плана, этап 2)

- **Пакет и проверка.** `internal/domain/servicecatalog/package.go`:
  `Package{format_version, catalog_version, publisher, revision, key_id,
  payload, sha256, signature}` — строгий JSON (`DisallowUnknownFields`),
  канонический payload (компактный JSON с сортировкой ключей), `sha256` и
  ed25519-подпись (hex) по каноническому payload. `VerifyWithOptions`/`Verify`
  проверяют размер (256 КиБ), формат/версию формата, версию каталога
  (ниже текущей — `version_conflict`; равна и то же содержимое — идемпотентно;
  равна с другим содержимым — `version_conflict`; `AllowDowngrade` — явный
  режим), `sha256` (`digest_mismatch`), наличие доверенного ключа
  (`no_trusted_key` при пустом списке, `unknown_key` для чужого `key_id`),
  подпись (`bad_signature`), обычную валидацию каталога (`invalid_catalog`) и
  лимиты групп/matchers (`too_large`). `Sign`/`BuildPackage` — экспортируемые
  хелперы без встроенных ключей; тестовый издатель живёт в `_test.go`.
- **daemon.** `internal/daemon/service_catalog_import.go`: доверенные ключи
  читаются из `<data-dir>/service_catalog_keys.json` (строгий список
  `{key_id, public_key}` hex ed25519; нет файла или пустой список —
  `no_trusted_key`; приватных ключей и URL в коде нет). RPC
  `service_catalog.import` (`action: import|rollback`, `operation_id`
  обязателен): под `operationMu`, идемпотентность через журнал операций
  (`checkPriorOperation`, повтор возвращает сохранённый результат, иной
  отпечаток — `OPERATION_CONFLICT`), опциональный `expected_config_rev`
  (`STALE_REVISION`). `import`: `VerifyWithOptions` + компиляция обоих
  генераторов **до** `Store.Save` — Xray `config.BuildConfig` с
  `ServiceRoutes` групп и sing-box `config.CompileSingServiceRules` (та же
  чистая функция, что вызывает `singConfig`) плюс проверка, что каждый matcher
  группы покрыт правилом (`compile_failed`: например группа только с
  `protocols:["any"]` не даёт правил); затем один `Store.Save` пишет
  `service_catalog`, `service_catalog_meta` и снимок `service_catalog_backup`,
  будит маршрутизацию и аннулирует pending-токены `routing.respond`.
  `rollback` восстанавливает снимок одним `Store.Save` и удаляет его; без
  снимка — `INVALID_PARAMS`. Ручной `settings.patch` каталога сбрасывает
  метаданные пакета/снимок. `settings.get` дополнен `source`
  (`builtin|user|package`), `catalog_version`, `publisher`/`key_id`/
  `package_revision` для пакета. Состав: `registry.json` — 79 методов
  (`contract_test`), `handlerFor`, `registry.go`.
- **CLI.** `bypass-ctl catalog import -data-dir <каталог> -operation-id <id>
  -file pkg.json [-expected-rev <n>]` и `catalog rollback -data-dir <каталог>
  -operation-id <id>` (`cmd/bypass-ctl/catalog_import.go`); прежний
  `catalog -source ...` (catalog.update) не изменён.
- **Тесты.** `servicecatalog/package_test.go`: валидный пакет, подделанный
  payload → `digest_mismatch`, подделанная подпись → `bad_signature`, чужой
  `key_id` → `unknown_key`, пустой список ключей → `no_trusted_key`, больше
  лимита → `too_large`, версия ниже → `version_conflict` (+ `AllowDowngrade`),
  равная версия идемпотентна / с другим содержимым конфликт, неизвестное поле
  → `bad_format`, невалидный каталог внутри подписанного пакета →
  `invalid_catalog`. `daemon/service_catalog_import_test.go`: `settings.patch`
  задаёт пользовательский слой и маршрут, импорт пакета версии 2 с группой
  `partner_stream` меняет решение планировщика (`vpn`) и `BuildConfig`
  (`partner.example` → proxy); повтор `operation_id` идемпотентен (та же
  ревизия/результат, `operations.get=completed`); подделанный payload,
  невалидный каталог, некомпилируемые matchers, чужой ключ и downgrade →
  `VERIFY_FAILED` с кодом, ревизия и каталог не изменились; откат возвращает
  прежний пользовательский слой (маршрут `demo_media=vpn`, `partner_stream`
  исчезает), повторный откат — `INVALID_PARAMS`, повтор завершённого отката
  идемпотентен; после отката повторный импорт снова работает; без файла ключей
  и с пустым списком — `no_trusted_key`, состояние/журнал не тронуты; скан
  production-файлов на `http(s)://` и встроенные ключи чист. `cmd/bypass-ctl/
  catalog_import_test.go`: разбор аргументов import/rollback, файл пакета,
  справка.
- **Честные ограничения.** Полная сборка sing-box конфига (`singConfig` +
  `node.Compile` узла) при импорте не вызывается — проверяется чистая
  компиляция правил `CompileSingServiceRules` и структурное покрытие
  matchers; Xray проверяется через `config.BuildConfig` с тестовым сервером.
  Размер пакета проверяется по сериализованному объекту `package` (после
  разбора IPC), а не по байтам исходного файла (канонический payload и
  `sha256` от форматирования не зависят). Сетевого источника/автообновления
  пакетов нет намеренно: только локальный файл и ключи владельца в
  `<data-dir>/service_catalog_keys.json`.
- **Документы.** `docs/routing-profiles.md` (подраздел «Доверенный импорт
  каталога (пакет, подпись, откат)»), `docs/api.md`,
  `docs/adr/ADR-025-automation-modes.md`.

## Нагрузочные показатели (реальные замеры, сокращённый масштаб)

Команда (полный прогон ~1.5 ч, **не запускался**):

```
go run -tags lab ./tools/lab/bench -out ./load-lab-results.json -md docs/progress/automation-lab-results.md
```

Выполнен быстрый прогон `-scale 0.05 -repeats 3 -warmup 300ms` (4 мин 14 с, exit 0, 63
измерения, JSON в `%TEMP%\opencode\bm-deepseek-journal\load-lab-results.json`; таблицы —
`docs/progress/automation-lab-results.md`). Генератор, эхо-сервер с номерами пакетов и
ограничитель — отдельные процессы; A = без relay, B = relay с фиксированным решением без
аналитики, C = relay + пассивная аналитика. CPU = CPU time / wall × 100% на логическое ядро.

| Сценарий (медиана 3 повторов, scale 0.05) | CPU A / B / C, п.п. | Наблюдение |
| --- | --- | --- |
| idle | 0.260 / 0.000 / 0.000 | 0 проб скорости, 0 записей кеша, 0 ключей |
| browser 20 TCP/с × 16 КиБ | 0.526 / 2.106 / 0.000 | p50 0.620 / 1.549 / 1.575 мс |
| game 120 UDP/с × 256 Б | 0.000 / 1.780 / 0.890 | 30 720 Б/с, RTT p50 0.127 / 0.267 / 0.280 мс |
| video 8-с порции + пауза 2.5 с | 0.000 / 0.000 / 1.035 [0.518…14.49] | пауза не деградация; хвост CPU шумный |
| bulk 100 Мбит/с | 0.519 / 5.183 / 5.704 | 12 495 531 Б/с ≈ 99.96 Мбит/с; p50 0.161 / 0.315 / 0.317 мс |
| massConnect 200 TCP/с | 0.000 / 19.628 / 24.812 | 300 соединений, 0 ошибок, maxActiveFlows ≤ 1, goroutines ≤ 12 |
| throttle 8 МиБ/с → 1024 Б/с | — | скорость echo упала с 8 372 224 до 1024 Б/с во всех ролях; C: 2 события `suspect` в 1 из 3 повторов, `degraded` = 0 (фаза 3 с); альтернативного пути в стенде нет — переключение на B не проверялось |

Оговорки: масштаб 0.05 укорачивает сценарии в 20 раз, квант CPU 15.6 мс на 3-с окне даёт
≈0.52 п.п., поэтому `C−B` для video (1.035) и massConnect (3.111) **выше целей 0.5/2 п.п.**
и не является подтверждением соответствия; цели раздела 11 требуют полного прогона
(120/60/30 с, прогрев 10 с). Сценарий `long` (15 мин, Start/Stop) не запускался.
«Ping A хорош, скорость A→1024 Б/с, новые потоки на B, матч на A» в стенде не
воспроизведён как сквозной: ограничитель и классификатор есть, переключения пула нет.

## Выполненные проверки (21.12.2026, Windows, Go 1.27.4)

- `go test -count=1 -timeout 400s ./...` → PASS (все пакеты; повторён после RPC-среза
  `connections.list`/`quality.nodes`/`quality.history`, лог `final-tests-2.log`).
- `go test -count=1 ./internal/daemon ./cmd/bypass-manager ./cmd/bypass-ctl ./internal/domain/quality ./internal/component/flowproxy ./internal/depguard` → PASS (daemon 32.9 с; новые `TestQualityPassiveCollector`, `TestConnectionsListRPC`, `TestQualityNodesRPC`, `TestQualityHistoryRPC`, `TestQualityRPCRegistry`, `TestConnectionsQualityArgs`, `TestAdaptiveInstallWiresFlows`).
- `go test -count=30 -run TestUDPAssociationLiveEvents ./internal/component/flowproxy` → PASS (38.5 с).
- `go test -tags integration -count=1 -timeout 240s ./tests/integration` → PASS (43.7 с).
- `go vet -tags "integration components" ./...` → PASS.
- `go test -tags lab ./tools/lab/bench` → PASS (7 тестов), `go vet -tags lab ./tools/lab/bench` → PASS.
- `GOOS=windows GOARCH=amd64 go build ./...`, `GOOS=linux GOARCH=amd64`, `GOOS=linux GOARCH=arm64` → PASS.
- `git diff --check` → PASS. `gofmt -l .` на рабочем дереве перечисляет почти все файлы
  репозитория из-за `core.autocrlf=true` (CRLF); новые файлы `automation/quality/nodepool`
  gofmt-чистые, новые файлы daemon/cmd — только CRLF. Массовая переформатировка не делалась.
- Срез деградации (21.12.2026): `go build ./...` → PASS; `go test -count=1 ./internal/daemon ./internal/domain/... ./internal/component/flowproxy ./internal/kernel/nodepool ./cmd/bypass-manager ./internal/depguard` → PASS (daemon 33.5 с); `go vet ./internal/daemon` → PASS; `go test -count=10 -run 'TestQualityDegrade|TestQualityPause|TestQualityBlocked|TestQualityManual|TestQualityVPNOnly|TestQualityRecovery|TestQualityShared|TestQualitySwitchBudget|TestQualityLoop|TestQualityBudgetPassive' ./internal/daemon` → PASS (0.64 с); `go test -count=10 -run TestDecideExistingFlowKeepsUpstream ./internal/component/flowproxy` → PASS (0.70 с); `gofmt -l` новых файлов (`quality_degrade.go`, `quality_degrade_test.go`, `flowproxy/switch_test.go`) → пусто.
- Срез сэмплирования живых потоков (21.12.2026): `go build ./...` → PASS;
  `go test -count=1 ./internal/daemon ./internal/domain/quality ./internal/component/flowproxy ./cmd/bypass-manager ./internal/depguard` → PASS (daemon 33.6 с);
  `go vet ./internal/daemon` → PASS; `go test -count=10 -run TestQualityLiveSampling ./internal/daemon` → PASS (0.27 с);
  `gofmt -l` новых/изменённых `quality_sample.go`, `quality_sample_test.go`, `quality_analytics.go`, `quality_degrade.go` → пусто.
- Срезы `routing.respond` и `quality.test` (21.12.2026, проверки лида после обоих срезов):
  `go build ./...` → OK; `go vet -tags "integration components" ./...` → exit 0;
  `go test -count=1 -timeout 400s ./...` → exit 0 (все пакеты `ok`);
  `go test -tags integration ./tests/integration` → `ok` 43.5 с;
  `go test -count=8 ./internal/component/flowproxy` → `ok` 54 с (один флак
  `TestRelayLiveStatsMonotonic` был в прогоне субагента, при 8 повторах не
  воспроизвёлся); `go test -tags lab ./tools/lab/bench` → `ok`;
  `go build` под `windows/amd64`, `linux/amd64`, `linux/arm64` → OK;
  `git diff --check` → exit 0 (только CRLF-предупреждения).
- Срез доверенного импорта каталога (21.12.2026, проверки субагента):
  `go build ./...` → OK; `go vet -tags "integration components" ./...` → OK;
  `go test -count=1 -timeout 400s ./internal/domain/... ./internal/daemon ./internal/kernel/routing ./internal/depguard ./cmd/bypass-ctl ./cmd/bypass-manager ./tests/integration` → все `ok` (daemon 36.0 с, integration 3.6 с, servicecatalog 0.7 с, depguard 0.4 с);
  `git diff --check` → exit 0; `gofmt -l` новых файлов → пусто.
- Не выполнялись: `go test -race ...` (BLOCKED — нет C-компилятора), полный прогон
  стенда A/B/C (≈1.5 ч) — запускался только быстрый `-scale 0.05` (см. выше),
  `TestExternalComponents` (SKIP), `-bench` серия раздела 14 по пакетам
  reachability/flowproxy (частично покрыта `BenchmarkTrackerTick`/`BenchmarkScore`),
  драйверные/сетевые проверки `wintun-live.yml`, живой внешний HTTPS для
  `quality.test` и полевой прогон из РФ (`FIELD_NOT_RUN`).

## Полевой сценарий из РФ (FIELD_NOT_RUN)

Opt-in, вручную, на машине с российским подключением; не CI. Бланк на каждый прогон
(≥3 повтора, провайдеры обезличенно «провайдер A/B»): дата/время, ОС, провайдер, тип
подключения, целевые домены (сайт, длительная передача, видео, игра, Telegram), режим
(`direct`, `zapret2`, `vpn`, `automatic`), длительность, задержка, устойчивая скорость
(байт/с, участок), путь до/после, причина решения из `reachability.explain`, IP живого
матча до/после (факт отсутствия смены), события `automation.action`/`routing.changed`.
Сценарии: сайт; длительная передача с ограничением 8 МиБ/с→1024 Б/с; видео с паузой
(пауза не деградация); игровой сеанс (UDP, тишина = unknown); отказ модуля Zapret2
(winws2/nfqws2) и возврат к последней рабочей стратегии; потеря VPN; возврат сети; строгое
правило VPN-only; Telegram через TGWS (клиентский MTProto, не универсальный транспорт;
неработающий локальный порт — сообщить; конфигурацию Telegram не менять без согласия).
Не декодировать чужой трафик, не публиковать адреса. Результат каждого пункта: PASS/FAIL
с числами; без российского подключения — `FIELD_NOT_RUN`.

## Срез 21.12.2026 (этап 5): пул узлов и quality.Rank в боевом runtime

**Что реально влияет на production-решения.**

- `internal/daemon/node_router.go` — `nodeRouter` в `AdaptiveSession`: `NodePool`
  создаётся из реального каталога `state.Data["catalog"]`. Фильтры кандидатов:
  `automation.pool.allow` (непустой список ограничивает пул/профиль), `protocols`/`udp`
  (по умолчанию tcp+udp), `engine`, `package_ok`/`package_expires_at`, pin (ручной
  `selection_mode != "auto"` + `active_node` или флаг узла `pinned`), explicit (флаг узла
  или правило профиля с `server`). `automation.pool.max_ready` (1..4) и
  `multi_node=false → 1`.
- Движок один (один `SessionExecutor` на `applied_node`). `AdaptiveSession.Ready()`
  (вызывается после успешного старта и проверки пути) проводит узел через
  `NextStart → MarkReady(gen, transferConfirmed=true)`; отказ старта
  (`confirmSessionExecutor` → ошибка) даёт `MarkDegraded`, а не Ready; прочие кандидаты
  `NextStart` не запускаются (failed с коротким cooldown). Пул закрывается в `Retire`,
  `Server.Stop`, `panic.disable_all`; lease освобождаются.
- `quality.Rank` влияет на выбор НОВЫХ потоков: `AdaptiveSession.Plan/PlanFlow` для
  ветки direct (и возврата proxy→direct, если путь ранее выбран ранжированием)
  сравнивает пути direct/proxy по реальным метрикам `Tracker` (агрегат по path-ключам;
  один класс general и тип пробы passive; свежесть ≤5 мин; ≥5 десятисекундных агрегатов;
  3 последовательные оценки; выигрыш ≥20% и ≥5 пунктов; при равенстве/неуверенности —
  текущий; `passive=false` — ранжирование не меняет маршрут; явное правило профиля
  (`policy_forced`) сильнее ранжирования; `prefer_direct` сохраняет исправный direct; смена за счёт скорости — только
  при `AlternativeSufficient`: ≥25% и минимальный уровень класса). Смена применяется к
  новым CONNECT/ASSOCIATE: `flowproxy.Request.FlowID` → `PlanFlow` → lease на узел пула
  (`Acquire`), освобождение по `EventFlowClose`/окончательному `EventConnectError`
  (`ReleaseFlow`, а также в `ObserveCloseFlow`). Открытые потоки flowproxy не мигрируют
  (upstream закреплён при открытии), старый узел после `Switch` дренирует до Release
  последнего lease + 60 с покоя.
- Выключатели automation: `switch_node=false`, `ask_before_switch=true`,
  `select_path=false`/manual, `select_node=false`, `fallback=false`, `multi_node=false`
  — автопереключение пути/узла не делается, публикуется `routing.action_required`
  (`reason=quality_rank`, `blocked_by`, `old_decision`/`new_decision`, `rank_scope`);
  при успешной смене — `node.changed`. VPN-only (`DirectAllowed=false`) и `block` не
  обходятся. Бюджет ранжирования — отдельный `SwitchBudget`: ≤2 неаварийных
  переключения за 10 мин (`switch_budget_exhausted`).
- Ранжирование узлов пула (`evaluateNodes`) — отдельный маппинг по nodeID (ключи
  Tracker с `NodeID = id` узла; path-ключ `proxy` подтверждённого движкового узла
  приписывается ему; существующий сбор не изменён). При деградации активного узла
  (статус пула degraded/failed или классификатор по его ключам degraded) — удержание
  120 с, выигрыш ≥25% и минимальный уровень класса, бюджет; при переключении старый узел
  становится draining.

**Что НЕ делает и где точка выбора.**

- Автоматический перезапуск движка на другой узел по качеству НЕ выполняется: в бою
  одновременно готов только узел движка, метрик для неактивных узлов `Tracker` не
  собирает (активных проб через каждый узел нет), поэтому `evaluateNodes` консервативно
  оставляет текущий. Реальная точка смены узла — `connection.select` (+ `pending_node`) и
  `connection.restart` (новое поколение движка с новым `applied_node`), как в
  `recovery_loop.go` (там только failover-политика при включённом failover). Рестарт
  гасит текущую `AdaptiveSession`, поэтому нужен отдельный цикл/хук (из quality-цикла
  нельзя — `Retire` ждёт его выхода). `node.changed` при рестарте публикуется с old→new
  по последнему подтверждённому узлу сервера.
- `preserve_flows=false` не закрывает существующие потоки принудительно (API закрытия
  чужих потоков relay нет; lease всегда сохраняются до закрытия потока).
- Отдельной очереди «следующего запуска» у пула нет: `NextStart` вызывается при
  подтверждении узла движка.

**Тесты.** `internal/daemon/node_router_test.go` (in-memory, fake clock, production-путь
daemon): деградация A/B → новый Plan/поток выбирает B, существующий lease остаётся на A;
равенство/мало отсчётов/нет данных → A; pinned/explicit не вытесняются и не отдаются
авто-потокам; max_ready=2 → третий не стартует, один starting, MarkFailed оставляет
active; гейты automation + событие; VPN-only/block; бюджет 2/10 мин и окно; удержание
120 с и дренаж 60 с; node.changed old/new (включая рестарт); Stop/panic/Close и
конкурентные вызовы.

**Проверки.** `go build ./...` OK; `go vet -tags "integration components" ./...` OK;
`go test -count=1 -timeout 400s ./internal/domain/... ./internal/daemon
./internal/kernel/nodepool ./internal/kernel/routing ./internal/depguard
./cmd/bypass-manager ./tests/integration` → все ok; `internal/component/flowproxy` ok;
`git diff --check` → exit 0; полный `go test -count=1 -timeout 400s ./...` → все ok
(daemon 37.1 с). `-race` по-прежнему недоступен (нет C-компилятора).

## Что дальше (в порядке ценности)

1. Оставшаяся часть этапа 5: автоматический перезапуск движка на другой узел по
   `quality.Rank` (отдельный цикл на `connection.select`/`connection.restart`, сбор
   метрик неактивных узлов активными пробами или вторым исполнителем); при желании
   уточнить `OnDemand` по очереди записи, а не только по приросту кумулятива.
2. `node.changed` сделан 21.12.2026 (см. срез этапа 5); довести
   `quality.test`/`routing.respond` до продакшн-контура: подключить детектор лимитной
   сети к `SetQualityTestMetered`, вынести идемпотентность `quality.test` из памяти в
   журнал `operations`, прогнать `extended`/`full` на внешнем HTTPS и связать
   `speed_confirm=on_suspicion` с `quality.test` (сейчас контрольная передача путь не
   подтверждает).
3. Каталог сервисов: доверенное обновление с подписью/размером/откатом,
   снятие legacy-веток youtube/discord/telegram после миграции, перенос
   порт/протокол-матчеров каталога в адаптивное решение (сейчас они в
   правилах движка). Компиляция не-доменных matchers обоими генераторами
   сделана 21.12.2026.
4. TUN Windows/Linux (ADR-021), Zapret2 winws2/nfqws2 и TGWS-проверки на стенде.
5. Полный прогон стенда A/B/C и полевой прогон из РФ.
