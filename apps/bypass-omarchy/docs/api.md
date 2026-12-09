# API агента omavpn

Контракт между UI (QML-панель) и бэкендом `omavpn-agent`. Панель только читает
снапшот и шлёт команды; все действия выполняет агент.

## Транспорт

- Unix-socket `$XDG_RUNTIME_DIR/omavpn/agent.sock` (в песочнице —
  `$OMAVPN_ROOT/.run/omavpn/agent.sock`), права `0600`, каталог `0700`.
- JSON-RPC 2.0, одна строка = один объект JSON. Ошибки — стандартные коды:
  `-32700` разбор, `-32600` невалидный запрос, `-32601` метод не найден,
  `-32602` неверные параметры, `-32603` внутренняя ошибка.
- Клиент: `bin/omavpnctl status | watch | action <method> [json] | job …`.
- QML: `components/Backend.qml` на `Quickshell.Io.Socket` (NDJSON + JSON-RPC).

## Схема статуса (`status.get` / `status.snapshot`)

Один JSON-объект, `schema: 2`, растёт `rev` только при реальном изменении.
Секции: `intent, icon, vpn, zapret, tgwsproxy, health, route_audit, routes,
refilter, traffic, profiles, activity, history_summary, diagnose, wizard,
updates, jobs, net, fsm, netmap, degraded`. Секреты (ссылки `vless://`, UUID,
`publicKey`, MTProto secret) на границе API маскируются.

Секция `traffic`: `rx`/`tx` — сглаженная скорость (Б/с), `series` — ring buffer
на 120 точек, `day_rx`/`day_tx` — расход с начала суток (база в
`<state>/traffic_day.json`, переживает перезапуск агента), `session_rx`/`session_tx`
— с запуска сэмплера, `day_date` — дата, к которой относится база.

## Методы

### Чтение состояния
| Метод | Назначение |
|---|---|
| `status.get`, `status.snapshot` | полный снапшот state |
| `health.get` | секция health из state (без сети) |
| `history.get {hours}` | строки истории + сводка |
| `diagnose.get {checks?}` | список проблем с `severity`/`fix_action` |
| `updates.get` | кэш проверки обновлений |
| `jobs.list`, `job.status {job_id}`, `job.cancel {job_id}` | длинные задачи |

### VPN и серверы
| Метод | Назначение |
|---|---|
| `vpn.on / off / restart` | поднять/погасить/перезапустить туннель |
| `vpn.select {profile_index, node_index}` | выбрать профиль/ноду |
| `vpn.mode {mode: tun|proxy}`, `vpn.strict {value}` | режим и strict_route |
| `vpn.profiles`, `vpn.nodes {profile_index}` | списки профилей/нод |
| `vpn.best`, `vpn.probe {profile_index}` | подбор/проба как задачи (`job_id`) |
| `vpn.subscription.get`, `vpn.subscription.set {url}` | URL подписки |

### Сервисы и маршруты
| Метод | Назначение |
|---|---|
| `wizard.quick_setup {subscription?, preset?}` | мастер «в один клик»: подписка → пресет → VPN → обход DPI → автостарт → finish; отчёт по шагам |
| `zapret.start/stop/restart` | управление юнитом zapret: `zapret2.service` при наличии, иначе `zapret.service` (override — `OMAVPN_ZAPRET_UNIT`); `start` включает автозапуск (`enable --now`), `stop` снимает (`disable --now`), `restart` автозапуск не меняет; при отказе — `needs_privileges`, без pkexec |
| `zapret.set {strategy}`, `zapret.rescan` | стратегия / запрос переподбора (у zapret2 — через `zapret2-rescan.path`) |
| `tgws.start/restart` | user-юнит `tg-ws-proxy` |
| `refilter.on/off/update` | Re:filter (заблокированное через VPN) |
| `route.set {domain,path}`, `route.unset {domain}` | пользовательский маршрут |
| `route.audit`, `route.audit_apply` | аудит доменов / применение |
| `youtube.via_vpn {value}`, `telegram.mode {auto|direct|proxy}`, `discord.via {zapret|vpn}` | маршруты сервисов |
| `telegram.config` | готовый конфиг прокси (секрет маскирован) |

### Telegram: конфиг клиента, путь и Bot API

`telegram.config` (уровень `read_only`, секрет маскирован) отвечает
`{ok, mode, …}`; с 4.1.0 добавлены поля для настройки клиента:

| Поле | Смысл |
|---|---|
| `mode` | `tgws`, если поднят мост, иначе `xray` |
| `tg_host`, `tg_port`, `tg_url` | MTProto-прокси моста (`127.0.0.1:1443`); `tg_url` — `tg://proxy` с маской секрета, прежнее имя сохранено |
| `mtproto_url` | то же значение, что `tg_url`, под именем, которое просит карточка |
| `socks_host`, `socks_port`, `socks_url` | вход Xray `127.0.0.1:10808` и ссылка `tg://socks` без секрета (запасной путь через VPN) |
| `client` | фактический путь клиента по живым соединениям: `tgws`, `socks5` или пусто (неизвестен) |
| `api_proxy`, `api_env` | локальный вход Bot API `http://127.0.0.1:10810` и готовая строка `HTTPS_PROXY=…` |
| `auto_switch_hint` | готовая подсказка: MTProto первым, SOCKS5 вторым, автопереключение |
| `secret_configured`, `tgws_running`, `instructions` | как раньше |

