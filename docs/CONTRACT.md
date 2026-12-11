# CONTRACT.md — контракт API ядра (финал, фаза 6)

Статус: **финал** (PLAN.md §9 фаза 6, подшаг 6B, D-053). Полная таблица
«действие → аргументы → ответ → побочные эффекты» — §5 (по исходникам
монорепо); свод групп — §2; расхождения и решения — §3; схема снимка — §4.
Дрейф-пин таблицы против исходников — `tests/test_contract_table.py`
(имена действий/методов в §5 == `ACTIONS`/методы диспетча; расхождение —
тест падает). Каркас таблицы снимался тулзой `tools/contract_table.py`
(имена/ключи args/вызовы/I-O — подсказки), смысл колонок доводился вручную
по исходникам.

Источники (монорепо — рабочие копии; снято 11.12.2026 тулзой):

- Windows: `apps/bypass-tray/src/bypass_tray/api.py` — `ACTIONS` (71
  действие, из них `JOB_ACTIONS` — 14 фоновых); транспорт — pywebview-мост
  in-process.
- Linux: `apps/bypass-omarchy/lib/omavpn_core/api.py` — 85 методов
  JSON-RPC (if-цепочка диспетча + групповые множества SERVICE/PRESET/
  TRANSFER/WIZARD_METHODS + BOOL_SETTINGS + динамические ветви
  `refilter.*`/`tgws.*`); транспорт — unix-сокет агента.

Черновик фазы 0 считал числа по апстрим-копиям (bypass-tray master,
bypass-omarchy 4.0.11.1 — 71 + 82): версии монорепо (v2.0.3.1 / v4.1.2)
дают 71 + 85 — таблица пинится против Исходников монорепо, не апстрима.

## 1. Общие правила (приняты из обоих проектов)

1. **Транспорт не унифицируется**: Windows — pywebview-мост in-process;
   Linux — JSON-RPC на unix-сокете. Унифицированы имена, аргументы,
   ответы и правила отказа.
2. **Отказ — явный**: `{"accepted": false, "error": "<по-русски>"}`;
   молчаливого успеха не бывает. Неизвестное имя действия — отказ.
3. **Снимок состояния** — единый JSON c **`schema_version`** (целое ≥ 1);
   расширения — **только аддитивные поля** (старый потребитель новые
   игнорирует; пример из linux: `telegram_via` к `tg_path`).
4. **Секреты** в снимке не передаются — только по явному действию;
   маскирование в журнале (общее ядро secrets).
5. **Фоновые действия**: длинные операции возвращают задачу (jobs),
   прогресс/отмена — через `jobs.list`/`job.status`/`job.cancel`
   (linux) / `JOB_ACTIONS` (windows).

## 2. Маппинг групп действий

Легенда: ✅ — есть в обоих; ⚠️ — расхождение имён/форм; ➕ — только у
одной стороны (нужно решить «куда добавить»).

