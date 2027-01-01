# Публичный API ядра bypass-manager (v1)

[Пример взаимодействия клиента с демоном](DEVELOPERS.md) · [Настройка маршрутов](routing-profiles.md)

Протокол — JSON-RPC 2.0 поверх локального транспорта
(unix-сокет на Linux, TCP-loopback на Windows), кадры — LF-terminated
JSON. Источник истины — [contracts/ipc/v1/](../contracts/ipc/v1/) (registry.json,
схемы request/response/event/snapshot/error).

## Версионирование

- Версия протокола API — `v1` (`protocol.APIVersion = 1`).
- Версии данных: `DataSchema = 2`, `SnapshotSchema = 1` (независимо версионируются).
- Согласование: клиент передаёт `api_versions` (список поддерживаемых); демон
  выбирает максимальную общую в диапазоне `[1..supportedAPI]`. Нет общей —
  отказ `API_INCOMPATIBLE` (объяснимый, see G02).
- Политика: мажорная версия протокола меняется только с ADR и миграцией;
  минорные изменения — аддитивные (новые методы/поля без слома старых клиентов).

## Транспорты и лимиты

| Лимит | Значение | Источник |
|---|---|---|
| Макс. сообщение | 1 МиБ | `protocol.MaxMessageBytes` |
| Макс. вложенность JSON | 32 | `protocol.MaxDepth` |
| Незавершённых запросов на соединение | 16 | `protocol.MaxPendingRequests` |
| Очередь событий на подписчика | 256 | `protocol.MaxEventQueue` |
| Соединений на профиль | 8 | `protocol.MaxConnections` |
| Буфер событий профиля | 1024 | `protocol.MaxEventBuffer` |

Каналы: `commands` (запросы), `events` (подписка). Превышение лимита сообщения
или очереди событий — разрыв соединения / `RESYNC_REQUIRED` (переподписка с
`after_seq`).

## Доступность в Go

Демон встраивает схемы 44 методов из `contracts/ipc/v1/registry.json`. Установка и возврат комплекта требуют свободной блокировки профиля. Остановите основной демон и используйте отдельный updater. При занятом профиле операция вернёт `BUSY`. [Формат пакета и команды](INSTALL.md).

