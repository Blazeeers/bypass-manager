# Реестр требований (карточка A03, первый проход)

Дата: 14.12.2026. Источник истины для строк и статусов —
[go/contracts/parity.tsv](../go/contracts/parity.tsv) (168 строк); здесь —
структурированная инвентаризация, схема ID и результаты сверки.

## Схема ID

| Префикс | Что описывает | Пример |
|---|---|---|
| IPC-* | метод публичного API демона | IPC-CORE-HELLO |
| CLI-OMAVPN-* | команда CLI omavpn (Linux) | CLI-OMAVPN-ON |
| TRAY-* | действие панели tray (Windows) | TRAY-PROXY-CONNECT |
| EVT-* | тема события IPC | EVT-JOB-FINISHED |
| FMT-* | формат данных | FMT-VLESS |
| SYS-* | инсталляционный системный компонент | SYS-OMAVPN-AGENT |
| BG-* | фоновый сценарий | BG-GUARD |
| SCEN-* | пользовательский сценарий | SCEN-CONNECT |

## 1. Публичный API демона (IPC)

Реестр-источник: `contracts/ipc/v1/registry.json` (зеркало
`src/bypass_manager/daemon/registry.py`; актуальность подтверждена
`tools/gen_ipc_registry.py --check` в A02). 29 методов: 22 core + 7 updater.
Возможности: state.read, events, jobs, settings, profiles, connection.read,
connection.select, connection.control, checks, panic, update.

core: core.hello, core.health, state.get, events.subscribe, jobs.list,
jobs.get, jobs.cancel, operations.get, settings.get, settings.patch,
profiles.list, profiles.apply, connection.nodes, connection.select,
connection.start, connection.stop, connection.restart, checks.run,
panic.disable_all, core.prepare_update, core.abort_update, core.commit_update.

updater (отдельный процесс, свой канал): updater.hello, updater.status,
updater.check, updater.install, updater.rollback, updater.policy.get,
updater.policy.set.

Известное ограничение эталона: `connection.control`/`checks`/`panic`
отвечают FEATURE_UNAVAILABLE — системные адаптеры демона не подключены
(README, аудит c2dbaa8 D05). В Go-реализации готовность определяется
платформой (карточки H).

## 2. CLI omavpn (Linux, apps/bypass-omarchy)

Верхний уровень (18): update, profiles, nodes, status, on, off, restart,
toggle, check, logs, probe, best, heal, profile, node, mode, strict, reset.

Вложенные (16): refilter {status, on, off, update}; subscription {get, set};
route {list, set, unset}; youtube {check, proxy, direct}; telegram {status,
auto, direct, proxy}.

Смежные команды: omavpnctl, omavpn-agent, omavpn-guard, omavpn-updater,
omavpn-net-rebuild, omavpn-zapret2-install, manifest-read.py, bypass-status
(бинарь плагина панели). Детализация omavpnctl/агента — дочерний проход
A03.cli-deep (открыт).

## 3. Действия панели tray (Windows, apps/bypass-tray)

Реестр-источник: `ACTIONS` в `src/bypass_tray/api.py` (71 действие) +
`JOB_ACTIONS` (14 выполняются фоновой задачей): sweep_strategies,
health_check, check_target, install_components, components_check,
components_update, components_ensure, update_all, update_zapret,
zapret_recheck, wizard_install, wizard_test, wizard_install_all,
check_app_update.

Группы: соединение (proxy_connect/disconnect/restart, select_server,
pick_best_server, connect_best); zapret (zapret_start/stop/restart/set,
zapret_recheck); маршрутизация (set_strategy, sweep_strategies, tun_set,
droute_set, set_youtube_via_vpn, set_system_proxy, set_discord_via,
set_youtube_ws, set_game_filter, scenario_apply/preview); профили
(profile_apply/remove/create/update/delete, profile_templates,
profile_from_template, profile_export/export_file, profile_import);
компоненты и обновления (install_components, components_*, updates_check,
update_all, update_zapret, set_auto_update_components, update_app,
check_app_update); настройки (set_theme, set_autostart, set_quiet,
export_settings, import_settings); мастер (wizard_*); системное
(relaunch_elevated, disable_all, uninstall); VPN-импорт (vpn_import,
vpn_save, vpn_servers, vpn_clear, vpn_subscription_refresh); Telegram
(telegram_mode, telegram_config).

Меню трея (pystray) — отдельный проход A03.tray-menu (открыт).

