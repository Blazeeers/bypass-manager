# ADR-025 — Режимы автоматики, пассивное качество каналов и пул узлов

- **Статус:** Accepted (частично реализовано; `routing.respond`, `quality.test` с
  бюджетом и связка Score/Rank + nodepool с runtime реализованы 21.12.2026 — см.
  «Последствия»)
- **Дата:** 21.12.2026
- **Связанные документы:** `bypass-manager-deepseek-automation-plan.md` (разделы 4–7),
  ADR-024 (локальный relay), `docs/api.md`, `docs/routing-profiles.md`,
  `docs/progress/automation-quality-report.md`

## Контекст

До этой работы автоматика ядра описывалась неявно: адаптивная маршрутизация
(`reachability`) включалась отдельным объектом настроек, самолечение, аудит
маршрутов и выбор пути управлялись разными флагами в разных местах
(`reachability.mode`, `routing_profiles`, `routing_mode`, `tun_enabled`,
`xray_stream_fallback`). Пользователь не мог одним действием перейти между
«только вручную», «только явный профиль» и «полная автоматика», а
переключатели не были перечислены, не имели источника (`desired/effective/
source/reason`) и не применялись к пробам, резервам и выбору узла.

Качество каналов измерялось только активными пробами. Пассивных счётчиков
полезных байтов по потокам не было: `flowproxy.relay.go` отдавал лишь итог
`RX/TX` при закрытии, поэтому нельзя было отличить паузу плеера, отсутствие
спроса и медленный приёмник от деградации скорости.

Пул узлов отсутствовал: узел был один, его смена означала перезапуск движка.

## Решение

### 1. Единый объект `automation` (раздел 4)

- `internal/domain/automation` — чистый доменный пакет: пресеты `manual`,
  `profile`, `automatic`; 23 переключателя (`use_catalog`,
  `unknown_destinations`, `select_path`, `fallback`, `select_node`,
  `switch_node`, `ask_before_switch`, `multi_node`, `select_strategy`,
  `restore_direct`, `heal_modules`, `passive`, `goodput`, `latency`, `loss`,
  `jitter`, `active_checks`, `speed_confirm`, `preserve_flows`,
  `respect_metered`, `warn_unavailable`, `notify_switches`, `force_reconnect`);
  `budget`, `pool`, `capture`, `default_path`.
- `Effective()` / `EffectiveWith(Constraints)` возвращают по каждому
  переключателю `desired`, `effective`, `source` (`preset`, `global`,
  `profile`, `rule`, `capability`, `safety`), `reason`. Сила источников:
  `profile/rule > global > preset`; запрет сильного источника важнее
  включения слабого; ограничения среды (`capability`, `safety`) — всегда
  сильнее пользователя.
- `ApplyPatch` — смена `preset` не стирает `overrides`, пока не передан
  `reset_overrides: true`; конфликт внутри патча → `ErrConflict` (в RPC
  транслируется в `INVALID_PARAMS`), ничего не сохраняется.
- `Migrate` — версионная миграция из старых настроек (идемпотентна):
  `profiles` → `profile`, `all_captured` → `automatic`, `off` + встроенный
  fallback → `automatic` с явным override `unknown_destinations=auto`, `off`
  без fallback → `manual`. Перед миграцией в `settings` кладётся
  `automation_backup` с исходными `reachability`/`routing_profiles`.
- В RPC: ключ `settings.get`/`settings.patch` — `automation`. В
  `settings.get` объект нормализуется и сопровождается представлением
  переключателей; в `reachability.status`, `reachability.explain`,
  `routing.state` добавлены поля `automation*`.
- `AdaptiveSession` применяет эффективные значения: `active_checks=off` —
  планировщик проб не создаётся, `passive=false` — пассивные наблюдения
  игнорируются, `unknown_destinations=default_path` — неизвестное
  назначение получает `default_path`, а не адаптивное решение.

### 2. Пассивное качество (раздел 6)