- core.health содержит platform {available, resources:[{resource, enabled, owner?, error?}], reason?}: в Linux-сборке через DI из cmd подключён реальный ExecBackend/linux.Adapter (чтение system_proxy, autostart, tun, service), в сборках без продакшн-адаптера platform.available=false с причиной (DS3-02).
- core.hello открывает канал. core.health разделяет виды готовности (DS4-01): readiness.api (демон отвечает), readiness.storage, readiness.worker и readiness.diagnostics_worker (надзор worker в состоянии running), readiness.config (профиль настроен: mode, активный профиль из списка, непустой каталог и выбранный узел) и readiness.session (сеанс подтверждён живым worker). status=ok означает готовность диагностики и не требует настроенного профиля; top-level session {state, generation, observation, reason?} и config_missing показывают состояние сеанса и чего не хватает.
- При включённом engine запуск требует успешного `HEAD /probe` через локальный исполнитель. Предел ожидания 2 секунды, нужен HTTP 2xx. Затем запрос повторяется каждые 5 секунд. В `core.health` поле `executor.path` принимает `unknown`, `verified`, `suspect` или `unavailable`. Оценка пути — единая (`internal/component/pathquality`: две контрольные цели, перепроверка и критерий данных): `suspect` — одна цель недоступна или критерий данных не подтверждён (общий отказ не доказан), `unavailable` — отказ подтверждён перепроверкой (обе цели молчат) либо одиночная цель недоступна; наблюдатель только измеряет, автолечение выключено (рестарты не инициируются). Состояние пути отражается отдельно от сеанса и процесса. Используйте `readiness.http_path` для индикации проверенного HTTP-пути. При потере пути (`unavailable`) `session.state` в health переходит в `degraded`, после восстановления возвращается в `running`. Процесс может оставаться живым. Сохранённое состояние сеанса и `health.status` не доказывают прохождение трафика.
- Свежесть пути (M01): `executor.path_measured_at` — время последнего измерения пути (RFC3339, UTC; пусто, если измерений не было), `executor.path_stale` — устарело ли измерение (срок актуальности 15 с — три интервала наблюдателя). Устаревшее измерение не подтверждает путь: `executor.path` показывается как `unknown` до нового результата (сон, смена сети/профиля/процесса), подтверждённый `unavailable` остаётся отказом. Читатель проверяет свежесть независимо от живости наблюдателя; поздние результаты отменённых попыток не публикуются (контекст поколения наблюдателя отменяется при Stop). Одиночный режим (цель без второй привязки) опрашивает критерий данных так же, как парный: успешный HEAD при остановленном ожидаемом потоке не даёт `verified`.
- Схема узла (`nodes.json`, операторская локальная конфигурация): `probe` — основная контрольная цель (HEAD); `probe2` — опциональная вторая **независимая** цель (отдельный хост) для различения отказа цели и общего отказа пути (INC-0001-A): две цели → `suspect` при отказе одной, `unavailable` при молчании обеих; без `probe2` — TUN-путь (при `tun`) или одиночный режим. `data_probe` — опциональная потоковая проба данных (GET с чтением ожидаемых данных): детерминированный спрос для критерия данных (INC-0001-B) — данные текут → `verified`, обрыв/пустой поток при подтверждённом спросе → `suspect` (критерий данных не подтверждён); без `data_probe` поток не ожидается (простой допустим). Поля опциональны — старые `nodes.json` валидны без изменений.
- state.get возвращает revision, data, instance_id и event_seq. Курсор считывается перед снимком. При совпадении чтения и изменения возможна повторная доставка события.
- Хранилище секретов (F02): значения чувствительных ключей (api_key, учётные данные узлов xray_links, подписки subscription_url/subscription/xray_subscription и ключи с чувствительным именем) живут в защищённом каталоге профиля `<профиль>/secrets` (FileSecretsStore: каталог 0700, файл 0600 на Linux, отказ симлинкам/reparse points, межпроцессная блокировка чтения-изменения-записи под постоянным объектом, атомарная замена с сохранением прежней версии при сбое). В общем состоянии видна только ссылка `sensitive_refs` (список ID без значений); открытое поле старого формата после миграции не читается. settings.patch с чувствительным ключом пишет значение в хранилище; settings.get маскирует значение (наличие ключа видно по ссылке); transfer.import кладёт чувствительные ключи файла в хранилище. Миграция повторяема (при старте демона), снимок отката — защищённый, ограниченный срок (7 суток). Ограничение прав не является шифрованием.
- events.subscribe требует отдельного канала events, instance_id и after_seq. Для первой подписки используйте instance_id и event_seq из снимка. Для продолжения сохраните идентификатор и номер последнего обработанного события. При RESYNC_REQUIRED прочитайте снимок заново. SDK поддерживает ResumeEvents.
- Поток статистики (M12): только при отдельной подписке `events.subscribe` с `stats=true` демон публикует `stats.updated {source, scope, generation, seq, time_ms, duration_ms, rx_bytes, tx_bytes, rate_bps, delta_rx, delta_tx, valid}` — изменение показаний без опроса core.health. Источник — щит (счётчики интерфейса TUN, scope=interface; общий счётчик интерфейса не выдаётся за трафик приложения). Сборщик один на источник: запускается после первой подписки, останавливается после последней; без источника опроса нет. История — кольцевой буфер 60 интервалов; первая точка, смена поколения, уменьшение счётчика, неверное время и разрыв более 30 с дают неизвестную дельту (valid=false), настоящий нулевой трафик остаётся нулём. Базовый формат core.health сохранён для старых клиентов.
- jobs.list принимает state и limit (по умолчанию 50, диапазон 1–500). jobs.get принимает job_id. Создание заданий — через checks.run (очередь та же).
- checks.run принимает operation_id (обязательно) и targets (список URL http/https). Задание принимается в очередь, исполнитель — worker-процесс с типизированной диагностикой (probe с лимитом 5 s на цель). Повтор с тем же operation_id и тем же отпечатком параметров возвращает тот же job_id; иной отпечаток — OPERATION_CONFLICT; намерение без итога — OUTCOME_UNKNOWN; переполнение очереди — BUSY.
- settings.get принимает keys (список строк, необязательно); чувствительные ключи маскируются. settings.patch принимает operation_id, patch (объект) и expected_config_rev (целое); несовпадение ревизии — STALE_REVISION; повтор с тем же operation_id и отпечатком возвращает сохранённый результат; иной отпечаток — OPERATION_CONFLICT.
- Автоматика (`automation`): `settings.patch` принимает `automation` объектом (version=1, preset manual/profile/automatic, default_path direct/proxy/block, overrides, budget passive/economy/balanced/extended, pool {allow, max_ready 1..4}, capture existing/system_proxy/tun, custom, reset_overrides); неизвестные ключи/типы/версия, конфликт overrides с preset и противоречие legacy `reachability.mode`/`xray_stream_fallback` (ResolveLegacy) — INVALID_PARAMS с текстом ошибки без сохранения. Поля патча применяются `ApplyPatch` к текущему объекту (сохранённому или производному от legacy), пропущенные сохраняются; `reset_overrides=true` очищает overrides и не сочетается с overrides в том же патче. Первый patch на legacy-состоянии без `automation` записывает мигрированный объект и копию старых `reachability`/`routing_profiles` в `automation_backup` тем же Save (повторная миграция не выполняется). Смена automation сама по себе не меняет `routingSettingsKey` и не вызывает reconfigure, кроме policy-dependent compilation switches `select_path` и `fallback`: при активной политике профиля/правила их изменение может изменить скомпилированные маршруты и отпечаток `routingSettingsKey`, что вызывает reconfigure.
- `settings.get`: в `settings` отдаётся сохранённый или производный от legacy automation (без записи на диск; пустое состояние без legacy ключ не добавляет); верхнеуровневое `automation` = {preset, custom, switches {имя: {desired, effective, source, reason}}, budget_bytes, pool, capture, compatibility {legacy_preset, migrated}}.
- Каталог сервисов (`service_catalog`, v1): `settings.patch` принимает объект `{version:1, groups:[...], remove:[...]}`; группа `{id, name?, keywords?, class?, matchers{domains,suffixes,ips,cidrs,protocols,ports,processes,game_ports}, mechanisms?, ordered_paths, fallback?, probe_policy{paths}, requires?}`. Существующий `id` переопределяет переданные поля встроенной/пользовательской группы, новый — добавляет группу (`class` по умолчанию `stream`); удалять можно `demo_media` и пользовательские группы. Механизмы — только `direct|proxy|vpn|zapret|tgws|xray`; неизвестный механизм/класс/протокол, пустой id, `ordered_paths` или matchers, `fallback` вне цепочки, shell-подобные строки, wildcard/схемы в доменах, пути в процессах, неизвестные поля JSON, неверная версия, дубликаты id, попытка удалить/переопределить цепочку legacy-группы (`youtube`/`discord`/`telegram`) — `INVALID_PARAMS` без сохранения. `settings.get` для `service_catalog` (сохранённого или запрошенного в `keys`) отдаёт нормализованный эффективный каталог: `{version, revision, groups, source, catalog_version}` (`source` — `builtin|user|package`; для применённого пакета также `publisher`, `key_id`, `package_revision`). Примеры — `docs/routing-profiles.md`, раздел «Каталог сервисов (v1)».
- Доверенный импорт каталога (`service_catalog.import`, api v1, семейство routing, capability routing, op_type mutate, канал commands): params `{operation_id (обязателен), action?: "import"|"rollback" (по умолчанию import), package?: объект пакета, expected_config_rev?: int}`. `import` проверяет пакет (размер ≤ 256 КиБ, строгий JSON без лишних полей, `format_version=1`, `catalog_version` > текущей или == с тем же содержимым → идемпотентно, ниже → `version_conflict`; `sha256` канонического payload; ed25519-подпись доверенным ключом из `<data-dir>/service_catalog_keys.json`; обычная валидация каталога), затем **до сохранения** компилирует matchers обоими генераторами: Xray `config.BuildConfig` и sing-box `config.CompileSingServiceRules` (структурное покрытие domain/domain_suffix/ip_cidr/port/port_range/network/process_name; полная сборка `singConfig` с узлом не выполняется). Успех атомарно (`Store.Save`) пишет `service_catalog`, `service_catalog_meta` (`format_version, catalog_version, publisher, revision, key_id, digest, source:"package"`) и снимок прежнего состояния `service_catalog_backup`; ответ `{operation_id, action:"import", config_rev, catalog_version, revision, source:"package", publisher, key_id}`. Отказы проверки — `VERIFY_FAILED` с `error.data.reason_code`: `too_large|bad_format|version_conflict|digest_mismatch|no_trusted_key|unknown_key|bad_signature|invalid_catalog|compile_failed`; при любом отказе состояние/ревизия не меняются, в журнал операций импорт не попадает. `rollback` возвращает снимок одним `Store.Save` (ключи `service_catalog`/`service_catalog_meta` из `service_catalog_backup`, сам снимок удаляется) и отвечает `{operation_id, action:"rollback", config_rev, catalog_version, revision, source}`; нет снимка — `INVALID_PARAMS`. Оба действия идемпотентны по `operation_id` через журнал операций (иной отпечаток — `OPERATION_CONFLICT`), `expected_config_rev` → `STALE_REVISION`, после успеха — `wakeRouting` и аннулирование pending-токенов `routing.respond`. Ключи не зашиты: `<data-dir>/service_catalog_keys.json` = `{"keys":[{"key_id":"...","public_key":"<64 hex ed25519>"}]}` (строгий разбор; нет файла/ключей → `no_trusted_key`). CLI: `bypass-ctl catalog import -data-dir <каталог> -operation-id <id> -file pkg.json [-expected-rev <n>]`, `bypass-ctl catalog rollback -data-dir <каталог> -operation-id <id>`. Формат пакета, канонический payload, пример и ограничения — `docs/routing-profiles.md`, подраздел «Доверенный импорт каталога (пакет, подпись, откат)».
- `reachability.status` дополнительно отдаёт `automation` {preset, custom, effective {переключатель: значение}}, `budget_bytes` и `effective_policy` активного профиля; `routing.state` содержит `profile_policy`, а `routing.state.automation` дополнен `preset`, `custom`, `effective`, `budget_bytes` (прежние поля сохранены); `reachability.explain` — `automation_preset`, `decision_source` (policy/automation/passive/profile_policy) и для политики профиля `effective_policy` {source, strategies, skipped, primary, allowed, reason, state}. `routing_profiles.<id>.policy` и исключение `rules[].policy` (только для `auto`/`tgws`) — необязательная типизированная политика с упорядоченными шагами `direct`/`zapret`/`vpn`/`node:<id>`/`tgws`, `failure_threshold` 1..8, `cooldown_seconds` 5..600, `return`, `recovery_successes` 1..8, `exhaustion` block/last; неизвестные ключи, дубли шагов и неверные значения отклоняются для всех профилей, включая неактивные; отсутствие `policy` сохраняет прежнее поведение. Политика не расширяет захват и не ослабляет явные `direct`/`vpn`/`block`/`zapret`, ручной режим, запрет прямого пути/проб при VPN-only и гейты автоматики; `direct` и `zapret` — один транспорт. Подробности и примеры — [docs/routing-profiles.md](routing-profiles.md). Адаптивная сессия соблюдает effective-гейты: `active_checks=off` не создаёт планировщик проб; `passive=false` — пассивные наблюдения не меняют маршрут (forced, иначе default_path); неизвестное назначение при `unknown_destinations=default_path` получает default_path, при `auto` — adaptive-решение.
- Пул узлов (`pool` в `reachability.status` и `routing.state`; этап 5): `{enabled, active_node, ready, draining, starting, degraded, failed, cold, max_ready, generation, closed, path, pinned_node, nodes:[{id, status, generation, leases, pinned, score, has_score}]}` — `status` узла `cold|starting|ready|degraded|draining|failed`, `active_node` — подтверждённый узлом движка (пусто после Stop/паники), `ready`/`draining` — счётчики. Кандидаты строятся из `state.catalog.nodes` (опциональные поля `protocols`/`protocol` (по умолчанию tcp), `udp`, `engine`, `package_ok`, `package_expires_at`, `pinned`, `explicit`); `automation.pool.allow` ограничивает пул, `max_ready` — число готовых (многоузловой режим `multi_node=false` → 1), ручной выбор (`selection_mode != auto` + `active_node`) — pin, правило профиля с `server` — explicit. `MarkReady` подтверждается только после реального старта/проверки пути движка; сбой старта → degraded; `NextStart` выдаёт не более одного запускаемого кандидата; lease потока (`flowproxy` FlowID) освобождается при закрытии потока/окончательном отказе; после смены узла старый дренирует до Release последнего lease + 60 с. Выбор выхода НОВЫХ потоков (direct/proxy) и узла пула использует `quality.Rank` (сравнимые метрики Tracker, свежесть ≤5 мин, ≥5 агрегатов, 3 последовательные оценки, выигрыш ≥20% и ≥5 пунктов; при равенстве/неуверенности — текущий; при деградации — удержание 120 с, ≥25% и минимальный уровень класса; бюджет ≤2 неаварийных переключений/10 мин). Выключатели automation (`switch_node=false`, `ask_before_switch=true`, `select_path=false`/manual, `select_node=false`, `fallback=false`, `multi_node=false`) запрещают автопереключение — публикуется `routing.action_required` с `reason="quality_rank"`, `blocked_by` (`switch_node_off|ask_before_switch|select_path_off|select_node_off|fallback_off|multi_node_off|switch_budget_exhausted`), `rank_scope` (`path|node`), `old_decision`, `new_decision`, `rank_reason`; VPN-only и `block` не обходятся. При фактической смене узла/выхода шина публикует `node.changed {type:"node.changed", scope:"node"|"path", old, new, reason (engine_ready | rank:<причина Rank>), generation (поколение пула), epoch (поколение адаптивной сессии), timestamp (RFC3339Nano), timestamp_ms}` — old пусто при первом подтверждении узла; смена узла новым поколением движка (`connection.restart`) даёт old→new по последнему подтверждённому узлу. Автоматический перезапуск движка на другой узел по качеству не выполняется (точка смены — `connection.select` + `connection.restart`; в бою одновременно готов только узел движка).
- Пассивная аналитика (`connections.list`, `quality.nodes`, `quality.history`; api v1, семейство routing, capability routing, op_type read, канал commands). `connections.list` принимает необязательные `cursor` (строка) и `limit` (1..500, по умолчанию 100) и возвращает `{connections:[{flow_id, target, port, protocol, upstream, rx_bytes, tx_bytes, rx_rate, tx_rate, pinned:false, age_ms, udp_rx, udp_tx, first_reply}], next_cursor}` — только активные потоки relay; `target` маскируется (суффикс домена или частичный хост), payload, URL и пути программ не отдаются; без активной адаптивной сессии — пустой список без ошибки. `quality.nodes {}` → `{nodes:[{node, host, port, protocol, rx_bps, tx_bps, coverage, last_seen_ms, source:"passive"}], collected_at_ms, generated_at, units}`: goodput за 30-секундное окно в байт/с (`bytes/s`), `coverage` — доля покрытых секунд окна 0..1, `null` при отсутствии данных; `host` маскируется. `quality.history {node?, limit?}` (limit 1..500, по умолчанию 100) → `{samples:[...], units}` из 10-секундных агрегатов трекера за 5 минут, newest first: `rx_bps`/`tx_bps` — байт/с, `window_start_ms`/`window_end_ms` — unix ms. Байты — полезные байты после успешной записи без заголовков SOCKS (не расшифрованное содержимое); источник только пассивные наблюдения relay (`source:"passive"`), имя процесса недоступно и не запрашивается.