## 4. События IPC

Темы, публикуемые демоном: job.finished (daemon/jobs.py),
update.committed, update.resume_failed, update.aborted
(daemon/update_guard.py). Ограничения: очередь 256 на подписчика, буфер
1024, RESYNC_REQUIRED при пропуске или чужом instance_id.

## 5. Форматы данных

Ссылки: VLESS, VMess, Trojan, SS, SOCKS (core/domain/links/). Подписка
(core/services/subcache.py). Перенос настроек: импорт/экспорт
(core/domain/transfer.py). Конфигурация Xray (core/domain/xraygeneration.py,
xrayconfig.py). Секреты: FileSecretsStore (core/domain/secrets.py).
Манифест компонентов (manifest/components.json). Настройки JSON
(ключи — дочерний проход A03.settings, открыт).

## 6. Системные компоненты и фоновые сценарии

Инсталляционные артефакты (SYS): omavpn-agent.service, 49-omavpn.rules
(polkit), 95-omavpn-net, omavpn-net-rebuild.service, omavpn-net-sleep,
плагин панели (PanelV4.qml + manifest.json), tray autostart, tray
scheduled_task.

Фоновые сценарии (BG): guard (эскалация переключения с бэкоффами),
healthprobe, zapret2, tgwsproxy, политика обновлятора.

## 7. Пользовательские сценарии

SCEN-CONNECT, SCEN-DISCONNECT, SCEN-SUBSCRIPTION, SCEN-PANIC,
SCEN-UPDATE, SCEN-MIGRATE, SCEN-WIZARD. Детализация шагов и ожидаемых
эффектов — в фазах E (совместимость) и H (системные интеграции).

## 8. Сверка вызовов и регистраций (A03.3)

1. **IPC-реестр ↔ registry.json**: зеркало подтверждено валидатором CI
   (gen_ipc_registry --check, A02). Неизвестных методов в вызовах не найдено.
2. **Клиенты ↔ API**: tray и omarchy импортируют ядро напрямую, НЕ через
   IPC (известное ограничение Q04, README). Потребители IPC-API —
   packages/ipc-client (0.1.0) и координация обновлятора. Для Go-миграции
   это означает: переход клиентов на публичный API — фаза J.
3. **Только из CLI**: команды omavpn/omavpnctl — владелец apps/bypass-omarchy
   (Linux); tray-панель — apps/bypass-tray (Windows). Пересечений нет:
   у каждого клиента свой интерфейс, общее — ядро.
4. **Пропуски по ОС**: Linux-сьют omarchy не запускается на Windows
   (fcntl, unix-сокеты — A02); системные адаптеры connection.*/checks/panic
   в эталоне отключены (FEATURE_UNAVAILABLE) — в Go готовность по H02/H03.

## 9. Дочерние проходы (выполнены 14.12.2026)

### A03.settings — ключи настроек

- **tray** (`DEFAULTS`, config.py:411): 50 ключей — zapret_dir, zapret_bat,
  youtube_ws_mode, game_filter_mode/tcp/udp, tgws_exe/port, telegram_mode,
  tgws_manual_off, refresh_seconds, update_check_hours, theme_mode,
  xray_subscription/links/exe/port/stats_port/system_proxy, routing_mode,
  xray_extra_domains, xray_direct_domains, xray_stream_fallback, quiet_icon,
  guard_enabled, auto_update_components, guard_minutes, health_minutes,
  route_audit_minutes, autoconnect, youtube_via_vpn, discord_via,
  discord_switch_on_zapret, droute_branch/enabled/game_enabled/socks_port,
  game_exe, activity_hours, blocked_list_enabled, health_items,
  profile_routes, profiles, scenario_id, scenario_snapshot,
  tun_bypass_subnets, tun_dns, tun_enabled, tun_engine, ui_engine.
  Устаревшие ключи мигрируют при чтении (theme→theme_mode,
  xray_extra_domains/xray_direct_domains→xray_routes).
- **omarchy** (`DEFAULT_SETTINGS`, config.py:58, SETTINGS_SCHEMA=2): 21 ключ —
  desired_mode (on/off/auto), autoconnect, autoheal, local_recovery, quiet,
  theme, youtube_via_vpn, discord_via (zapret/vpn), health_checks, profiles,
  profile_index, node_index, mode (tun/proxy), strict_route, stack
  (gvisor/system), mtu (1280–8999, default 1500), update_check_hours,
  blocked_list_enabled, routing_mode (normal/all), scenario_snapshot, schema.
  LEGACY_KEYS (refilter, refilter_enabled) мигрируют в blocked_list_enabled.