- `internal/domain/quality` — `Tracker` (кольцо 30×1 с, история 5 мин из
  10-секундных агрегатов, ключ наблюдения — `Key`; двойной проход через
  relay учитывается один раз через `OnBytesOnce`; `null`, а не `0`, при
  отсутствии измерения), `Classifier` (состояния `idle/warming/healthy/
  suspect/degraded/recovering/insufficient_data`, база — медиана ≥6
  пригодных окон за 5 минут, 3 неперекрывающихся окна падения ≥80 % при
  спросе, заморозка базы при подозрении, дедлайн 120 с, восстановление
  после 2 независимых здоровых наблюдений не ближе 10 с, локализация
  `single_target/node_problem/shared_network_problem/healthy`,
  бюджет ≤2 неаварийных переключений за 10 минут, отдельный бюджет
  ротации узла), `Score` (штрафы классов realtime/voice/video/bulk/general,
  шкалы 300 мс RTT, 80 мс jitter, 5 % потерь, 20 % ошибок открытия,
  масштабирование штрафа скорости, сравнение только общего набора метрик и
  свежести до 5 минут, ≥5 отсчётов для устойчивого рейтинга, при равенстве
  сохраняется текущий узел; `Rank` — правило ≥20 % и ≥5 пунктов, три
  последовательные оценки).
- `flowproxy`: успешно записанные полезные байты обоих направлений,
  время последнего прогресса и первого байта, снимок активных потоков,
  решение о маршруте с явным списком разрешённых путей
  (`RouteDecision.Allowed`) — безусловный резерв `direct → proxy`
  отключён для решаемых потоков; пустой разрешённый набор → отказ.

### 3. Пул узлов (раздел 7)

- `internal/kernel/nodepool` — `NodePool` с `Offer/NextStart/MarkReady/
  MarkDegraded/MarkFailed/Acquire/Release/Pin/Unpin/Switch/Drain/Tick/
  Close/Snapshot/ActiveNode`; lease с поколением, состояния
  `cold/starting/ready/degraded/draining/failed`, по умолчанию ≤2 готовых
  узла (не более 4), ≤3 кандидата, один запускаемый кандидат, закреплённый
  узел не вытесняется и не убивается, `draining` завершается после
  последнего lease и 60 с простоя, ошибка кандидата не меняет активный
  узел.

## Последствия

- Доменные пакеты и их тесты — полностью локальны, stdlib-only, покрыты
  unit/fuzz/bench-тестами, depguard зелёный.
- `automation` подключён к `settings.get/patch`, `reachability.status/
  explain`, `routing.state` и к `AdaptiveSession` (гейты решений).
- `quality` и `nodepool` реализованы как самостоятельные компоненты с
  тестами, но **не подключены к боевому циклу пересылки**: `flowproxy`
  пока не передаёт пассивные окна в `quality.Tracker`, а планировщик
  соединений не использует `NodePool` для второго живого выхода. До
  подключения они не влияют на продакшн-трафик. Это ограничение
  зафиксировано в `docs/progress/automation-quality-report.md` как
  оставшаяся работа. (Уточнение: на момент первого среза это было так; позже
  пассивный трекер и классификатор подключены к боевому `AdaptiveSession` —
  см. в отчёте срезы «деградация → новые потоки на резервный путь» и
  «сэмплирование живых потоков»; `nodepool`, `Score/Rank` и планировщик
  второго живого выхода по-прежнему не подключены.)
- `go test -race` на машине недоступен (нет C-компилятора), поэтому
  гонки проверяются только структурно (мьютексы, атомики) и тестами без
  `-race`.

### Реализовано позже (21.12.2026, те же ограничения)

- **`routing.respond` (раздел 8/10 плана).** `internal/daemon/routing_respond.go`:
  `routing.action_required` для мягкого ограничения несёт одноразовый токен
  (`crypto/rand` hex), `policy_revision`, `generation`, `scope`
  (`"протокол://host:port"`), `reason`, `allowed_actions`
  (`allow_once`/`change_profile`/`ignore`), `ttl_ms=120000`; дедупликация события —
  10 минут по сети/назначению/причине. `routing.respond` (`allow_once` атомарно
  гасит токен под `actionMu` и даёт ровно один новый `Plan` `proxy` с
  `reason=action_required_allow_once`, потребление в момент выдачи решения;
  `change_profile` — через общий `applySettingsPatch`; `ignore`; идемпотентность
  `operation_id`). Строгий `block`, VPN-only, `ProxyAllowed=false`, `manual` с
  `select_path=false` одноразовым разрешением не обходятся; смена
  настроек/сети/`wakeRouting` аннулирует токены и разрешения. Отдельного хука
  kill switch нет — проверка по effective-решению и policy-флагам. RPC
  зарегистрирован в `registry.json`, `handlerFor`, `contract_test`; CLI
  `bypass-ctl routing respond`; `docs/api.md` обновлён.