| Группа | Windows (ACTIONS) | Linux (методы) | Заметки |
|---|---|---|---|
| Соединение/уровень | ✅ proxy_connect, proxy_disconnect, proxy_restart, select_server, pick_best_server, connect_best | ✅ vpn.on, vpn.off, vpn.restart, vpn.select, vpn.best, vpn.mode, vpn.strict, autoconnect.set | ⚠️ нейминг: proxy_* ↔ vpn.*; выбор «лучшего» — pick_best_server ↔ vpn.best |
| Серверы/импорт | ✅ vpn_import, vpn_save, vpn_servers, vpn_clear, vpn_subscription_refresh | ⚠️ vpn.nodes, vpn.profiles, vpn.probe | ➕ Windows: импорт ссылок/подписки/очистка; ➕ Linux: probe (проба узла) |
| Обход DPI | ✅ zapret_start/stop/restart/set, set_strategy, sweep_strategies, zapret_recheck | ✅ zapret.start/stop/restart/set, zapret.rescan | ⚠️ set_strategy ↔ zapret.set?; sweep_strategies ↔ rescan — семантику сверить (golden-тесты, фаза 4) |
| TUN | ✅ tun_set | ➖ | Linux TUN — внутри профиля/режима (vpn.mode); явного действия нет |
| Droute | ✅ droute_set | ➖ | только Windows (PLAN.md §16) |
| Системный прокси | ✅ set_system_proxy | ➖ | только Windows (на Linux нет глобального прокси) |
| Telegram | ✅ telegram_mode, telegram_config | ✅ telegram.mode, telegram.config, ➕ telegram.secret | ➕ Linux: telegram.secret (API-вход 127.0.0.1:10810, fail-closed) |
| YouTube | ✅ set_youtube_via_vpn, set_youtube_ws | ✅ youtube.via_vpn | ➕ Windows: set_youtube_ws (через tg-ws) |
| Discord | ✅ set_discord_via | ✅ discord.via | ⚠️ через vs точка |
| Игровой фильтр / Re:filter | ✅ set_game_filter | ✅ refilter.on, refilter.off, refilter.update | ⚠️ у Windows нет явных on/off/update ре-фильтра — кандидат «добавить в Windows» |
| Сценарии/пресеты | ✅ scenario_apply, scenario_preview | ✅ preset.apply, preset.state | ⚠️ scenario ↔ preset: семантика близка, сверить; preview/state — разные формы |
| Профили | ✅ profile_apply, profile_remove, profile_create, profile_update, profile_delete, profile_templates, profile_from_template, profile_export, profile_export_file, profile_import | ✅ profile.active, profile.apply, profile.create, profile.delete, profile.list, profile.remove, profile.template, profile.update | ➕ Linux: active/list; ➕ Windows: from_template/export_file/import — «добавить в Linux?» (решение фазы 6) |
| Health/проверки | ✅ health_check, check_target | ✅ checks.add, checks.delete, checks.list, checks.run, checks.update, health.get | ⚠️ у Linux каталог проверок, у Windows — фиксированные; check_target ↔ checks.run? |
| Маршруты | ➖ | ✅ route.set, route.unset, route.audit, route.audit_apply | ➕ только Linux; аудит маршрутов — фича omarchy; решить: экспортировать в Windows-ядро (фаза 4) |
| Обновления | ✅ install_components, components_status, components_check, components_update, components_ensure, set_auto_update_components, updates_check, update_all, update_zapret, update_app, check_app_update | ✅ updates.auto, updates.check, updates.get, updates.update_all, updates.update_component, ➕ app.uninstall, app.uninstall_plan | ⚠️ granularity: components_* ↔ updates.update_component; ➕ Linux: uninstall_plan; ➕ Windows: set_auto_update_components (миграция — PLAN.md §11) |
| Настройки/внешний вид | ✅ set_theme, set_autostart, set_quiet, export_settings, import_settings | ✅ theme.set, quiet.set, transfer.export, transfer.import, ➕ config.json | ➕ Windows: set_autostart (на Linux — systemd-таймеры, не действие); ➕ Linux: config.json (чтение) |
| Мастер | ✅ wizard_install, wizard_test, wizard_finish, wizard_skip, wizard_next, wizard_back, wizard_install_all, wizard_vpn_save, wizard_transfer, wizard_transfer_status, wizard_reset | ✅ wizard.status, wizard.next, wizard.back, wizard.skip, wizard.finish, wizard.reset, wizard.quick_setup, wizard.vpn_setup, wizard.test, wizard.dpi_install, wizard.dpi_plan, wizard.dpi_prepare | ⚠️ wizard_vpn_save ↔ wizard.vpn_setup; ➕ Linux: quick_setup, dpi_*; ➕ Windows: transfer/transfer_status/install_all |
| Задачи | ✅ (JOB_ACTIONS — 14 фоновых: sweep_strategies, health_check, check_target, install_components, components_*, update_*, zapret_recheck, wizard_install/test/install_all, check_app_update) | ✅ jobs.list, job.status, job.cancel | ⚠️ Windows скрывает фоновость за тем же именем; контракт должен явно маркировать job-действия |
| Паника | ✅ disable_all | ✅ panic.disable_all | ⚠️ disable_all ↔ panic.disable_all — унифицировать имя |
| События | ➖ | ✅ events.watch | ➕ только Linux (поток событий UI); Windows-мост in-process покрывает push иначе |
| Диагностика | ➖ | ✅ diagnose.get | ➕ только Linux |
| Guard/надзиратель | ➖ | ✅ guard.tick | ➕ только Linux (supervisor); Windows-эквивалент — guard.py внутри приложения |
| Autoheal/восстановление | ➖ | ✅ autoheal.set, local_recovery.set | ➕ только Linux |
| Статус/снимок | ➖ (снимок собирает UI) | ✅ status.get, status.snapshot | ➕Windows: явное действие снимка по контракту — кандидат |