- Диагностическая загрузка `quality.test` (api v1, семейство routing, capability routing, op_type mutate, канал commands): params `{operation_id (обязателен), action: "start"|"status"|"cancel", mode?: "small"|"extended"|"full", target?: string, bytes?: int, expected_rev?}`. Ответ/status: `{state: "idle"|"running"|"done"|"failed"|"cancelled", operation_id, mode, target (маскированный хост), bytes_limit, bytes_read, bytes_charged, ttfb_ms, steady_bps, partial, confidence: "high"|"medium"|"low"|"", error?, started_at_ms, finished_at_ms, budget_used_bytes, budget_limit_bytes}`.
  - **Только доверенные цели.** Список HTTPS URL с известным объектом задаётся настройкой `quality_test_targets` (settings.patch, до 8 записей): только `https`, без userinfo/query/fragment, путь обязателен, без IP-литералов служебных диапазонов и локальных имён. `target` в RPC — только точное значение из этого списка (не задан — первый ресурс); пустой список → «не настроены тестовые ресурсы», чужой URL → `INVALID_PARAMS`. Служебные адреса (private/loopback/CGNAT/link-local/multicast и смешанный ответ DNS) отклоняются; dial идёт закреплённым IP без повторного резолва, TLS с проверкой сертификата, редиректы не следуются (ошибка `redirect_not_allowed`), cookies не отправляются.
  - **Лимиты.** `small` — 64 КиБ по умолчанию (жёсткий предел 256 КиБ, тайм-аут 5 с), `extended` — до 2 МиБ (12 с), `full` — только вручную: `mode="full"` с явным `bytes` ≤ 20 МиБ (60 с). Тело читается не больше лимита даже если сервер проигнорировал `Range`; ответ 200..299, статусы 447/451/407 — не измерение (ошибка); несовпадение `Content-Length` при завершённом чтении — ошибка. Тайм-аут с уже поступившими байтами даёт `partial=true`, `confidence="low"`.
  - **Бюджет за скользящий час** (60 минутных корзин, сохраняется в профиле): `passive` — 0, `economy` — 2 МиБ, `balanced` — 10 МиБ, `extended` — 50 МиБ (`automation.budget`). Перед стартом резервируется верхняя оценка `2×limit` (обе стороны A/B); при нехватке — отказ `budget_exhausted`; после завершения в бюджет списывается `bytes_read×2` (`bytes_charged`), излишек резерва возвращается. Effective `active_checks=off` → отказ `active_checks_disabled` без загрузки; `respect_metered` при лимитной сети → отказ `metered`.
  - **Отдельная задача.** Одна активная проверка; `status` возвращает снимок по `operation_id` (неизвестный — `state:"idle"`), `cancel` отменяет контекст и возвращает итог (`cancelled`). Повтор `start` с тем же `operation_id` идемпотентен, с другими параметрами — `OPERATION_CONFLICT`; второй `start` при выполняющейся задаче — `BUSY`. `expected_rev` сверяется с ревизией настроек (`STALE_REVISION`).
