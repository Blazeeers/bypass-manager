# CONTRACT.md — контракт API ядра (черновик, фаза 0)

Статус: **черновик**. Полная таблица «действие → аргументы → ответ →
побочные эффекты» — фаза 6 (PLAN.md §9); здесь — свод имён из обоих
проектов, маппинг групп и расхождения («что добавить куда»), чтобы
обсуждение шло от фактов, а не от догадок.

Источники (09.12.2026):

- Windows: `bypass-tray/src/bypass_tray/api.py` — `ACTIONS` (71 действие,
  из них `JOB_ACTIONS` — 14 фоновых);
- Linux: `bypass-release-4111/lib/omavpn_core/api.py` — 82 метода
  JSON-RPC, транспорт — unix-сокет агента.

Числа сняты скриптом по исходникам 09.12.2026 (bypass-tray master,
bypass-omarchy 4.0.11.1).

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

## 3. Что добавить куда (предварительно, решение — фаза 6)

- **В Windows-контракт**: route.audit* (аудит маршрутов — сильная сторона
  omarchy), checks-каталог (гибкость проверок), status.snapshot явным
  действием, telegram.secret (если API-вход появится и на Windows).
- **В Linux-контракт**: vpn_import/vpn_save/vpn_clear/vpn_subscription_refresh
  (импорт ссылок — есть в обоих проектах по funcionalу, у Linux действия
  нет), profile_from_template/import/export_file, set_auto_update_components
  (или общее имя для настройки автообновления с миграцией PLAN.md §11).
- **Унифицировать имена**: disable_all ↔ panic.disable_all; proxy_* ↔ vpn.*;
  scenario_* ↔ preset.*; zapret_set ↔ set_strategy (развести: «включить
  zapret с стратегией» — одно действие или два?).

## 4. Схема снимка (черновик полей)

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