- **`quality.test` и бюджет (раздел 6/10 плана).**
  `internal/domain/quality/budget.go` — скользящий час из 60 минутных корзин,
  `Reserve/Commit/Refund` (резерв `2×limit` на обе стороны), персист в JSON,
  инъецируемые часы; лимиты `passive` 0 / `economy` 2 МиБ / `balanced` 10 МиБ /
  `extended` 50 МиБ. `internal/daemon/quality_test_rpc.go` — RPC
  `quality.test{operation_id, action: start|status|cancel, mode, target?, bytes?}`:
  цели только из ключа настроек `quality_test_targets` (https, строгая валидация;
  loopback — только тестовым адаптером; пустой список → понятная ошибка), без
  редиректов и cookies, dial закреплённым публичным IP, TLS с проверкой
  сертификата; `small` 64 КиБ (предел 256 КиБ)/5 с, `extended` до 2 МиБ/12 с,
  `full` только ручным вызовом с явным `bytes` ≤ 20 МиБ/60 с; лимит соблюдается
  даже без `Range`; отказ при любом служебном/приватном/loopback адресе; тайм-аут
  с данными → `partial=true`, `confidence=low`. Гейты: `active_checks=off` →
  `active_checks_disabled` без загрузок; `metered` → `metered`; нехватка бюджета →
  `budget_exhausted`; после завершения `Commit(прочитанное×2)` и возврат остатка.
  Одна активная задача, `cancel` с ожиданием, идемпотентность `operation_id` в
  памяти сервера. CLI `bypass-ctl quality test`, `registry.json` (78 методов),
  `contract_test`, `docs/api.md`.
- **Оговорки.** Детектор лимитной сети к демону не подключён (шов
  `SetQualityTestMetered(func() bool)` по умолчанию `false`, в `cmd` не
  вызывается); идемпотентность `quality.test` не переживает перезапуск демона;
  полный объём `full` 20 МиБ и внешний HTTPS не гонялись (тесты —
  `httptest.NewTLSServer` + тестовый адаптер); контрольная передача
  `speed_confirm` в принятии решения о деградации по-прежнему не выполняется:
  `quality.test` — отдельная ручная диагностика и маршрут не меняет. Проверено:
  `go build ./...`, `go vet -tags "integration components" ./...`, полный
  `go test -count=1 -timeout 400s ./...`, интеграционные, `flowproxy -count=8`,
  `lab`-тесты стенда, три цели сборки — зелёные; `-race` по-прежнему BLOCKED,
  полный прогон стенда A/B/C на момент записи не запускался (выполнен 22.12.2026 на `ccbb615`;
  `EXIT=0` — штатное завершение, не оценка успеха: ABC — 15 «да»/3 «нет»/2 «н/п» (не PASS), D — 21/21,
  long — 4/4 — см. `docs/progress/section5-bench-full-run.md`), полевой прогон из РФ — `FIELD_NOT_RUN`.