- Подтверждение предупреждения (`routing.respond`, api v1, семейство routing, capability routing, op_type mutate, канал commands). `routing.action_required` при деградации direct, когда автосмена ограничена мягко (ask_before_switch, switch_node=false, исчерпан бюджет, shared_network), содержит `scope`, `reason`, `allowed_actions` (минимум `["allow_once","change_profile","ignore"]`), `ttl_ms=120000`, а для мягкого ограничения (политика разрешает direct и proxy, `select_path=true`) ещё одноразовый `token` (crypto/rand hex), `policy_revision`, `generation`, `expires_at_ms`. Дедупликация `routing.action_required` — 10 минут по сети/назначению/причине; повтор не плодит токены, истёкшие вычищаются. `routing.respond {operation_id, token?, action: "allow_once"|"change_profile"|"ignore", patch?, expected_config_rev?}` идемпотентен по `operation_id` (иной отпечаток — `OPERATION_CONFLICT`). `allow_once` проверяет токен (существует, `now <= expires_at`, не погашен/не отменён, действие в `allowed_actions`, совпадают `policy_revision`, сеть и `generation`) и атомарно погашает его: следующее ОДНОЕ новое решение `Plan` для указанного назначения (TCP connect или UDP ASSOCIATE) возвращает `primary=proxy`, `allowed=["proxy"]`, `reason="action_required_allow_once"` (потребляется в момент выдачи решения; если соединение не состоялось — считается использованным; открытые потоки не трогаются), ответ `{operation_id, action:"allow_once", status:"accepted", scope, expires_at_ms}`. Строгий `block`, VPN-only, `ProxyAllowed=false`, manual/`select_path=false` отклоняются `INVALID_PARAMS` с понятным текстом. `change_profile` применяет `patch` через ту же логику `settings.patch` (валидация, `expected_config_rev` → `STALE_REVISION`, журнал, `wakeRouting`), аннулирует все pending-токены и одноразовые разрешения, ответ `{operation_id, action:"change_profile", status:"applied", scope, expires_at_ms, config_rev}`. `ignore` помечает токен отклонённым (`status:"ignored"`), далее действует обычная дедупликация 10 минут. Смена профиля/политики/сети/поколения аннулирует токены и разрешения (хук в `wakeRouting`/смене сети и ленивая проверка по ревизии). CLI: `bypass-ctl routing respond -data-dir <каталог> -operation-id <id> -action allow_once|change_profile|ignore [-token <токен>] [-patch-file <путь> -expected-rev <n>]`.
- profiles.list возвращает профили и ревизию настроек. profiles.apply принимает operation_id, profile_id и expected_config_rev; неизвестный профиль — INVALID_PARAMS, устаревшая ревизия — STALE_REVISION. DS2-02: кандидат проверяется до сохранения — допустимый mode (blocked|all), непустой каталог, существование выбранного active_node в каталоге; отказ INVALID_PARAMS с data.detail.issues не меняет ревизию и active_profile. При активном подтверждённом сеансе выбор откладывается: ответ содержит deferred=true, applied_profile (прежний), pending_profile; state.get показывает active_profile/effective_profile/pending_profile. Отложенный профиль применяется при следующем старте или перезапуске сеанса (новое поколение); при остановленном сеансе выбор применяется сразу (deferred=false, applied_profile=profile_id).
- connection.nodes возвращает узлы каталога, catalog_rev и config_rev. connection.select принимает operation_id, node_id, expected_config_rev и catalog_rev и проверяет все три условия одновременно; неизвестный узел — INVALID_REQUEST, устаревшая ревизия — STALE_REVISION; повтор с тем же ключом идемпотентен. DS2-03: active_node — выбор клиента, applied_node — узел, применённый текущим поколением сеанса, pending_node — отложенный выбор при активном сеансе (deferred=true в ответе и pending_node в state.get). Перезапуск/старт нового поколения применяет pending_node (applied_node=pending_node, pending_node очищается); если отложенный узел исчез из каталога, он не применяется и active_node откатывается к applied_node. Переименование узла с тем же id — не переключение.
- Импорт ссылок VPN в приватный набор узлов (`connection.import.preview`/`connection.import.commit`, api v1). Приватный набор — `nodes.json` в каталоге компонентов (`-components`, по умолчанию `<dataDir>/core-components`); каталог для UI — `state.catalog`. `preview {input}` (read, capability connection.read) разбирает текст со ссылками (лимит 512 КиБ) против текущего набора без записи на диск и в состояние: `{entries:[{id,name,protocol,action,message?}], added, unchanged, conflict, invalid, warnings, config_rev, catalog_rev, digest}`; `digest` — hex sha256 входа; message у conflict/invalid — понятный текст без учётных данных, предупреждения маскированы. `commit {operation_id, expected_config_rev, input, digest}` (long, capability catalog) требует `digest` предпросмотра (иначе INVALID_PARAMS «вход изменился после предпросмотра»); повторный разбор и запись выполняются фоновым заданием очереди jobs (категория catalog, тайм-аут 10 s): при конфликте/валидации задание падает («конфликт N, невалидных M — импорт не выполнен, каталог не изменён»), при пустом приросте — успех без записи; иначе `nodes.json` заменяется атомарно (каждый узел проверяется `component.Load`, старый набор восстанавливается при сбое), каталог — одной ревизией Store.Update под ожидаемой ревизией (устаревшая — STALE_REVISION); active/pending/applied-узлы не трогаются. Ответ постановки: `{operation_id, job_id, state:queued}`; итог — jobs.get (`operation_id, added, unchanged, entries, config_rev, catalog_rev, nodes`); повтор operation_id идемпотентен. Исходные ссылки в ответ, ошибки и журнал не попадают (только digest).
- connection.start/stop/restart принимают operation_id и expected_config_rev. Состояния сеанса: stopped, starting, running, stopping, degraded, recovery; generation растёт только при входе в starting, observation фиксирует источник факта (supervisor_worker, pending, worker_unavailable, client_stop, panic, startup_reconcile, state). connection.start на пустом или неполном профиле отказывает BUSY с data.detail.missing (mode, active_profile, catalog, active_node) до записи состояния и не создаёт ложный сеанс; исполнитель не готов — BUSY, устаревшая ревизия — STALE_REVISION; при сохранённом panic_disabled start/restart отказывает BUSY с reason_code=PANIC_DISABLED до записи состояния/журнала; connection.start/restart в переходном состоянии starting/stopping отклоняются BUSY с data.status до записи журнала/состояния и без побочных эффектов (повтор того же operation_id снова BUSY); повтор не порождает второй сеанс (already). starting подтверждается наблюдённым Ready worker и, при подключённом engine, проверкой пути исполнителя нового поколения (тайм-аут 5 s, отмена остановкой сервера), иначе сеанс переходит в degraded. Отказ запуска/перезапуска worker различается стабильными кодами в error.data.reason_code: WORKER_RESTART_FAILED (отказ запуска/перезапуска надзором), WORKER_READY_TIMEOUT (ожидание Ready истекло), WORKER_EXIT_BEFORE_READY (worker вышел до готовности), WORKER_START_CANCELLED (отмена остановкой демона), EXECUTOR_START_FAILED (исполнитель не подтвердил запуск), EXECUTOR_STOP_FAILED (исполнитель не подтвердил остановку); ответ — BUSY (для отказа исполнителя при остановке — OUTCOME_UNKNOWN) с безопасными error.data.reason и operation_id, сеанс переходит в degraded, а итог failed с reason_code/reason сохраняется в журнале. Повтор того же operation_id возвращает BUSY с тем же reason_code без повторного запуска worker. Если сохранить состояние или итог отказа не удалось — OUTCOME_UNKNOWN с исходными reason_code/reason и полем state_error (сбой записи состояния) или journal_error (сбой записи журнала, status=pending): обе причины видны в ответе, на диске остаётся pending-намерение, повтор с тем же ID возвращает OUTCOME_UNKNOWN. Сырой текст системной ошибки в ответ и журнал не попадает. Операции start/restart отменяются остановкой демона, panic.disable_all и connection.stop: ожидание worker/исполнителя прерывается, отмена возвращает BUSY с reason_code=WORKER_START_CANCELLED в ответе и журнале, успевший стартовать исполнитель гасится; panic.disable_all имеет приоритет над ожиданием старта и не ждёт его завершения. Остановка идёт через stopping → stopped. connection.stop во время stopping возвращает OUTCOME_UNKNOWN с data.status=stopping и не пишет в журнал (дождитесь stopped); после stopped повтор возвращает stopped/already (completed). Повторный запуск демона сохраняет recovery до явной команды. При старте демона сохранённый running сбрасывается в stopped, а незавершённый переход starting/stopping — в recovery (observation=startup_reconcile). health показывает сохранённый running без живого worker как degraded. panic.disable_all принимает operation_id; доступна в любом состоянии сеанса и при подготовленном обновлении; останавливает только собственные объекты ядра (надзор worker — без автоперезапуска, активные задания очереди, сеанс), не меняет чужие поля состояния; ответ содержит completed/skipped/uncertain/failed; при неопределённом итоге worker возвращается OUTCOME_UNKNOWN без подмены состояния, повтор с новым operation_id обрабатывает остаток; повтор того же ID безопасен (журнал). Сохранённый panic_disabled переживает перезапуск демона: worker не запускается, health/readiness.worker=false, connection.start/restart отвечают BUSY (reason_code=PANIC_DISABLED). panic.resume принимает operation_id; снимает panic_disabled, возобновляет halt-нутый надзор и ждёт готовности worker (sessionConfirmTimeout); при уже активном надзоре без флага возвращает already=true без перезапуска и лишней записи состояния; повтор того же operation_id возвращает сохранённый результат из журнала; без operation_id — INVALID_PARAMS.
- updater.hello согласует версии (как core.hello); updater.status — журнал установок и состояние расписания; updater.check объединяет параллельные проверки, отказ источника — перенос без фиксации времени; updater.policy.get/set — режим manual/auto, интервал, проверка только при активной сессии.
- updater.install/rollback работают с подписанным локальным комплектом. `updater.rollback {operation_id, kit_dir, transaction_id?}`: если `transaction_id` задан, откат привязан к конкретной последней committed-установке с этим ID; чужая/несуществующая/не последняя установка → `OPERATION_CONFLICT` без изменения комплекта, в результате возвращается `transaction_id`. Без `transaction_id` откатывается последняя committed-установка (обратная совместимость).
- core.prepare_update/abort_update/commit_update принимают transaction_id; чужая транзакция — UPDATE_IN_PROGRESS; prepare не прерывает сеанс; abort восстанавливает рабочий режим; повтор безопасен. События транзакции (D07): после успешного сохранения commit_update шина публикует `update.committed {transaction_id, config_rev, status}`, после фактической отмены — `update.aborted {transaction_id, config_rev, status}`; pending, конфликт, повтор already и сбой записи событий не дают. Если сеанс работал до обновления (намерение фиксируется при prepare), после commit демон автоматически возобновляет его через путь ручного старта (поколение, подтверждение worker/исполнителя); при неудаче публикуется `update.resume_failed {transaction_id, operation_id, config_rev, status, reason_code}` — зафиксированная версия остаётся committed, ранее выключенный сеанс не запускается, ручные Stop и panic имеют приоритет. История транзакций (`update_history`) видна в state.get; при разрыве IPC клиент восстанавливает результат по снимку/истории и resync.
- jobs.cancel требует job_id и operation_id. Повтор идентичного запроса возвращает сохранённый ответ, включая повтор после перезапуска. Иной job_id для того же ключа даёт OPERATION_CONFLICT. Если сохранилось только намерение, повтор вернёт OUTCOME_UNKNOWN. Не отправляйте новую отмену вслепую.
- Машиночитаемая таблица поведения сеанса (все 24 пары state×action, события `worker_ready`/`worker_lost`/`daemon_restart`) — [contracts/behavior/session.json](../contracts/behavior/session.json), граф состояний — [contracts/behavior/session.mmd](../contracts/behavior/session.mmd); согласованность проверяет `TestSessionBehavior`.
- operations.get принимает operation_id. Возвращает status и result. При отсутствии записи status равен unknown. Для известной операции также возвращается method. Журнал хранит намерения и итоги изменяющих операций (connection.*, jobs.cancel, checks.run, panic.disable_all и др.). У записи failed в result сохраняется безопасная причина (reason_code и reason, без сырого текста системных ошибок); повтор такой операции возвращает BUSY с тем же reason_code. Незавершённое намерение (status=pending) отдаётся с result=null; причины в нём не выдумываются — повтор возвращает OUTCOME_UNKNOWN с data {operation_id, status: "pending", reason_code: "UNKNOWN"} без запуска побочных эффектов. `bypass-ctl explain -data-dir <каталог> -operation-id <id>` — read-only объяснение по записи operations.get: explanation/next_action по reason_code (включая journal_error/state_error двойного сбоя), auto_retry=false; публичный result формируется по списку полей метода — системные строки (raw_error) и вложенные произвольные объекты не копируются; для неизвестного метода возвращаются ID, итог и безопасное пояснение; для pending/unknown и старого failed без reason_code автоповтор не предлагается. `bypass-ctl doctor -data-dir <каталог>` — read-only сводка по core.health и state.get (daemon/api, storage, worker, config, session, executor, network, panic_disabled) со status ok|degraded|blocked, next_action и read_only=true; проверка `network` — отдельная оценка сетевого качества: `verified` — ok; `suspect`/`unavailable`/устаревшее измерение/`unknown` — bad с объяснением и действием (suspect не считается безусловным успехом; исполнитель готов только при подтверждённом пути); сверяет instance_id и ревизию снимков — при смене экземпляра чтение повторяется один раз, при несовпадении готовность не определена (деградация с явным next_action); диагностика не меняет профиль, не вызывает Start и не копирует секреты/произвольные поля data.