`omavpn telegram status` (CLI, не RPC) печатает те же `client`, ссылки
`mtproto`/`socks`, `api_proxy`/`api_env` и дополнительно строку
`api.telegram.org → http://127.0.0.1:10810 (HTTPS_PROXY=…)`.

В снапшоте `telegram_path` (секция `routes`, копия — в `direct.telegram`)
появились `usage` (`tgws|socks5|""`) и `client` (`tgws|socks5|direct|unknown`) —
по `ss`, без сети. В графе `netmap` им соответствует `telegram_via`
(`tgws | vpn | direct | unknown`) и `telegram_reason`; это **аддитивно** к
`tg_path`, ветка Telegram в графе не менялась, а неизвестный путь даёт
`unknown`, не `direct`.

В health две строки: `id=telegram` («Telegram») — фактический путь клиента, и
`id=telegram_api` («Telegram API (VPN)») — ответ `api.telegram.org` через
локальный вход Xray; без VPN она `idle`.

### Профили, сценарии, мастер, перенос
| Метод | Назначение |
|---|---|
| `profile.list/template/create/update/delete/apply/remove/active` | профили-наборы доменных маршрутов |
| `preset.apply {id}`, `preset.state` | 2 сценария + `scenario_snapshot` |
| `wizard.status/next/back/skip/finish/later/reset/test` | мастер 8 шагов (strategy не пропустить); `later {seconds?}` откладывает авто-показ, не меняя шаг |
| `transfer.export {include_secrets}`, `transfer.import {payload}` | экспорт/импорт с отчётом и бэкапом; с `include_secrets=true` переносится и файл подписки (нечитаемая подписка даёт `warnings`, а не ошибку); импорт различает принятые `applied` и реально изменённые `changed_keys`, при нечитаемом `settings.json` оба направления отвечают `settings_unreadable` |

### Профили: ответы и коды ошибок

`profile.apply {id}` ставит домены профиля на его путь без перезапуска и
возвращает `{ok, id, path, applied, skipped, kept, kept_count, failed, changed}`
(при отказе добавляются `error` и `hint`).

| Ситуация | Ответ |
|---|---|
| домены поставлены полностью или частично | `ok=true`; занятые чужими правилами — в `kept` |
| все домены заняты чужими оверрайдами | `ok=false`, `error=domain_conflict`, `kept`, `hint` |
| `route list` не читается | `ok=false`, `error=route_list_unreadable`, маршруты не тронуты |
| `route set` отказал | `ok=false`, `error=route_set_failed` (или код CLI), `failed[{domain,error}]` |

`profile.create`/`profile.update` не дают занять домен другого профиля:
`ok=false`, `error=domain_taken`, `domains[]`, `taken_by{домен: id профиля}`,
`hint`. `profile.update {id, domains}` при замене набора снимает свои
оверрайды со старых доменов и отдаёт их в `removed[]`; сбой снятия —
`ok=false`, `error=route_unset_failed`, набор доменов не меняется;
нечитаемый `route list` — `error=route_list_unreadable`.
`profile.remove {id}` возвращает `{ok, id, removed, kept, failed, changed}`,
снимает только записи `profile:<id>`, включая осиротевшие от прежних правок.

### Проверки, обновления, авария, настройки
| Метод | Назначение |
|---|---|
| `checks.list/add/update/delete/run` | свои https/tcp-проверки (≤10) |
| `updates.check {force}`, `updates.update_all`, `updates.update_component {name}` | обновления (SHA256, откат, G5). Ответ проверки содержит `partial=true`, если ответил не каждый источник; причина лежит в `components.<name>.error`, а такой кэш живёт 10 минут, не сутки |
| `panic.disable_all` | «Отключить всё» с отчётом по шагам |
| `app.uninstall_plan {with_settings}` | план удаления (только чтение) |
| `app.uninstall {with_settings}` | снять артефакты v4 под root (`omavpn-agent`, `omavpnctl`, unit `omavpn-agent.service`); чужой файл без маркера v4 остаётся, боевой v3-плагин не трогается. Ответ `{ok, removed, skipped, errors}` |
| `guard.tick` | ручной тик надзора |
| `theme.set {value}`, `autoconnect.set`, `autoheal.set`, `quiet.set` | настройки поведения |

## Длинные задачи

`vpn.best`, `vpn.probe`, `route.audit`, `updates.update_all`, `zapret.rescan`,
`wizard.test` возвращают `{job_id}`; повтор того же типа — `accepted=false,
reason="busy"`. Прогресс — событием `job`.

## События (`events.watch`, NDJSON)

`{type: state, rev, signature, state}`, `{type: traffic, rx, tx}`,
`{type: health, level, verdict, checked, items}`, `{type: activity, entries}`,
`{type: job, action: started|progress|done, job_id, …}`,
`{type: audit, …}`, `{type: notice, …}`. `state` дросселируется 250 мс по `rev`.
Payload маскируется через `secrets.redact_obj` перед рассылкой.

## Действия и безопасность

- Состояние рантайма пишет только агент; CLI — клиент API.
- Надзор — единый FSM (`fsm.py`), по умолчанию `dry_run`: решения видны в
  `state.fsm.decision`, реальные действия включаются явно.
- Действия, требующие прав (zapret), не вызывают `pkexec` из цикла: статус
  `needs_privileges`, решение принимает человек.