- **Каталог сервисов v1 (раздел 5 плана, срез 21.12.2026; обновлено 21.12.2026 — не-доменные matchers).**
  `internal/domain/servicecatalog`: встроенный каталог (группы `proxy`,
  `youtube`, `discord`, `telegram`, `audit` и демо-группа `demo_media` с
  `demo.invalid`), версия формата, ревизия, строгая валидация matchers
  (`domains/suffixes/ips/cidrs/protocols/ports/processes/game_ports`),
  allow-list механизмов (`direct/proxy/vpn/zapret/tgws/xray`), `ordered_paths`,
  `fallback`, `probe_policy`, `requires`; пользовательский слой — ключ
  `service_catalog` в `settings.get/patch` (новый id добавляет группу,
  существующий переопределяет переданные поля; `remove` — для `demo_media` и
  пользовательских групп). Планировщик (`kernel/routing`) и
  daemon (`routing_planner/routing_modules/routing_state/routing_loop/health/
  routing_input`) берут группы и цепочки по id из эффективного каталога;
  `routing_planner.go`/`routing_modules.go` не содержат ветвлений по именам
  сервисов (остались только ключи данных `youtube_via_vpn`/`discord_via_vpn`,
  `telegram_mode` и комментарий). Выбранные пути не-legacy stream-групп
  компилируются в Xray (`config.ServiceRoutes`) и sing-box (`engine_sing.go`);
  смена цепочки `demo_media` и новая группа через `settings.patch` меняют
  решение планировщика/генератора без пересборки Go. Старые ключи
  (`youtube_via_vpn`, `discord_via`, `telegram_mode`, `routing_profiles`)
  сохранены как compatibility-адаптер (цепочку legacy-групп каталог не
  меняет). **Обновлено 21.12.2026:** не-доменные matchers (`ips`/`cidrs`/
  `protocols`/`ports`/`port_ranges`/`processes`/`game_ports`, плюс точные
  `domains` и `suffixes`) компилируются в оба генератора: Xray
  (`domain`/`ip`/`port`/`network`/`processName`) и sing-box
  (`domain`/`domain_suffix`/`ip_cidr`/`port`/`port_range`/`network`/
  `process_name`) через `config.ServiceRoute`/`config.XrayServiceRules`/
  `config.CompileSingServiceRules`; правила идут в тот же путь группы после
  строгих пользовательских/`block`-правил; валидация отклоняет невалидный
  IP/CIDR, порт/диапазон (`from > to`), неизвестный протокол, пустой/
  подозрительный процесс и лишние поля (`INVALID_PARAMS` без сохранения).
  Чистый матчер `servicecatalog.Matchers.Matches(Destination)` проверяет
  IP/CIDR/порт/протокол/процесс/игровой порт; профиль при ссылке на группу
  через `service` переносит домены/суффиксы/IP/CIDR (`Catalog.Targets`).
  Golden-конфиги встроенных/legacy-групп не изменились. **Обновлено
  21.12.2026 (этап 2 — доверенный импорт):** добавлен формат подписанного
  пакета каталога (`internal/domain/servicecatalog/package.go`):
  `Package{format_version, catalog_version, publisher, revision, key_id,
  payload (слой service_catalog v1), sha256, signature}`, строгий разбор
  (`DisallowUnknownFields`), канонический JSON payload, `sha256`/ed25519-hex;
  `VerifyWithOptions/Verify` с типизированными кодами `too_large` (256 КиБ,
  64 группы, 8192 matchers), `bad_format`, `version_conflict`
  (downgrade/равная версия с другим содержимым; равная с тем же — идемпотентно;
  `AllowDowngrade` — явный режим), `digest_mismatch`, `no_trusted_key` (пустой
  список/нет файла), `unknown_key`, `bad_signature`, `invalid_catalog`; хелперы
  `Sign`/`BuildPackage` без встроенных ключей и URL (тестовый издатель — в
  `_test.go`). RPC `service_catalog.import` (`internal/daemon/
  service_catalog_import.go`, зарегистрирован в `registry.json` — 79 методов,
  `registry.go`, `handlerFor`, `contract_test`): `action: import|rollback`,
  идемпотентность через журнал операций, `expected_config_rev` →
  `STALE_REVISION`; доверенные ключи — `<data-dir>/service_catalog_keys.json`
  (строгий список `{key_id, public_key}` hex ed25519, вне Git; нет файла/ключей
  → `VERIFY_FAILED`/`no_trusted_key` без изменений); до сохранения проверяются
  оба генератора — Xray `config.BuildConfig` и sing-box
  `config.CompileSingServiceRules` (та же функция, что в `singConfig`) +
  структурное покрытие matchers (`compile_failed`), полная сборка `singConfig`
  с `node.Compile` не вызывается; успешное применение атомарно пишет
  `service_catalog`, `service_catalog_meta` и снимок `service_catalog_backup`
  одним `Store.Save`, затем `wakeRouting`/аннулирование токенов `routing.respond`;
  `rollback` возвращает снимок одним `Store.Save` (повторный откат без импорта
  — `INVALID_PARAMS`, повтор operation_id идемпотентен); ручной
  `settings.patch` каталога сбрасывает метаданные пакета и снимок.
  `settings.get` отдаёт `source` (`builtin|user|package`), `catalog_version`,
  `publisher`/`key_id`/`package_revision` для пакета. CLI `bypass-ctl catalog
  import -file pkg.json` / `catalog rollback`; `docs/api.md` и
  `docs/routing-profiles.md` (подраздел «Доверенный импорт каталога»)
  обновлены. Тесты: `servicecatalog/package_test.go` (валидный, подделанный
  payload/подпись, чужой ключ, пустой список, too_large, downgrade/равная
  версия, неизвестное поле, невалидный каталог, формат), `daemon/
  service_catalog_import_test.go` (импорт меняет маршрут планировщика и
  `BuildConfig`, повтор operation_id, невалидные/некомпилируемые пакеты без
  изменения ревизии, откат к прежнему слою, повторный импорт после отката,
  отсутствие ключей, отсутствие URL/ключей в production-коде).
  **Остаётся (PARTIAL):** порт/протокол matchers каталога действуют в правилах
  движка, а не в `AdaptiveSession.match` (для адаптивного выбора нужен явный
  профиль); автоматический fallback zapret→vpn для не-legacy групп
  отражается в решении планировщика и пересобирает конфиг по событию смены
  пути (`reason=catalog`), но проверен тестами через смену цепочки
  настройками, не на живом zapret2; сетевого источника/автообновления пакетов
  нет намеренно (только локальный файл + свой ключ), полная сборка sing-box
  конфига с узлом при импорте не выполняется — проверена чистая компиляция
  правил и структурное покрытие matchers.