- transfer.analyze/export/import/restore (DS1, api v1, capability transfer): публичный IPC-путь переноса поверх internal/kernel/transfer/fs. `transfer.analyze {path}` читает файл без записи состояния и файла: проверяет формат/размер (лимит transfer.MaxBytes), возвращает format, settings_keys, routes, bytes, sha256, unknown_keys, secrets_present, warnings (QR05: неизвестные ключи и наличие секретов видны до импорта). `transfer.export {operation_id, expected_config_rev, path, include_secrets?}` атомарно пишет переносимые поля (mode, profiles, catalog, маршруты без секретов; api_key и секреты в безопасный экспорт не попадают, секреты маршрутов — только include_secrets=true), ревизию не меняет. `transfer.import {operation_id, expected_config_rev, path, sha256?}` выполняется единственным писателем через Store.Update под operationMu: устаревшая ревизия — STALE_REVISION до записи, битый файл/секреты в маршрутах — VERIFY_FAILED без изменения состояния, sha256 — привязка отпечатка анализа (QR05: подмена входа после analyze отклоняется VERIFY_FAILED до записи), резерв transfer-backup.json и манифест transfer-manifest.json пишутся до активации в приватный каталог dataDir/transfers/<hash(operation_id)>, повтор того же operation_id возвращает исторический ответ и не дублирует импорт. `transfer.restore {operation_id, expected_config_rev, import_id}` возвращает резерв импорта новой ревизией (номер не откатывается); конфликт с более новыми правками — OPERATION_CONFLICT/VERIFY_FAILED; повтор идемпотентен. Неизвестные/неразрешённые ключи и секреты при импорте попадают в skipped.

- catalog.update (DS2-01, api v1, capability catalog): {operation_id, expected_config_rev, source} — обычный локальный JSON-файл {rev, nodes:[{id,name,endpoint?}]} читается фоновым заданием очереди jobs (лимит источника 1 МиБ, 1..500 узлов, 2 попытки чтения, тайм-аут 10 s); кандидат целиком проверяется до атомарной замены в Store.Update (дубликаты/пустой каталог/неизвестные поля/типы отклоняются, прежний каталог сохраняется); ошибки не содержат значений источника. При исчезновении отложенного узла выбор возвращается к применённому узлу, если тот ещё доступен. Остальные отсутствующие узлы очищаются. active_node_cleared=true означает сброс выбора. При отмене или истечении срока до начала фиксации каталог сохраняется без изменений. Ответ постановки: {operation_id, job_id, state:queued}; итог — jobs.get (catalog_rev, config_rev, nodes_count, active_node_cleared) или error; отмена — jobs.cancel; устаревший expected_config_rev на постановке — STALE_REVISION, гонка двух заданий — одно обновление, второе failed «устаревший план». Повтор operation_id идемпотентен, каталог переживает перезапуск демона.

- modules.* (M06, api v1, capability modules): каталог модулей-дополнений демона поверх локального реестра (`internal/modulestore`, каталог `<профиль>/modules`). `modules.list` возвращает `{modules:[{id, version, kind, os, arch, provides, requires, enabled, source, revision, status, reason?, restart_required}], count}` — чтение без запуска процесса; статус: `ready` (установлен и совместим), `disabled` (отключён), `incompatible` (платформа `os/arch` не совпадает с хостом, `reason` поясняет); `source` — каталог пакета-источника, `revision` — счётчик мутаций состояния. `modules.get {module_id}` — один модуль; отсутствующий — `INVALID_PARAMS` (статус absent). `modules.plan {module_id?}` — предпросмотр без эффектов: `{plan:[{id, action, status, size, conflicts, permissions}], checksum, set_version, effects:false}`, контрольная сумма плана и `set_version` (отпечаток набора `manifest, revision, state`) детерминированы (сортировка ID), состояние не меняется. `modules.enable/disable {operation_id, module_id, expected_revision?}` — мутации, идемпотентны по `operation_id` (журнал операций): повтор того же ID и отпечатка возвращает прежний результат, иной отпечаток — `OPERATION_CONFLICT`, отсутствующий модуль — `INVALID_PARAMS` без побочных эффектов; расхождение `expected_revision` с текущей ревизией модуля — `STALE_REVISION` до записи намерения; итог публикует события `module.changed`/`module.failed`. Поля process_status, can_enable и start_order разделяют наблюдение и план. `updater.modules.apply` принимает operation_id, module_id и kit_dir с подписанным индексом. Для `updater.modules.rollback` указать operation_id, module_id и ровно одно из transaction_id (возврат прежней версии) или kit_dir (подписанное восстановление текущей версии). [Обновление и примеры](progress/ACCEPTANCE-97bf412.md).