## 3. Расхождения и решения (6B, D-053)

Решение фазы 6: контракт фиксирует **эквивалентности и кандидатов**;
внедрение изменений в приложения — отдельный шаг (решение владельца о
сроках; фаза 6 — документ контракта, не правки приложений).

**Эквивалентности (считаем одно действие на разных именах):**

| Канон (семейство) | tray | omarchy |
|---|---|---|
| panic | `disable_all` | `panic.disable_all` |
| VPN управление | `proxy_connect`/`proxy_disconnect`/`proxy_restart`/`select_server`/`connect_best` | `vpn.on`/`vpn.off`/`vpn.restart`/`vpn.select`/`vpn.best` |
| сценарий новичка | `scenario_apply`/`scenario_preview` | `preset.apply`/`preset.state` |
| zapret вкл/выкл | `zapret_set`/`zapret_start`/`zapret_stop`/`zapret_restart` | `zapret.set`/`zapret.start`/`zapret.stop`/`zapret.restart` |
| стратегия zapret | `set_strategy` (файл) + `sweep_strategies` (перебор) | `zapret.set` (значение) + `zapret.rescan` |
| TG-WS proxy | `telegram_mode`/`telegram_config` | `tgws.*` + `telegram.mode`/`telegram.config` |
| компоненты | `install_components`/`components_*` | `updates.update_component`/`updates.update_all` |
| снимок состояния | (UI собирает из снимков методов) | `status.get`/`status.snapshot` |

**Кандидаты «что добавить куда»** (зафиксированы; внедрение — отдельный
шаг по решению владельца):

- **В Windows-контракт**: `route.audit*` (аудит маршрутов — сильная
  сторона omarchy), checks-каталог (гибкость проверок), `status.snapshot`
  явным действием, `telegram.secret` (если API-вход появится и на Windows).
- **В Linux-контракт**: `vpn_import`/`vpn_save`/`vpn_clear`/
  `vpn_subscription_refresh` (импорт ссылок — функционал есть в обоих
  проектах, у Linux действия нет), `profile_from_template`/`import`/
  `export_file`, `set_auto_update_components` (или общее имя для
  настройки автообновления с миграцией PLAN.md §11).
- **Не унифицируются** (PLAN §16): TUN/droute/системный прокси — только
  Windows; `events.watch`/`guard.tick`/`diagnose.get`/`autoheal.*`/
  `local_recovery.*` — только Linux (механики платформ различаются).

## 4. Схема снимка (финал, 6B)

```json
{
  "schema_version": 1,
  "level": "ok|degraded|down",
  "services": {"xray": "...", "zapret": "...", "tgws": "...", "tun": "..."},
  "proxy": {"system": "...", "youtube_via": "...", "discord_via": "..."},
  "tunnel": {"enabled": false, "mode": "..."},
  "routes": {"mode": "...", "audit": "..."},
  "updates": {"program": "...", "components": "...", "partial": false},
  "history": {"last_action": "..."},
  "telegram_via": "tgws|xray|off"
}
```

Поля `services`/`proxy`/`tunnel`/`routes`/`updates`/`history` — аддитивно;
состав каждого блока фиксируется в фазе 4–5 вместе с адаптерами.