- **ядро/демон** (daemon/state.py): config {settings: словарь ключей,
  connection {selected, mode, desired}, config_rev}, catalog {nodes,
  catalog_rev}. patch_settings — произвольные ключи, ревизия +1 на правку,
  запись на диск до публикации в памяти (D08); apply_profile раскрывает
  settings профиля в ключи (D07).

### A03.tray-menu — меню трея (app.py build_menu)

Статус-подписи (zapret, tg-ws-proxy, Прокси Xray, TUN); Открыть панель;
Настройки…; TUN вкл/выкл; подменю zapret (запуск/остановка или служба);
подменю стратегий (radio по bat); подбор лучшей стратегии (перебор,
подтверждение при запущенном Discord); Проверить всё; Аудит маршрутов;
Прокси Xray подключить/отключить; подменю Telegram (xray/tgws radio);
tg-ws-proxy запустить/остановить; Обновить список серверов; Проверить
обновления; [Обновить всё]; [Обновить программу]; [Открыть страницу
релиза]; Тихая иконка; Подключаться при входе; YouTube через VPN; Выход.

### A03.omarchy-panel — плагин панели

manifest.json: io.github.blazeeers.omavpn v4.1.2, bar-widget, схема
quietBar:boolean=true. PanelV4.qml только рисует Backend.snapshot.icon
(level ok/degraded/down/off/unknown, busy, zapret.testing, vpn.selecting)
и открывает AppPanel; действия — через Backend.invoke из страниц AppPanel
(компоненты оболочки Omarchy, вне этого репозитория — за границей
инвентаризации, фиксировано как внешняя зависимость).

### A03.cli-deep — служебные команды omarchy

- **omavpnctl**: status, watch (NDJSON), action (метод API агента),
  job {list, status, cancel}, report, setup-plan, restart-agent.
- **omavpn-agent**: supervisor + JSON-RPC на unix-сокете; флаги --socket,
  --once, --refresh, --verbose, --no-status, --no-health, --no-traffic,
  --dry-run (по умолчанию), --enable-actions; лог 256 КБ с ротацией;
  systemd --user (omavpn-agent.service).
- **omavpn-updater**: state, update (only=<компонент>), note, auto-check,
  auto.
- **omavpn-guard**: bash-скрипт, systemd timer; omavpn heal с дедлайном
  перебора нод.

### A03.tray-deep — диспетчеризация действий панели

Фронт → `api.action(name, args)`; name ∈ ACTIONS (белый список, 71);
`Api._invoke` → метод `app.<name>` (getattr); JOB_ACTIONS (14) — через
`jobs.submit`; запись состояния — `_save_cfg` (app.save_config или
config.save_config) под `_cfg_lock`; ошибки — (ok, error) без выброса.
Публичный объект pywebview — PUBLIC_METHODS (15): action, attach, fix,
get_activity, get_config, get_diagnostics, get_jobs, get_profiles,
get_scenarios, get_servers, get_wizard, probe_destinations,
resample_traffic, snapshot, wizard_status.

### A03.omarchy-api — API агента omavpn (второй контур)

`omavpn_core/api.py` (~2100 строк): JSON-RPC на unix-сокете, диспетчер
`_call_impl`. ~68 методов + префиксные группы (refilter.*, tgws.*,
zapret.*) + BOOL_SETTINGS-переключатели. Семейства: status, jobs/job,
guard, events.watch, history, diagnose, vpn.* (12), profile.* (8), preset.*,
transfer.*, wizard.* (12), health, route.* (4), telegram.* (3), checks.* (5),
theme.set, discord.via, updates.* (5), panic.disable_all,
app.uninstall_plan/app.uninstall. Все строки — AGENT-* в parity.tsv.

**Вывод сверки (A03.3):** в эталоне три контура API — демон ядра
(registry.json, 29 методов), агент omavpn (~71 метод), прямые вызовы ядра
из tray (71 действие). Go-миграция сводит их к одному публичному API
(фаза G/J); соответствие методов — в parity.tsv (колонки go_location,
go_plan_task).

## 10. Открытые дочерние проходы

Нет: все дочерние проходы A03 выполнены. Родитель A03 закрывается.