- system.elevated (W2, api v1, семейство system): триггер elevated-операции через помощника. Параметры `{operation, name}`, где `operation` — фиксированная операция из enum (`tun_create`, `tun_remove`, `service_start`, `service_stop`); произвольные команды отклоняются валидацией контракта (INVALID_PARAMS). Демон непривилегирован: на Windows операция делегируется повышенному хэлперу через UAC (DI-исполнитель из cmd, `DelegateElevatedOp`); на других ОС elevated-исполнитель не подключён → FEATURE_UNAVAILABLE. Отказ типизирован по фазам (R07): отказ запуска/UAC-права → PERMISSION_DENIED с сохранением сообщения; утрата подключения/аутентификации хэлпера → INTERNAL_ERROR; неопределённый исход операции (результат не получен) → OUTCOME_UNKNOWN (сверка состояния до повтора; побочный эффект не дублируется). Ложного успеха нет. `tun_remove` на Windows (R08): подтверждённая остановка закрывает удерживаемый дескриптор владельца ровно один раз (удаляет этот адаптер; `WintunDeleteDriver` не используется — чужие TUN не затрагиваются); повторный вызов закрытие не повторяет. Реальное исполнение требует UAC-согласия владельца и wintun.dll в комплекте.
- Для каждого созданного Windows TUN сохраняется отдельный канал с создавшим его помощником до `tun_remove`, `panic.disable_all` или завершения демона. Управление службами выполняется отдельно.

## Целевые семейства методов

Реестр — [contracts/ipc/v1/registry.json](../contracts/ipc/v1/registry.json)
(81 метод, 72 core + 9 updater). Демон вызывает обработчики через `internal/rpc`.

| Семейство | Методы | Назначение |
|---|---|---|
| core | core.hello, core.health, core.prepare_update, core.abort_update, core.commit_update | рукопожатие, готовность, транзакция обновления |
| state | state.get | снимок состояния профиля |
| events | events.subscribe | подписка на события (after_seq, RESYNC_REQUIRED) |
| jobs | jobs.list, jobs.get, jobs.cancel | фоновые задания |
| operations | operations.get | результат операции по operation_id |
| settings | settings.get, settings.patch | чтение/точечное изменение настроек |
| profiles | profiles.list, profiles.apply | профили маршрутов/настроек |
| routing | routing.state, routing.respond, service_catalog.import | снимок маршрутизации, подтверждение routing.action_required с одноразовым токеном, доверенный импорт/откат пакета каталога сервисов |
| reachability | reachability.status, reachability.explain, reachability.reset | адаптивная маршрутизация по назначениям: сводка, объяснение решения (чистое чтение), очистка кеша |
| connections | connections.list | активные потоки адаптивного relay: маскированный target и счётчики, без payload |
| quality | quality.nodes, quality.history, quality.test | пассивная аналитика качества по путям; диагностическая загрузка с бюджетом (только доверенные цели, отменяемая) |
| connection | connection.nodes, connection.select, connection.start, connection.stop, connection.restart, connection.import.preview, connection.import.commit | управление соединением; импорт ссылок в приватный набор узлов (предпросмотр/подтверждение) |
| guard | guard.arm | Однократное включение защиты заранее выбранного адреса Linux через bypass-net |
| checks | checks.run | проверки (долгая задача) |
| panic | panic.disable_all, panic.resume | аварийная остановка и явное возобновление |
| transfer | transfer.analyze, transfer.export, transfer.import, transfer.restore | перенос профиля: анализ, экспорт/импорт, восстановление резерва |
| catalog | catalog.update; connection.import.commit; service_catalog.import (семейство routing) | фоновое обновление каталога узлов из локального файла; подтверждение импорта ссылок; подписанный импорт каталога сервисов и откат |
| modules | modules.list, modules.get, modules.plan, modules.enable, modules.disable | каталог модулей-дополнений: чтение без запуска, предпросмотр, включение/отключение (M06) |
| system | system.elevated | elevated-операция через помощника (W2; Windows — UAC-делегирование) |
| updater | updater.hello, updater.status, updater.check, updater.install, updater.rollback, updater.policy.get, updater.policy.set, updater.modules.apply, updater.modules.rollback | самостоятельный обновлятор; модульные подписанная установка и откат по transaction_id (M06) |

Возможности (capabilities): `state.read`, `events`, `jobs`, `settings`,
`profiles`, `connection.read`, `connection.select`, `connection.control`,
`checks`, `panic`, `update`, `transfer`, `catalog`, `modules`. Метод разрешается
объявлять только после проверки его поведения на ОС (готовность платформ — карточки H).

## Коды ошибок

Клиент получает числовой код и стабильную причину в `error.data.kind`.

| Код | Имя | Смысл |
|---|---|---|
| -32001 | API_INCOMPATIBLE | нет общей версии / недостающие возможности |
| -32002 | BUSY | занятость / бюджет запросов |
| -32003 | STALE_REVISION | устаревшая ревизия (конкурентная правка) |
| -32004 | PERMISSION_DENIED | отказ по правам |
| -32005 | RESYNC_REQUIRED | пропуск событий / чужой instance_id |
| -32006 | OPERATION_CONFLICT | конфликт операций |
| -32007 | OUTCOME_UNKNOWN | результат неизвестен (требует сверки) |
| -32008 | UPDATE_IN_PROGRESS | обновление уже выполняется |
| -32009 | DATA_INCOMPATIBLE | данные несовместимы |
| -32010 | VERIFY_FAILED | проверка артефакта не пройдена |
| -32011 | FEATURE_UNAVAILABLE | возможность недоступна на платформе |
| -32012 | RESPONSE_TOO_LARGE | ответ превышает лимит |

Внутренние ошибки диспетчер переводит в код без стек-трейса; отказ по
правам/конфликту отличим от транспортного сбоя (G01).


## GUI-пути (карта действий, F7-02)

Действие пользователя → метод API → возможность → ожидание → событие → ошибка → восстановление.
Передача интерфейсного контракта и готовность реальных GUI — отдельные статусы: таблица описывает
путь, который GUI будет использовать; реализация GUI и платформенные адаптеры ОС — будущие этапы (F3/F7).

| Действие GUI | Метод API | Возможность | Ожидание | Событие | Ошибка | Восстановление |
|---|---|---|---|---|---|---|
| Подключить VPN | connection.start | connection.control | status=running | сессия/задание | BUSY, STALE_REVISION | повтор со свежей ревизией |
| Отключить VPN | connection.stop | connection.control | status=stopped | сессия | STALE_REVISION | повтор |
| Перезапустить VPN | connection.restart | connection.control | status=running (новый worker) | сессия | BUSY, STALE_REVISION | повтор |
| Выбор сервера | connection.select | connection.select | active_node | выбор | INVALID_REQUEST, STALE_REVISION | свежий catalog_rev |
| Лучший сервер пробой | checks.run → connection.select | checks, connection.select | probe → узел → выбор | задание | BUSY, OUTCOME_UNKNOWN | operations.get / jobs.cancel |
| Применение профиля | profiles.apply | profiles | active_profile | профиль | INVALID_PARAMS, STALE_REVISION | повтор |
| Создание/правка/удаление профиля | settings.patch (profiles) | settings | список профилей | профиль | OPERATION_CONFLICT, STALE_REVISION | повтор |
| Экспорт/импорт настроек | transfer.analyze / transfer.export / transfer.import / transfer.restore | transfer | файл переноса | — | VERIFY_FAILED, STALE_REVISION | повтор с тем же operation_id |
| Health-проверка / проверка цели | checks.run | checks | job_id | задание | BUSY, OUTCOME_UNKNOWN | operations.get, jobs.cancel |
| Аварийная остановка | panic.disable_all, panic.resume | panic | надзор остановлен / возобновлён | сессия | BUSY, OUTCOME_UNKNOWN | повтор безопасен; reason_code=PANIC_DISABLED до resume |
| Проверка обновлений | updater.check | update | checked/version | — | VERIFY_FAILED | перенос по расписанию |
| Обновление приложения | updater.install / updater.rollback | update | kit_dir, candidate_dir (install) / kit_dir (rollback) | замена бинарников комплекта | VERIFY_FAILED | фаза H: kit-адаптер (backup→switch→verify, откат при сбое); quiesce — демон и обновлятор остановлены до замены |
| Системный прокси / автозапуск / TUN / zapret / Telegram | settings.patch (ключи конфигурации) / system.elevated (Windows) / платформенный адаптер | settings / platform | изменение конфигурации | конфигурация | STALE_REVISION, FEATURE_UNAVAILABLE | повтор |
| Мастер онбординга | transfer wizard FSM (библиотека) | — | шаг мастера | — | — | будущий API-путь |