**Политика версий снимка (правка issue #1 P2, зафиксирована здесь):**
`schema_version` — целое ≥ 1; расширения — **только аддитивные поля**
(старый потребитель новые игнорирует; удаление/переименование полей —
breaking, требует подъёма `schema_version` и записи в CHANGELOG ядра).
Состав блоков: services — платформы 5B/5C (Services/DpiBypass/Tun/
SystemProxy/Processes); proxy/tunnel/routes/updates/history — домен 4A–4E;
`telegram_via` — пример аддитивного расширения (к `tg_path`).

## 5. Таблица действий (финал, 6B)

Общие формы ответа (колонка «ответ» — только payload):

* **tray**: конверт `{"accepted", "job", "error"}` (+ payload-ключи из
  белого списка `_normalise`: reason/result/steps/warnings/preview/value/
  restarted/version/…); неизвестное действие — `accepted: false`.
* **omarchy**: результат-словарь метода; ошибка — JSON-RPC error
  (`invalid_params`/`method_not_found`/…); отказ прав (`needs_privileges`)
  — обычный ответ, не исключение.
* **job** (колонка): действие возвращается как фоновая задача (tray —
  `JOB_ACTIONS` за тем же именем; omarchy — `jobs.submit`).
* Аргументы — ключи запроса (каркас `tools/contract_table.py`, сверено с
  исходниками); «—» аргументов нет.

### 5.1 tray — 71 действие (`api.py` ACTIONS/_handlers)

| действие | аргументы | ответ (payload) | побочные эффекты | job |
|---|---|---|---|---|
| `proxy_connect` | — | accepted/job | системный прокси вкл (реестр HKCU) + xray | |
| `proxy_disconnect` | — | accepted/job | системный прокси выкл (свой, бэкап чужих) + xray | |
| `proxy_restart` | — | accepted/job | перезапуск xray | |
| `select_server` | name, server | accepted/result | выбор сервера + перезапуск xray | |
| `pick_best_server` | — | accepted/result (server) | подбор лучшего сервера (пробы, сеть) | |
| `connect_best` | — | accepted/result (server, running, pending) | подбор + ожидание реального подключения | |
| `zapret_start` | — | accepted/job | служба zapret2/zapret1 start | |
| `zapret_stop` | — | accepted/job | служба zapret stop | |
| `zapret_restart` | — | accepted/job | служба zapret restart | |
| `zapret_set` | enabled, value | accepted | zapret вкл/выкл + конфиг | |
| `set_strategy` | name, strategy | accepted/result | файл стратегии zapret (`utils\*.enabled`) + разбор .bat (subprocess) | |
| `sweep_strategies` | — | job | перебор стратегий (пробы, сеть) | да |
| `tun_set` | enabled, value | accepted | TUN (tun2socks) вкл/выкл | |
| `droute_set` | enabled, value | accepted | служба droute вкл/выкл | |
| `telegram_mode` | mode | accepted | маршрут Telegram (xray API / tg-ws) + перезапуск | |
| `telegram_config` | — | accepted/value | готовые значения Telegram (чтение моста; секрет — в ответе намеренно, для пользователя, не в снимок/журнал) | |
| `set_youtube_via_vpn` | enabled, value | accepted | конфиг + перегенерация конфига xray | |
| `set_system_proxy` | enabled, value | accepted/ok/error/port/running | реестровый прокси (свой/бэкап чужих) | |
| `set_discord_via` | discord_via, value | accepted | конфиг (маршрут Discord: zapret/vpn) | |
| `scenario_apply` | id/scenario | accepted/job/steps/warnings | сценарий новичка (4K): файлы zapret + перезапуск | |
| `scenario_preview` | id/scenario | preview/steps/warnings | примерка сценария (без записи) | |
| `profile_apply` | id, profile, source | accepted/job/steps/warnings | профиль: `custom_profiles` + маршруты + перезапуск | |
| `profile_remove` | id, profile, source | accepted/job/steps/warnings | удаление профиля + маршруты + перезапуск | |
| `profile_create` | profile/data (или плоские поля) | accepted/errors/warnings | создание своего профиля (конфиг) | |
| `profile_update` | id, profile | accepted/errors | правка профиля (конфиг) | |
| `profile_delete` | id, profile | accepted/errors | удаление профиля (конфиг) | |
| `profile_templates` | — | templates | каталог шаблонов (чтение) | |
| `profile_from_template` | id, template | accepted/errors/warnings | создание из шаблона (конфиг) | |
| `profile_export` | id, profile | profile (JSON) | экспорт профиля (JSON-строка) | |
| `profile_export_file` | id, profile | path | экспорт файла в «Загрузки» | |
| `profile_import` | text | accepted/errors | разбор вставки + добавление профиля | |
| `health_check` | — | job/items/verdict | health-пробы (сеть) | да |
| `check_target` | target, timeout, url | job/ok/error | одна живая проба (сеть) | да |
| `install_components` | components | job/components/ok/error | установка по манифесту (сеть, UAC) | да |
| `components_status` | — | status | снимок компонентов (кэш тегов/диск, без сети) | |
| `components_check` | — | job | проверка релизов GitHub (сеть) | да |
| `components_update` | target/id | job/results/ok | обновление компонента/всех (сеть, UAC) | да |
| `components_ensure` | — | job/results/id/ok | доустановка отсутствующего (сеть) | да |
| `set_auto_update_components` | enabled, value | accepted | флаг автообновления компонентов (конфиг) | |
| `updates_check` | — | updates | проверка обновления программы (сеть/кэш) | |
| `update_all` | — | job | обновить всё (сеть, UAC) | да |
| `update_zapret` | — | job/ok/dir/strategy | обновить zapret (сеть, UAC) | да |
| `zapret_recheck` | — | job | перепроверка zapret | да |
| `set_theme` | mode/theme | accepted | тема (конфиг) | |
| `set_autostart` | enabled, value | accepted | автозапуск (реестр) | |
| `set_quiet` | enabled, value | accepted | тихий режим (конфиг) | |
| `export_settings` | include_secrets | ok/path/error | экспорт настроек (файл; секреты — только по явному запросу, маскирование) | |
| `import_settings` | path | accepted | импорт настроек (файл) | |
| `wizard_install` | — | job/ok/error/results/core/exe/dir/strategy/tgws/zapret/zapret_core/update_available/running/message | шаг установки мастера (сеть, UAC) | да |
| `wizard_test` | — | job | шаг «Проверка»: пробы (сеть), шаг не двигается | да |
| `wizard_finish` | autostart | accepted | завершение мастера + автозапуск | |
| `wizard_skip` | step | accepted | пропуск шага | |
| `wizard_next` | step | accepted | переход вперёд без установки | |
| `wizard_back` | — | accepted | возврат назад | |
| `wizard_install_all` | — | job/results/id/ok/action | шаг компонентов: доставить + обновить (сеть, UAC) | да |
| `wizard_vpn_save` | text | accepted/error/kind/links/servers/subscription/warnings | разбор вставки VPN + сохранение (конфиг) | |
| `wizard_transfer` | mode | accepted | шаг переноса: копирование из прежней установки | |
| `wizard_transfer_status` | — | xray_links/xray_subscription/zapret_dir | статус переноса (чтение) | |
| `wizard_reset` | — | accepted | сброс мастера к первому шагу | |
| `relaunch_elevated` | — | accepted/script | перезапуск с повышением (UAC, subprocess) | |
| `set_youtube_ws` | mode, zapret_dir | accepted/value | режим YouTube WS: файл zapret + конфиг | |
| `set_game_filter` | mode, tcp, udp, zapret_dir | accepted | игровой фильтр: файл zapret + конфиг | |
| `update_app` | — | ok/reason/version | обновление собранной программы (`update.ps1`, выход) | |
| `check_app_update` | — | job/error | проверка релиза программы (сеть) | да |
| `disable_all` | — | ok/results/internet_direct/id/title | panic: снять все обходы + проба прямого интернета | |
| `uninstall` | include_data | ok/error | удаление программы (скрипт с UAC) | |
| `vpn_import` | text | ok/kind/links/servers/subscription/warnings | разбор вставки без сети (URL/ссылки/JSON/base64) | |
| `vpn_save` | subscription, links | accepted/kind/subscription/xray_links/xray_subscription | сохранение подписки/ссылок (конфиг) | |
| `vpn_servers` | — | servers/subscription/xray_subscription/host/name/port/protocol | серверы из ссылок/кэша (без сети) | |
| `vpn_clear` | — | accepted | убрать подписку/свои ссылки (конфиг) | |
| `vpn_subscription_refresh` | — | xray_subscription/subscription_state/subscription_at | перекачать подписку (сеть) + кэш узлов | |

### 5.2 omarchy — 85 методов (`api.py` диспетч)

| метод | аргументы | ответ (результат) | побочные эффекты | job |
|---|---|---|---|---|
| `app.uninstall` | — | результат/UAC | удаление программы (каталог настроек под локом) | |
| `app.uninstall_plan` | — | план | план удаления (чтение) | |
| `autoconnect.set` | value | результат | флаг автозапуска (настройки) | |
| `autoheal.set` | value | результат | флаг автолечения (настройки) | |
| `checks.add` | проверка | результат | каталог проверок (запись настроек под локом) | |
| `checks.delete` | id | результат | удаление проверки (настройки) | |
| `checks.list` | — | список | каталог проверок (чтение) | |
| `checks.run` | ids | результаты проб | пробы проверок (сеть) | |
| `checks.update` | проверка | результат | правка проверки (настройки) | |
| `diagnose.get` | — | диагностика | диагностика системы (чтение) | |
| `discord.via` | value | результат | маршрут Discord (настройки) | |
| `events.watch` | — | поток событий | поток событий UI (NDJSON) | |
| `guard.tick` | — | тик | тик надзирателя (службы/система) | |
| `health.get` | — | health | health-пробы (сеть) | |
| `history.get` | — | история | история действий (чтение) | |
| `job.cancel` | id/job_id | результат | отмена задачи | |
| `job.status` | id | статус | статус задачи (чтение) | |
| `jobs.list` | — | список | список задач (чтение) | |
| `local_recovery.set` | value | результат | флаг локального восстановления (настройки) | |
| `panic.disable_all` | — | результат | panic: снять все обходы + проба (настройки под локом) | |
| `preset.apply` | id | cfg/changed/warnings | сценарий (единый контракт 5G): настройки + `scenario_snapshot` | |
| `preset.state` | — | id/changed/manual/values | состояние сценария (чтение) | |
| `profile.active` | — | активный профиль | активный профиль (чтение) | |
| `profile.apply` | профиль | результат/pending_apply | применение профиля (CLI + настройки) | |
| `profile.create` | профиль | результат | создание профиля (настройки под локом) | |
| `profile.delete` | профиль | результат/pending_apply | удаление профиля (CLI + настройки) | |
| `profile.list` | — | список | список профилей (чтение) | |
| `profile.remove` | профиль | результат/pending_apply | снятие профиля (CLI + настройки) | |
| `profile.template` | id, template | результат | шаблон профиля | |
| `profile.update` | профиль | результат | правка профиля (настройки) | |
| `quiet.set` | value | результат | флаг тихого режима (настройки) | |
| `refilter.on` | — | результат | Re:filter вкл (actions, служба) | |
| `refilter.off` | — | результат | Re:filter выкл (actions, служба) | |
| `refilter.update` | — | результат | обновление Re:filter (actions, сеть) | |
| `route.audit` | — | аудит | аудит маршрутов (чтение) | |
| `route.audit_apply` | — | результат | применение аудита маршрутов (настройки) | |
| `route.set` | domain/path, via | результат | правило маршрута (настройки/маршруты) | |
| `route.unset` | domain | результат | снятие правила маршрута (настройки) | |
| `status.get` | — | снимок | статус (чтение) | |
| `status.snapshot` | — | снимок (`schema_version`) | полный снимок состояния (чтение) | |
| `telegram.config` | — | результат | конфиг Telegram (настройки) | |
| `telegram.mode` | mode/value | результат | режим Telegram (настройки + actions) | |
| `telegram.secret` | — | секрет (маскирование) | API-вход Telegram (127.0.0.1:10810, fail-closed) | |
| `theme.set` | value | результат | тема (настройки) | |
| `tgws.start` | — | результат | служба tg-ws-proxy start (`systemctl --user`) | |
| `tgws.stop` | — | результат | служба tg-ws-proxy stop | |
| `tgws.restart` | — | результат | служба tg-ws-proxy restart | |
| `transfer.export` | include_secrets | экспорт | экспорт настроек (секреты — по явному запросу) | |
| `transfer.import` | импорт | результат/pending_apply/changed_keys | импорт настроек (маршруты + перезапуск под локами) | |
| `updates.auto` | value | результат | флаг автообновления (настройки) | |
| `updates.check` | — | проверка | проверка обновлений (GitHub, сеть) | |
| `updates.get` | — | кэш | кэш проверок обновлений (чтение) | |
| `updates.update_all` | — | результат | обновить всё (сеть; публикация после изменения) | |
| `updates.update_component` | component/name | результат | обновить компонент (сеть; публикация после изменения) | |
| `vpn.best` | — | задача | подбор лучшего сервера (пробы, сеть) | да |
| `vpn.mode` | mode/value | результат | режим tun/proxy (настройки + перезапуск) | |
| `vpn.nodes` | profile_index | узлы | узлы профиля (чтение) | |
| `vpn.off` | — | результат | sing-box stop (systemd) | |
| `vpn.on` | — | результат | sing-box start (systemd) | |
| `vpn.probe` | profile_index | задача | проба узла (сеть) | да |
| `vpn.profiles` | — | профили | профили VPN (чтение) | |
| `vpn.restart` | — | результат | sing-box restart (systemd) | |
| `vpn.select` | profile_index/node_index | результат | выбор сервера (настройки + перезапуск) | |
| `vpn.strict` | strict/value | результат | строгая маршрутизация (настройки) | |
| `vpn.subscription.get` | — | подписка | подписка (чтение) | |
| `vpn.subscription.set` | url | результат | установка подписки (сеть, скачивание) | |
| `wizard.back` | — | состояние | мастер: назад (FSM ядро, 4H) | |
| `wizard.dpi_install` | — | результат | установка DPI (сеть) | |
| `wizard.dpi_plan` | — | план | план DPI (чтение, без сети) | |
| `wizard.dpi_prepare` | — | результат | подготовка DPI | |
| `wizard.finish` | — | отчёт | завершение мастера (state) | |
| `wizard.later` | seconds | состояние | отсрочка мастера (state) | |
| `wizard.next` | — | состояние | мастер: вперёд (FSM ядро) | |
| `wizard.quick_setup` | — | steps/wizard | быстрая настройка: подписка → сценарий → VPN → автозапуск | |
| `wizard.reset` | — | состояние | сброс мастера (state) | |
| `wizard.skip` | — | состояние | пропуск шага (FSM ядро) | |
| `wizard.status` | — | состояние | статус мастера (чтение) | |
| `wizard.test` | — | результат | тест мастера (пробы, actions) | |
| `wizard.vpn_setup` | — | steps/wizard | настройка VPN-шага мастера | |
| `youtube.via_vpn` | value | результат | флаг YouTube через VPN (настройки) | |
| `zapret.rescan` | — | результат | пересканирование zapret (actions) | |
| `zapret.restart` | — | результат | служба zapret restart (actions) | |
| `zapret.set` | значение | результат | zapret вкл/выкл (actions) | |
| `zapret.start` | — | результат | служба zapret start (actions) | |
| `zapret.stop` | — | результат | служба zapret stop (actions) | |