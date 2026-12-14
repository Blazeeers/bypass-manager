# Установка bypass-manager с нуля (фаза 6, подшаг 6D)

Пошаговая установка для обеих ОС. Агент по этому плану работает только в
read-only части («что сделано, какой шаг следующий» — `setup-plan`);
команды с изменениями — уровень `needs_confirmation` (согласие человека).

Источники истины: `apps/bypass-omarchy/install.sh` (usage: `-h/--help`,
`--plugin-only`), `apps/bypass-tray/install.bat`/`setup.bat`/`build.bat`,
`src/bypass_manager/manifest/components.json` (версии/хеши компонентов),
`docs/RELEASE.md` (релизы ядра).

## Linux (bypass-omarchy)

### 1. Система

* Omarchy (или совместимая система с `systemctl --user`, bash, curl,
  python3); для TUN — `getcap` (libcap) и права на tun-устройство.
* Ядро монорепо доступно (установка из дерева монорепо; архивный
  бутстрап с sha256 — пункт C2, `docs/RELEASE.md`).

### 2. Установка

```bash
cd apps/bypass-omarchy
./install.sh                # полная: бинари, CLI, агент, панель, zapret-скрипты, ядро
./install.sh --plugin-only  # только QML-панель в $PLUGIN_DIR
```

Что происходит (порядок из install.sh):
1. каталоги `~/.config/omavpn`, `~/.local/state/omavpn`, `~/.cache/omavpn`;
2. бинари (xray и компоненты — по манифесту, хеши сверяются);
3. ядро `bypass-manager` в `~/.local/lib/bypass_manager` (staging +
   атомарная подмена; вне монорепо ядра нет — предупреждение, установка
   не ломается);
4. CLI `omavpn`, агент `omavpn-agent` (+ `omavpn-agent.service`),
   `omavpnctl`, guard, updater;
5. zapret-скрипты (мигратор zapret2);
6. QML-панель (shell-plugin) — если не `--plugin-only`.

### 3. Настройка (порядок сценария)

1. **Подписка**: `omavpnctl`/панель → `vpn.subscription.set` (url) —
   или свои ссылки (`vpn.nodes`/профили).
2. **Сценарий (пресет)**: `preset.apply` (единый контракт 5G:
   routing_mode/youtube_via_vpn/blocked_list_enabled/discord_via +
   снимок); состояние — `preset.state`.
3. **Профиль/сервер**: `profile.list`/`profile.apply`/`vpn.select`.
4. **VPN**: `vpn.on` (sing-box; systemd --user) — `vpn.on`/`vpn.mode`
   (tun/proxy)/`vpn.strict`.
5. **Обход DPI**: zapret (`zapret.start`/`zapret.set`), Re:filter
   (`refilter.on`), tg-ws-proxy (`tgws.start`, режим Telegram).
6. **Проверки**: `health.get`/`checks.run` (пробы), `status.snapshot`
   (снимок с `schema_version`).

### 4. Автозапуск и восстановление

* `autoconnect.set` (автозапуск VPN), `quiet.set`, `autoheal.set`/
  `local_recovery.set` (лечение/восстановление).
* Мастер первого запуска: `wizard.status` → шаги (quick_setup:
  подписка → сценарий → VPN → автозапуск).

## Windows (bypass-tray)

### 1. Система

* Windows 10/11; Python 3.10+ в PATH (для сборки из монорепо) —
  `install.bat` проверяет и ставит venv сам.
* Права администратора нужны для UAC-действий (службы, реестр,
  установка компонентов) — запрос по мере надобности.

### 2. Установка (монорепо)

```bat
cd apps\bypass-tray
install.bat    :: venv + requirements + pip install -e . + запуск
setup.bat      :: подготовка окружения
build.bat      :: сборка (PyInstaller — ядро+манифест в обвязке, issue #2)
run.bat        :: запуск собранного
```

Ядро `bypass_manager` ставится из корня монорепо (pip install корня —
`build.bat`/спека PyInstaller: manifest в datas, bypass_manager в
pathex+hiddenimports).

### 3. Первый запуск — мастер (8 шагов)

`wizard.status` → шаги: transfer (перенос из прежней установки) →
components (установка по манифесту: xray, zapret2, tg-ws-proxy —
`install_components`, UAC) → vpn (вставка ссылок/подписки —
`wizard_vpn_save`) → telegram → profiles → strategy (подбор стратегии —
`set_strategy`/`sweep_strategies`, пропустить нельзя) → verify
(`wizard_test`) → autostart (`wizard_finish`).

### 4. Повседневная настройка

* Сценарии новичка: `scenario_apply`/`scenario_preview` (файлы zapret +
  перезапуск служб); пресеты маршрутизации — первый слой (`apply`/
  `active` — единый контракт 5G, через UI-чипы).
* Компоненты/обновления: `components_status`/`components_check`/
  `components_update`/`update_all` (UAC); автообновление —
  `set_auto_update_components`.
* Проверки: `health_check`/`check_target` (пробы, job).

## Что делать агенту

1. Собрать отчёт/план (read-only): `omavpnctl report` / `setup-plan`
   (omarchy); снимки статуса (tray).
2. Сопоставить с планом выше: «что сделано, какой шаг следующий».
3. Предложить следующий шаг как `suggestion` (action/command/why/
   impact/needs_confirmation/reversible) — выполнять только после
   явного согласия человека.