Различия ОС: системный прокси, автозапуск, TUN и управление службой — платформенные адаптеры
(Linux: пользовательская сессия/systemd; Windows: пользовательская и служебная сессии, реестр).
Порты и контракт — `internal/platform` (Table H01); продакшн-бэкенды ОС подключаются на VM (F3-04/F3-05).
Демон не содержит правил конкретной ОС (depguard): платформенные действия идут через порты, а не через API-методы ядра.

Владение запуском: ядро (`bypass-manager serve`) и обновлятор (`bypass-updater serve`) — отдельные
процессы с отдельными endpoint'ами (`<профиль>/endpoint.json` и `<профиль>/updater/endpoint.json`).
Обнаружение endpoint: чтение файла из каталога профиля; токен — из endpoint.json (локальный транспорт).
Диапазон версий: клиент передаёт `api_versions`, демон выбирает общую в `[1..supportedAPI]`.
Переподключение: потеря события → `RESYNC_REQUIRED` → повторный снимок (`state.get`) → подписка с `after_seq`;
SDK `ResumeEvents` поддерживает сохранённый `instance_id`.

## Ограничения и проверка после аудита 8f90865

- `settings.patch` принимает непустое подмножество полей `mode` и `api_key` (строки), `profiles` (список объектов с уникальным непустым строковым id и необязательным строковым name), `catalog` (объект с неотрицательной целой rev и списком nodes того же формата). Неизвестное поле отклоняет весь запрос. Служебные поля недоступны для записи через настройки. Снимок отдаёт разрешённые поля с рекурсивным маскированием.
- `connection.start` при создании сеанса и `connection.restart` требуют настроенного профиля и ждут завершения старого и Ready нового worker (новое поколение readiness-наблюдения). QR07: при подключённом исполнителе running публикуется только после подтверждения исполнительного процесса (поколение совпадает, Ready наблюдаем); stop ждёт выхода собственного процесса исполнителя; restart не допускает двух активных поколений (прежнее поколение выходит до запуска нового). Узел каталога может содержать приватный параметр `endpoint` (адрес подключения, host:port) — в публичной сводке connection.nodes он не раскрывается; исполнитель запускается с адресом applied-узла. Реальный внешний сетевой компонент (Xray и т.п.) остаётся внешним компонентом комплекта (ADR-017: ядро только генерирует конфиг); роль engine — исполнительный процесс комплекта для контрольного сценария. DS4-01: пустой профиль при готовом worker не создаёт сеанс (BUSY + missing, ревизия не меняется); диагностика (health status=ok, checks.run) доступна без пользовательской конфигурации.
- `core.prepare_update` блокирует изменения настроек, выбор профиля, узла и команды сеанса до завершения транзакции. Аварийное отключение остаётся доступным. Сохраняются 128 последних результатов. Повтор завершившей команды возвращает сохранённый статус, отмена после фиксации даёт OPERATION_CONFLICT.
- `bypass-updater serve -data-dir <профиль>` работает отдельно от ядра и принимает `updater.hello` через `<профиль>/updater/endpoint.json`. Команды ядра через этот сервер недоступны. На основном endpoint сохранена совместимость с updater RPC. Оба процесса читают общую политику из `updater/policy/state.json`. Статусы выполняемой и последней проверки относятся к текущему процессу. `last_check` содержит время UTC или null.
- Расписание выполняет отдельный updater. Режим по умолчанию manual, в auto интервал задаётся целым числом часов. Источник проверки — подписанный файл `updates/metadata.json` и доверенные ключи `updates/root.json`. Подтверждается только подпись и допустимость метаданных. После проверки используйте `release_id` из ответа `updater.check` и текущую версию в `expected_active_version`. При установке отдельно проверяются манифест и фактический состав. Ответ содержит версию кандидата. Для отката по IPC передайте новый `operation_id` и исходный `kit_dir`. Старый запрос не изменит более позднюю установку.


## Внешний исполнитель

Для узлов с endpoint вида `external:first` настройте [каталог компонентов](EXTERNAL.md). Команды connection.start и connection.restart выбирают движок по локальной записи. Определять работоспособность пути следует по `readiness.http_path`. В этом режиме `executor.listen` указывает на локальный SOCKS5, `executor.engine` задаёт движок, а `executor.tun` показывает активацию выборочного TUN. Клиенту следует выделить 120 секунд для команд запуска с запросом UAC.

### Дополнительные поля наблюдения

В core.health поле graph содержит generation, nodes и edges. Для сброса кэша используется также instance_id. executor.probe_cycles считает завершённые циклы наблюдателя, last_cycle_ms показывает длительность последнего цикла. connection.nodes может вернуть recommended_node при явно разрешённых рекомендациях. Клиент сохраняет ручной выбор.

### Управление защитой Linux и граф TUN

Функция экспериментальная. Предварительные условия и снятие защиты описаны в [ADR-023](adr/ADR-023-linux-guard.md). Канал ограничен одним выделенным сетевым пространством. Оператор запускает доверенную службу с правами root внутри него. Значение 1000 в примере заменяют на UID непривилегированного пользователя демона.

~~~sh
bypass-net serve -namespace bypass-lab -host 192.0.2.1 -client-uid 1000 -allow-arm -stats
~~~

В том же пространстве пользователь запускает демон с параметром `serve -linux-guard -data-dir PROFILE`. Права администратора демону не нужны. В отсутствие флага нет соединений со службой и поля guard. При включённом флаге `bypass-ctl status -data-dir PROFILE` возвращает health.guard. В прямом ответе core.health это поле guard.

- state равен armed, unarmed или unknown. Отсутствие связи, ошибка чтения и изменённые правила не подтверждают защиту. Сверять scope. Значение ipv4-host относится к одному адресу, namespace блокирует прямой выход в выбранном пространстве Linux. При unknown нельзя считать защиту подтверждённой. Он независим от состояния сеанса и не гарантирует наличие маршрута.
- Служба принимает только запрос состояния и включение. Оператор задаёт адрес до запуска. GUI не передаёт адрес, команды ОС или имена интерфейсов. Без -allow-arm доступно только наблюдение.
- Только если can_arm=true и пользователь подтвердил действие, вызвать `guard.arm` с operation_id и instance_id из guard. Через CLI использовать `bypass-ctl guard-arm -data-dir PROFILE -operation-id OP -instance ID`. Для службы с -strict после отдельного подтверждения блокировки всего пространства передать также scope со значением namespace, в CLI добавить -scope namespace. Без поля scope допускается только ipv4-host. Один запуск службы разрешает не более одной активации. Если служба уже увидела активную защиту, разрешение исчерпано. При OUTCOME_UNKNOWN сверить operations.get и core.health. Повтор с прежними параметрами возвращает записанный результат, текущее состояние проверять отдельно.
- Снятие защиты через API отсутствует. Остановить мост и использовать локальную процедуру из ADR-023. Остановка службы наблюдения сама по себе не снимает защиту.
- Без -stats счётчики не запрашиваются. Если stats_available=false, не рисовать нулевую скорость. При наличии traffic его rx_bytes и tx_bytes включают служебный обмен интерфейса. intervals хранит до 60 завершённых интервалов в памяти. Каждая запись содержит end_ms, duration_ms и приращения rx_bytes и tx_bytes. Скорость в байтах в секунду равна приращению, умноженному на 1000 и делённому на duration_ms.
- Запрашивать core.health примерно раз в секунду при открытом графе. При потере данных, смене службы, таблицы или интерфейса, уменьшении счётчиков и паузе свыше 30 секунд история сбрасывается. Отдельного фонового опроса и записи истории на диск нет.

## Дополнительные возможности после 10bdb20

### Поток для графика