- **Этап 5 — связка Score/Rank + nodepool с боевым runtime (21.12.2026).**
  `internal/daemon/node_router.go`: `AdaptiveSession` держит `NodePool` из
  реального каталога (`state.Data["catalog"]`) с фильтрами `automation.pool.allow`,
  protocols/udp, engine, package/срок, pin (`selection_mode != auto` +
  `active_node`) и explicit (правило профиля с `server`/флаг узла);
  `max_ready` из `automation.pool.max_ready`, `multi_node=false → 1`.
  Движок один: `Ready()` (после старта и проверки пути) проводит узел через
  `NextStart → MarkReady(gen, true)`, ошибка старта → degraded; `Retire`,
  `Server.Stop`, `panic.disable_all` закрывают пул (lease освобождаются).
  `quality.Rank` применяется к выбору выхода НОВЫХ потоков в
  `AdaptiveSession.Plan/PlanFlow`: сравнение direct/proxy по реальным метрикам
  `Tracker` (один класс/тип пробы, свежесть ≤5 мин, ≥5 агрегатов, 3 оценки,
  ≥20% и ≥5 пунктов, `AlternativeSufficient` для скорости, при равенстве/
  неуверенности — текущий, `prefer_direct` сохраняет исправный direct,
  pin/explicit — без автозамены). Поток получает lease на узел пула по
  `flowproxy.Request.FlowID` и освобождает его при закрытии/окончательном
  отказе; старый узел после `Switch` дренирует до последнего lease + 60 с.
  Выключатели automation (`switch_node`, `ask_before_switch`, `select_path`,
  `select_node`, `fallback`, `multi_node`) запрещают автосмену и дают
  `routing.action_required` (`reason=quality_rank`, `blocked_by`); успешная
  смена — `node.changed` (old/new/reason/generation/timestamp, scope node|path);
  бюджет — отдельный `SwitchBudget` ≤2/10 мин; VPN-only и block не обходятся.
  Ранжирование узлов пула (`evaluateNodes`, отдельный маппинг ключей Tracker по
  nodeID) выбирает готовый узел при деградации активного (удержание 120 с,
  ≥25% и минимальный уровень класса).
  **Ограничение:** автоматический перезапуск движка на другой узел по качеству
  не выполняется — движок один, для неактивных узлов метрик нет; точка смены
  узла — `connection.select` + `connection.restart` (как в `recovery_loop.go`),
  рестарт гасит текущую `AdaptiveSession` и требует отдельного цикла.
- **Без изменений (не сделано):** автоматический перезапуск движка на другой
  узел по Score/Rank (точка — `connection.select/restart`), отдельный сбор
  метрик неактивных узлов, TUN Windows/Linux, Zapret2 winws2/nfqws2, TGWS,
  расширение `reachability.reset` — не делались.

## Откат

- `automation` — отдельный ключ настроек: удаление ключа `automation`
  возвращает поведение по совместимости (см. `FromLegacy`), а
  `automation_backup` хранит исходные `reachability`/`routing_profiles`.
- Пакеты `internal/domain/automation`, `internal/domain/quality`,
  `internal/kernel/nodepool` автономны: их можно удалить или перестать
  импортировать без изменения остального ядра.
- `flowproxy.Route`/`Fallback` сохранены для старого вызова; откат к
  безусловному резерву — вызов без `Decide`.