У клиента два независимых курсора. Для команд и событий состояния остаётся
`client.ResumeEvents`. Для графика вызывай `client.ResumeStats(dataDir, instanceID, afterSeq)`
или `events.subscribe` с полем `stats: true` на отдельном соединении.
В CLI используй `bypass-ctl events -data-dir PROFILE -stats -count 5`.
Курсор 0 начинает чтение с новых измерений. Для восстановления сохрани
instance_id и внешний seq последнего события именно этого потока.
При RESYNC_REQUIRED перечитай core.health и начни с нулевого курсора.
Старый демон может отвергнуть дополнительное поле. Тогда оставь снимок health.

- Для Linux источник linux_tun требует `serve -linux-guard` и `bypass-net serve` с
  включённым -stats. Это общий трафик интерфейса, включая пробы.
- С `serve -engine-stats` выбран источник http_body. Он учитывает байты тел запросов
  и ответов встроенного HTTP-исполнителя. Не включает заголовки, накладные расходы
  транспорта или счётчики Xray и sing-box. Запрос HEAD без тела не даёт приращения.
  Внутренний путь /.well-known/bypass-manager/traffic зарезервирован только в этом
  режиме. Ключ чтения генерируется на запуск и передаётся исполнителю через stdin.
  Этот источник приоритетнее linux_tun при одновременном выборе.
- При отсутствии источника нет измерений. Не рисуй ноль. Поля delta_rx и delta_tx
  измеряются в байтах, rate_bps в этом контракте означает байты за секунду.
  При valid=false оставляй разрыв. После смены поколения начинай новый отрезок.
  Буфер 60 точек хранится в памяти. После перезапуска граф начинается заново.

### Импорт по ссылке на секрет

Команда `bypass-import -data-dir PROFILE -secret-ref xray_links` читает закрытый
список только при наличии соответствующей ссылки в профиле. Доступны также
subscription_url, subscription и xray_subscription для HTTPS со штатными
ограничениями импортёра. Не указывай -fetch вместе с -secret-ref.
Для записи кандидата передай новый каталог через -out. Храни этот каталог
как приватный, поскольку движку нужны полные параметры подключения.
Ключ api_key через этот интерфейс получить нельзя.

### Запуск с ограничениями

Пример локального запуска модуля с явно заданным бюджетом

~~~sh
bypass-ctl modules run -modules-dir MODULES -memory-bytes 268435456 -cpu-percent 25 -max-processes 4 -timeout 2m MODULE_ID
~~~

Параметры также передаются при -background. Ноль означает отсутствие конкретного
предела. При отказе обязательного ограничения повторного запуска без лимита нет.
На Linux требуется заранее делегированное поддерево /sys/fs/cgroup/bypass-modules
с нужными контроллерами cgroup v2 и поддержка CLONE_INTO_CGROUP. Сам демон
делегирование не создаёт. CPU задаётся в процентах одного ядра, pids.max
учитывает также потоки. На Windows amd64 лимит CPU относится к общей мощности
системы. Процесс до назначения Job Object остаётся приостановленным.
Бюджет применяется к конкретному вызову modules run, не ко всем процессам ОС.

### Сетевая защита и восстановление

На Linux `serve -linux-guard -require-namespace-guard` требует уже включённую
защиту namespace. Одиночное правило ipv4-host недостаточно. Перед запуском
и при подтверждении проверяются состояние, экземпляр и handle. При ошибке
проверки новое соединение не подтверждается. Правила остаются у bypass-net.

Для Windows amd64 предусмотрен отдельный экспериментальный компонент
bypass-appguard для приложения с локальным прокси. Включение в desktop-windows
или expanded через pack -with-appguard не активирует фильтры. Не применять
на рабочей машине до отдельной проверки WFP. Тест Wintun не подтверждает WFP.

Область действия ограничена прямыми исходящими подключениями выбранного EXE
через ALE_AUTH_CONNECT_V4/V6. Loopback остаётся доступен. Правила не настраивают
сам прокси, не контролируют другие процессы, дочерние EXE, резолвер системной
службы или все сетевые интерфейсы компьютера. Не использовать как гарантию от
утечек DNS. Клиент должен быть настроен на локальный прокси до применения.
Не использовать для системных служб, удалённого управления или самого прокси.

Локальный владелец с правами WFP проверяет состояние через
`bypass-appguard status -app ABSOLUTE_EXE`. Команда arm требует дополнительного
подтверждения -confirm local-proxy-only. Правила сохраняются после завершения
программы. Запиши оба handles. Для отмены в том же контексте владельца используй
`bypass-appguard release -app ABSOLUTE_EXE -confirm ID4-ID6` с фактической парой
из status. Выполни отмену до переименования, перемещения или удаления EXE.
При несовпадении фильтра или идентификаторов чужие правила не удаляются.

Автовосстановление не включено в пользовательской сборке. Параметр
-recommend-nodes даёт только совет. В тестовой ветке исполнения используется
общий путь connection.select и connection.restart. Ручной выбор без mode
отменяет предыдущее auto. Требуются актуальный образец, совместимый узел,
подтверждение защиты namespace и отсутствие ручного запрета. Лимит попыток
сохраняется в recovery/state.json внутри профиля. Наличие кода не разрешает
автоматическое включение при M16=NA.

### Проверка проекта системной политики Windows

Команда ниже только разбирает параметры и описывает состав политики. Она не
открывает WFP, не запрашивает повышение прав и не проверяет наличие EXE.

~~~text
bypass-appguard preview -app connector.exe -system-endpoint 192.0.2.1:443
~~~

В этой области -app обозначает единственный процесс подключения к удалённому
прокси. В режиме защиты отдельного приложения тот же параметр обозначает
клиента локального прокси. Эти области используют разные идентификаторы правил.
Системная политика состоит из пяти блокирующих фильтров. Для внешнего IPv4
требуется одновременное совпадение EXE, адреса, порта и протокола TCP.
Внешний IPv6 блокируется. Loopback остаётся доступен. Для работы без прямого
DNS у коннектора должен быть числовой адрес. Попытка активации отклоняется
до обращения к операционной системе. Не используйте preview как признак
действующей защиты. Тесты модели не подтверждают работу фильтрации на ОС.

### Подключение Bypass Tray и диагностика

После первого успешного `catalog.update` с непустым списком узлов ядро создаёт и выбирает профиль подключения `default`, если профилей и отложенного выбора ещё нет. По умолчанию действует раздельная маршрутизация. Узел выбирает пользователь. Исполнитель читает `nodes.json` при каждом старте из каталога `-components`. Ошибка `nodes_json_missing` означает, что файл нужно разместить именно там и повторить запуск сеанса.

`settings.get.settings` и `state.get.data` включают эффективные значения `routing_mode` и `capture_mode` даже до первой записи. Режим `existing_proxy` означает вход прокси без TUN. Установкой системного прокси управляет `xray_system_proxy` (по умолчанию включено). Режим захвата сам по себе не подтверждает запись в реестр. Для входа предпочтителен `xray_port` (10818 по умолчанию). При занятом порте ядро выбирает свободный.

Клиентам следует записывать `routing_mode`. Значение `blocked` включает раздельную маршрутизацию, `all` направляет захваченный трафик через основной выход. Совместимость с прежними клиентами сохранена. Запись `mode` со значением `blocked` или `all` также устанавливает `routing_mode`, если его нет в том же патче. Явный `routing_mode` имеет приоритет. Старые сохранённые значения `mode` автоматически не применяются к маршрутам.

Примеры параметров `settings.patch` для двух последовательных изменений при начальной ревизии 0

```json
{"operation_id":"route-all","expected_config_rev":0,"patch":{"mode":"all"}}
```

```json
{"operation_id":"route-split","expected_config_rev":1,"patch":{"routing_mode":"blocked"}}
```

- `connections.list` возвращает `tracking_available=false` и `tracking_reason=relay_inactive`, когда наблюдение недоступно. При `tracking_available=true` поле `tracking_scope=relay` ограничивает список потоками релея. Статические маршруты движка в него не входят.
- `health.get.report.generation` и событие `health.updated` указывают поколение сеанса. После смены поколения `fresh=false`. Для сервисов `off_config` означает отключение настройкой, `stopped` — остановку, `unavailable` — отсутствие доступного компонента, `degraded` — неполную готовность.
- Для `automation.action` с действием `reconfigure_xray` поле `detail` содержит результат применения или причину отказа.
