# План доработки omavpn до паритета с bypass-tray

> Документ подготовлен по коду обоих репозиториев: `docs/SPEC.md` (разделы 2.1–2.20, 3–7), `docs/ARCHITECTURE.md` bypass-tray, `bin/omavpn`, `bin/bypass-status`, `bin/omavpn-guard`, `Panel.qml`, `docs/architecture.md` omavpn.

---

## 1. Резюме и рекомендуемый путь

**Главный вывод аудита:** доменную логику заново писать не нужно и нельзя. В omavpn уже есть то, чего у Windows-версии нет или что сделано слабее: маршрутизация sing-box с DNS-разветвлением (`build_singbox()`), Re:filter как локальные `.srs`, аудит маршрутов с гистерезисом и кулдаунами (`run_route_audit()`, `ROUTE_STATE_GAP` 6→48 ч), health с реальной проверкой видео YouTube через `yt-dlp` (`youtube_video_check()`), churn-метрики tg-ws-proxy. Всё это сохраняется как есть и переносится в пакет без изменения поведения.

**Меняется структура, а не логика.** Сейчас три источника правды (`settings.json`, `state.json`, pid-файлы + кэши `health.json`/`route-audit.json`/`probe.json`) и четыре конкурирующих «лекаря»: QML-таймеры `autoHealAt/autoOptimizeAt/autoAuditAt` в `Panel.qml`, `omavpn heal` (`HEAL_MIN_GAP` 600 с), `bypass-status run_health(heal_vpn=True)` (`HEAL_MIN_GAP` 2700 с / 600 с) и bash-цикл `omavpn-guard` со своими `streak/backoff`. Отсюда «двойное лечение», гонки при перезапуске Xray и невозможность объяснить, кто именно переключил сервер.

**Целевой путь:** Python-пакет `omavpn_core` (ядро уже Python: 5126 + 2875 + 1045 строк) + единый рантайм-источник `state.json` + демон `omavpn-agent` (systemd --user) с единственным FSM, который владеет всеми действиями, + QML-панель, которая только отображает снапшот и шлёт команды. Bash-надзиратель `bin/omavpn-guard` (1790 строк) переписывается на Python и сливается с `heal()` в один FSM; `zapret-autotune` остаётся внешним root-таймером (адаптер, не переписываем). UI — вариант (а), QML, без webview.

Объём: **9 фаз, ≈74 человеко-дня** без буфера (с буфером 10 % — 80). Критический путь: Ф0 → Ф1 → Ф2 → Ф3 → Ф4; Ф5/Ф6 можно вести параллельно после Ф2/Ф4.

---

## 2. Матрица паритета

Статусы: **есть** — работает и покрывает SPEC; **частично** — логика есть, но не в том слое/не покрывает подпункты; **нет** — отсутствует.

### 2.1–2.4: оболочка, панель, обновления

| № | Требование SPEC | В omavpn сейчас | Что сделать | Дни |
|---|---|---|---|---|
| 1 | 2.1 Иконка: `down/degraded/ok`, `off`, «нет данных», `busy`-модификатор, сглаживание (не чаще 60 с, ухудшение после 2–3 отчётов), `quiet_icon` | **частично**: `Panel.qml` считает `verdict`, `healthColor`, `upAny`, `tunnelBusy`; `quietBar` есть; сглаживания нет — иконка дёргается от каждого отчёта | Уровень считать в `health.level` (core), хранить в `state.health.level`; гистерезис — в `state.icon` (down после 3 отчётов, degraded после 2, улучшение сразу, не чаще 60 с); QML рисует только `state.icon` | 2 |
| 2 | 2.2 Панель: шапка с подзаголовком, карточки со скруглением, прокрутка, светлая/тёмная рамка | **частично**: секции-карточки и `settingsOpen`-страница есть, шапки-статуса нет, ширина/скролл не унифицированы | `Popup.qml` + `Header.qml` + `Card.qml`; `Flickable` на контент, шапка фиксирована; высота от `bar`/экрана | 4 |
| 3 | 2.2 VPN-карточка: щит, «сервер · прокси · аптайм», кнопка, раскрывающиеся «Регионы и серверы» (`★` лучший, `●` текущий, задержка, «Подобрать лучший», «Обновить список»), блокировка строк во время `busy` | **есть по логике** (`profiles/nodes/probe/best`, `vpn_info`, `vtBest`), **частично по UI**: список есть, задержки/`★` не везде, `busy`-лок неполный | `VpnCard.qml` + `ServerList.qml`; данные из `state.vpn.profiles/nodes/best`; клики блокировать по `state.jobs` | 2 |
| 4 | 2.2 Сервисы: 5 строк (zapret, YouTube, Discord, DeepSeek, tg-ws) с иконкой, деталью, статусом и кнопкой «Запустить/Перезапустить» | **есть**: `health_items()` + `ServiceRow`-строки в панели | `HealthList.qml` из `state.health.items`; действия `zapret_restart`, `tgws_restart` через API | 1 |
| 5 | 2.2 Обновления: «есть обновления…», «всё актуально · ЧЧ:ММ», «не проверялось», «нет ответа GitHub», кнопка «Обновить всё» | **есть**: `omavpn-updater --state-json/--update-json`, кэш 24 ч, UI-карточка | `UpdatesCard.qml` на `state.updates`; правило «неизвестная установленная версия → не считать устаревшим» проверить тестом | 1 |
| 6 | 2.2 Журнал «что виджет сделал сам» (5 записей, «пока ничего не делал») | **частично**: `omavpn-updater --note` + `guard.log`, единой ленты нет | `activity.py` → `state.activity[]` (60 записей, 2 ч окно); `ActivityList.qml` | 1 |
| 7 | 2.2 Тумблеры «Подключаться при входе», «Тихая иконка», «Автолечение» | **частично**: `autoconnect`, `quietBar` в манифесте; автолечения нет как настройки | В `settings.json` добавить `autoheal`; тумблеры в `SettingsPage.qml`; `autoconnect` исполняет агент, а не QML | 1 |
| 8 | 2.3 Меню: статусы, «Открыть панель», настройки, действия zapret, «Проверить всё», «Выход» | **частично**: клавиатурная навигация (`keyIndex/keyTab/keyActivate`) и кнопки есть; контекстного меню нет | Контекстное меню по правому клику на иконке бара (`Menu`/`Popup`) + пункты из `api.actions`; «Выход» не нужен (демон), заменить на «Перезапустить агента» | 2 |
| 9 | 2.4 Обновления компонентов (zapret, tg-ws, Xray-core), проверка 24 ч, атомарные загрузки, версия виджета | **есть**: `check_updates()`, `update_components()`, `omavpn-updater` | Оставить; перенести в `core/updater.py`; тест «битая версия → `outdated=false`» | 1 |
| 10 | 2.2 Граф трафика на главной (из web-UI Windows) | **частично**: `status()` отдаёт `rx/tx` через `iface_stats()`, истории и rates нет | `traffic.py`: сэмплер 1 Гц, EWMA, ring buffer 120 точек; `state.traffic{rate,series}`; событие `traffic`; `TrafficGraph.qml` на Canvas | 3 |
| 11 | 2.2 Вкладки, анимации, «одним кадром» как у Windows | **нет**: одна прокручиваемая страница + вторая страница настроек | `TabStrip.qml` (Repeater + индикатор) + `StackLayout`/`Loader`; `Behavior` на цвет/opacity, `NumberAnimation` на индикатор; граф — без анимации кадра | 3 |
| 12 | 2.2 Страница настроек (не Toplevel) | **частично**: есть экран с маршрутами, Re:filter, подпиской, сбросом | `pages/SettingsPage.qml`: поведение, тема, health-проверки, перенос, компоненты; переход без пересоздания окна | 3 |

### 2.5–2.10: маршрутизация, проверки, надзор

| № | Требование SPEC | В omavpn сейчас | Что сделать | Дни |
|---|---|---|---|---|
| 13 | 2.5 Сплит-туннель: YouTube/Discord напрямую под zapret, РФ/private напрямую, tg-ws напрямую, заблокированное через VPN | **есть и сильнее**: `build_singbox()` (13 правил, DNS `ru`/`remote`, `process_name`, `rule_set` Re:filter), `route_overrides`, `direct_domains.txt` | Не трогать. Вынести `build_singbox()` в `core/vpn.py` как чистую функцию + golden-тесты конфига | 1 |
| 14 | 2.6 Health: 7 пунктов, параллельно (4 потока), таймаут 5 с, повтор через прокси, `verdict`, кэш | **есть**: `health_items()`, `run_health()`, реальная проверка видео (`yt-dlp`, `MIN_YT_BYTES`), кэш 15 мин | Перенести в `core/health.py`; таймауты — дедлайны задач FSM; кэш — секция `state.health` | 2 |
| 15 | 2.19 Свои проверки: https (код+подстрока) и tcp, маршрут авто/прокси/напрямую, важность, таймаут, лимит 10, порядок, `show` | **нет**: список жёстко в коде `health_items()` | `core/checks.py` + `settings.health_checks[]`; UI-редактор в настройках; валидация схемы | 3 |
| 16 | 2.7 Guard: поднять tg-ws, аудит по расписанию, не менять сервер, не вызывать UAC, не лечить по старому отчёту, не спамить в журнал | **есть, но Bash** (`omavpn-guard`, 1790 строк) + дублируется `heal()` и health-heal | Переписать в `core/fsm.py`+`core/supervisor.py`, один владелец действий; правила SPEC сохранить (pkexec вместо UAC, маршруты не перезапускают туннель, отчёт старше 2×health_minutes игнорируется) | 8 |
| 17 | 2.8 Аудит маршрутов: `direct/proxy`, `unknown` не сохранять, оверрайды в JSON, применение из панели с подтверждением, guard не перезапускает Xray | **есть и сильнее**: `run_route_audit()`, `run_route_recheck()`, `route_state` (кулдаун 6→48 ч), lock-файл | Оставить алгоритм; обернуть в job + событие `audit`; подтверждение в QML | 1.5 |
| 18 | 2.9 Память стратегии по сети (MAC/шлюз/SSID → стратегия) | **частично**: `zapret-autotune` (root) пишет `/var/lib/zapret-autotune/<key>.strategy`, `omavpn` и guard читают; пользовательской памяти и UI нет | `core/netmem.py`: читать кэш автотюна, показывать «сеть → стратегия», хранить историю в `state.net`, кнопка «запомнить/применить» | 1.5 |
| 19 | 2.10 Атомарные записи, бэкап битого конфига, версия | **частично**: `save_json()` атомарный + chmod 600; бэкапа битого JSON нет; версия в `manifest.json` | `core/store.py`: `atomic_write` (tmp + `os.replace`, 3 попытки), битый файл → `*.bak-<ts>` без перезаписи; тест | 2 |

### 2.11–2.20: маршруты, списки, YouTube, сервисные функции

| № | Требование SPEC | В omavpn сейчас | Что сделать | Дни |
|---|---|---|---|---|
| 20 | 2.11 Пользовательские маршруты (домен/ссылка, direct/proxy, нормализация, punycode, приоритет, миграция старых списков) | **есть**: `route_set/route_unset`, `norm_domain()`, `route_overrides.json`, UI | Оставить; отдать через API (`route_set/unset`) и страницу маршрутов | 1 |
| 21 | 2.12 Встроенный список заблокированных (Re:filter), обновление с проверкой, тумблер | **есть и сильнее**: `.srs` + `_srs_decompile_ok()`, таймер обновления, `refilter_set/update` | Оставить; UI уже есть — причесать под новый контракт | 0.5 |
| 22 | 2.13 YouTube через VPN + обход системного прокси | **частично**: `youtube proxy/direct`, `youtube_path`, guard возвращает группу; явной настройки `youtube_via_vpn` нет | Добавить `settings.youtube_via_vpn` как первоклассный флаг → эффективный stream; пресет; индикатор в карточке | 1.5 |
| 23 | 2.14 Секреты: маскировка ссылок/UUID/REALITY в журнале, CLI, панели, уведомлениях | **нет**: ссылки печатаются в `probe`/`logs`/журнале | `core/secrets.py` (порт `redact_link/redact_text/redact_obj`), применять в `activity`, API-событиях, `logs`, ошибках | 2.5 |
| 24 | 2.15 История: 48 ч, ≤2000 записей, uptime, сбои как переходы, смены сервера, автолечение | **нет** (только `guard.log` и `updates.json`) | `core/history.py`: `append(state)` раз в отчёт, `summary()`; страница «История» | 3 |
| 25 | 2.16 Диагноз: одна причина + одно действие, только при не-ok, «всё кроме РФ» не считает отсутствие zapret сбоем | **частично**: `advice` считается в QML по эвристикам | `core/diagnose.py` (`_decide()` по фактам health/intent/history); `DiagnoseCard.qml` | 2.5 |
| 26 | 2.17 Пресеты: 4 сценария, меняют только `routing_mode`, `youtube_via_vpn`, `blocked_list_enabled` | **нет** | `core/presets.py`: 4 сценария + `apply()/active()`; UI в мастере/настройках | 1.5 |
| 27 | 2.18 Перенос настроек: экспорт без/с секретами, импорт с проверкой типов, отчёт `applied/skipped/dropped`, бэкап | **нет** | `core/transfer.py` (порт логики Windows, адаптировать ключи); UI-кнопки | 2.5 |
| 28 | 2.20 Тема: auto за системой, light/dark явно, на лету, без перезапуска | **частично**: QML берёт цвета Omarchy (`bar.foreground`, `Color.accent`) — это и есть auto | Оставить auto как основной; добавить `theme_mode` override в `Theme.qml` (токены), без перезапуска | 1 |
| 29 | Профили игр/стримов с TUN (SPEC 2.5 + `profiles.py` Windows: kinds `launcher/voice/video/stream/game`, paths `direct/zapret/proxy/tun/vpn`) | **нет** | `core/profiles.py`: профиль = именованный набор маршрутов (домены + `process_name`) и режима; TUN на Linux уже глобальный (`settings.mode=tun`, стек gvisor) — профиль не создаёт второй туннель, а включает набор правил в `build_singbox()` | 6 |
| 30 | Мастер первого запуска, 8 шагов (`transfer, components, vpn, telegram, profiles, strategy, verify, autostart`) | **нет** | `core/wizard.py` (состояние `state.wizard`) + `wizard/Wizard.qml` + 8 шагов; шаги адаптированы под Linux | 4 |
| 31 | Panic «Отключить всё» | **частично**: `omavpn reset` останавливает и **поднимает заново** | `core/panic.py`: stop sing-box/xray, stop tgws, stop zapret (через polkit, без пароля — сообщить), `autoconnect=false`, проба прямого интернета, отчёт по шагам; настройки/подписку не трогать | 1.5 |
| 32 | Каркас: пакет, state, API-демон, миграция | **нет** | `lib/omavpn_core/*`, `bin/omavpn-agent`, `bin/omavpnctl`, unit, миграция данных | 9 |

**Итого по матрице: ≈74 человеко-дня** (пункт 32 включает 7 дней каркаса + 2 дня миграции, которые в фазах учтены в Ф0).

---

## 3. Целевая архитектура

### 3.1 Слои

```
┌────────────────────────────────────────────────────────────────────┐
│ UI: QML-плагин Omarchy (Panel.qml → pages/*, wizard/*)             │
│  читает только snapshot, шлёт только команды; никаких таймеров      │
│  лечения, оптимизации и аудита                                      │
└───────────────▲───────────────────────────────┬────────────────────┘
                │ NDJSON watch (stdout)          │ action RPC
┌───────────────┴───────────────────────────────▼────────────────────┐
│ bin/omavpnctl — тонкий клиент: watch | status | action | job        │
└───────────────▲───────────────────────────────┬────────────────────┘
                │ unix socket JSON-RPC 2.0       │
┌───────────────┴───────────────────────────────▼────────────────────┐
│ omavpn-agent (systemd --user, один процесс)                        │
│  api.py (методы) · events.py (подписки) · jobs.py (длинные задачи) │
│  supervisor.py (цикл) · fsm.py (единственный владелец действий)    │
│  health · routes · audit · traffic · profiles · presets · history  │
│  diagnose · transfer · wizard · panic · secrets · updater          │
└───────┬───────────────┬───────────────┬───────────────┬────────────┘
        │ spawn/wait    │ systemctl     │ systemctl     │ HTTP/GitHub
┌───────▼──────┐ ┌──────▼──────┐ ┌──────▼──────┐ ┌──────▼─────────┐
│ sing-box TUN │ │ xray        │ │ zapret      │ │ tg-ws-proxy    │
│ (gvisor)     │ │ SOCKS/HTTP  │ │ (system,root│ │ (user unit)    │
└──────────────┘ └─────────────┘ └─────────────┘ └────────────────┘
                                 └─ zapret-autotune (root timer, внешний)
```

Правило: **ни один слой выше агента не выполняет действий**. CLI-обёртки `omavpn`, `bypass-status`, `omavpn-updater` остаются ради совместимости и становятся клиентами API (при недоступном агенте — аварийный локальный режим только для `status/off`, это документируется).

### 3.2 Единый источник правды

Жёстко:

- `state.json` (`~/.local/state/omavpn/state.json`) — **единственный рантайм-источник**. Пишет только агент, атомарно, с `rev++`. Содержит: `intent`, `vpn`, `zapret`, `tgwsproxy`, `health`, `route_audit`, `routes`, `refilter`, `traffic`, `profiles`, `activity`, `history_summary`, `diagnose`, `wizard`, `updates`, `jobs`, `icon`, `net`.
- `settings.json` (`~/.config/omavpn/`) — **только декларация намерения** пользователя (`desired_mode`, `autoconnect`, `autoheal`, `quiet`, `theme`, `youtube_via_vpn`, `health_checks[]`, `profiles[]`, `profile_index`, `node_index`, `mode`, `strict_route`, `stack`, `mtu`, `update_check_hours`). Никакой рантайм-статус туда не пишется. При битом JSON — `.bak-<ts>`, умолчания, запись в `degraded`.
- **pid-файлы удаляются.** Liveness = `state.vpn.pids` (`pid` + `starttime` из `/proc/<pid>/stat`) и проверка `cmdline`-маркера; при расхождении `starttime` процесс считается чужим (защита от переиспользования PID).
- Кэши `health.json`, `route-audit.json`, `probe.json`, `updates.json`, `yt.json` перестают быть источником: их содержимое живёт в `state.json`. На диск они могут дублироваться только для отладки и **никем не читаются** (кроме миграции).
- QML хранит только `lastSnapshot` + локальный UI-контекст (открытая вкладка, скролл, черновик формы). Все «вычисленные» признаки (`vpnOn`, `verdict`, `advice`, `upAny`) переезжают в бэкенд.

Схема (сокращённо; полная — в `docs/api.md`):

```json
{
  "schema": 2, "rev": 1841, "updated": 1765000000.0, "ok": true,
  "degraded": [],
  "intent": {"desired": "on", "autoconnect": true, "autoheal": true,
             "quiet": true, "theme": "auto", "youtube_via_vpn": false},
  "icon": {"level": "ok", "busy": false, "quiet": true, "since": 1764999000},
  "vpn": {"installed": true, "state": "on", "mode": "tun", "stack": "gvisor",
          "strict_route": false, "pids": {"xray": 1234, "singbox": 1235},
          "started_at": 1764996000, "uptime": 4000, "profile_index": 0,
          "profile_name": "…", "node_index": -1, "node_name": "auto",
          "socks_port": 10808, "http_port": 10809, "tun_iface": "omavpn0",
          "caps_ok": true, "last_error": "", "settings_error": ""},
  "zapret": {"installed": true, "active": true, "autotune": "idle",
             "strategy": "…", "net_key": "wifi-…"},
  "tgwsproxy": {"installed": true, "running": true, "port": 1080,
                "listening": true, "churn": {"fd": 12, "close_wait": 0}},
  "health": {"checked": 1764999800, "stale": false, "level": "ok",
             "verdict": "ok", "items": [{"id": "youtube", "state": "ok",
             "detail": "страница + видео 1.2 МБ", "ms": 840}]},
  "route_audit": {"at": 1764999000, "count": 7, "fixed": 1, "probes": []},
  "routes": {"overrides": [{"domain": "…", "path": "proxy", "reason": "аудит",
             "since": 1764900000}], "direct_count": 24},
  "refilter": {"enabled": true, "loaded": true, "updated": 1764900000},
  "traffic": {"rx": 1250000, "tx": 340000, "rx_total": 0, "tx_total": 0,
              "series": [[1764999999, 1250000, 340000]]},
  "profiles": [{"id": "steam", "kind": "game", "path": "tun", "enabled": true}],
  "activity": [{"ts": 1764999900, "kind": "heal", "text": "поднят tg-ws-proxy"}],
  "diagnose": {"level": "ok", "code": "", "title": "", "action": null, "facts": []},
  "wizard": {"needed": false, "step": "autostart", "done_at": 1764900000},
  "updates": {"checked": 1764990000, "components": {}, "outdated": []},
  "jobs": [{"id": "j-7", "type": "best", "progress": 0.4, "started": 1764999950}]
}
```

### 3.3 Единый FSM (guard + heal + запуск/остановка)

Состояния и правила:

| Состояние | Вход | Разрешено | Выход / дедлайн |
|---|---|---|---|
| `OFF` | `intent.desired=off` | `start` | `CONNECTING` |
| `CONNECTING` | `desired=on`, autoconnect | spawn sing-box/xray, `wait_port`, `wait_iface`, `wait_default_route` | `ON` / `FAILED` (40 с) |
| `ON` | процессы живы, iface есть | health, audit, traffic | `DEGRADED` / `OFF` |
| `DEGRADED` | `health.level != ok` | один heal по политике | `HEALING` / `ON` |
| `HEALING` | решение heal принято | ровно одно действие за раз, дедлайн 60 с, весь heal ≤180 с | `ON` / `DEGRADED` / `FAILED` |
| `STOPPING` | `off`/`panic` | stop, 15 с | `OFF` |
| `FAILED` | старт/heal не удался | отчёт, backoff, без циклов | `CONNECTING` после backoff |

Инварианты (закрывают дефекты аудита 06.11):

1. Действия выполняет только агент; QML/CLI — заявки. `flock` на `ctrl.lock` сохраняется для аварийного CLI.
2. Любое действие имеет дедлайн; проба — 5 с (health) / 10 с (verify), spawn — 15 с, stop — 6 с. Зависшая проба убивается, а не оставляет флаг занятым.
3. Heal только по свежему отчёту (`now - health.checked < 2*health_minutes`), не чаще 10 мин в «болезни» и 45 мин в норме (значения из текущих `HEAL_MIN_GAP*`).
4. Переключение сервера — после 3 неудач подряд, кулдаун 10 минут после смены.
5. Маршрутные изменения **никогда** не перезапускают туннель; применение — только явным действием из UI с подтверждением (`routes.apply_now`).
6. Никакого `pkexec` из фонового цикла; если для действия нужны права — статус `needs_privileges`, человек нажимает кнопку.
7. Один heal-цикл: `streak/backoff` из guard, `min_gap` из `heal()` и таймеры QML удаляются; остаётся `fsm.heal_policy`.

### 3.4 Контракт UI ↔ бэкенд

Транспорт: unix-socket `$XDG_RUNTIME_DIR/omavpn/agent.sock`, JSON-RPC 2.0, одна строка = один объект. Для QML — `bin/omavpnctl watch --format ndjson`, который подписывается на события и печатает поток (QML читает `Process` + `SplitParser`). Спайк Ф0 проверяет, умеет ли Quickshell открывать unix-socket напрямую (`Quickshell.Io.Socket`); если нет — остаётся `watch`.

Методы (белый список, по мотивам `PUBLIC_METHODS`/`ACTIONS` Windows, адаптировано):

| Группа | Методы |
|---|---|
| Чтение | `status.get`, `status.snapshot`, `health.get`, `history.get`, `diagnose.get`, `updates.get`, `jobs.list` |
| VPN | `vpn.on`, `vpn.off`, `vpn.restart`, `vpn.select`, `vpn.best`, `vpn.probe`, `vpn.mode`, `vpn.strict` |
| Сервисы | `zapret.start/stop/restart/set/rescan`, `tgws.start/restart`, `refilter.on/off/update` |
| Маршруты | `route.set`, `route.unset`, `route.audit`, `route.audit_apply`, `youtube.via_vpn`, `telegram.mode` |
| Профили | `profile.list`, `profile.apply`, `profile.create`, `profile.update`, `profile.delete`, `profile.template` |
| Сценарии | `preset.apply`, `preset.state` |
| Мастер | `wizard.status`, `wizard.next/back/skip`, `wizard.test`, `wizard.finish`, `wizard.reset` |
| Сервис | `transfer.export`, `transfer.import`, `theme.set`, `autoconnect.set`, `autoheal.set`, `quiet.set` |
| Обновления | `updates.check`, `updates.update_all`, `updates.update_component` |
| Авария | `panic.disable_all` |
| Задачи | `job.cancel`, `job.status` |

События (push, NDJSON): `state` (по `rev`, дроссель 250 мс), `traffic` (1 Гц), `health`, `audit`, `activity`, `job` (`started/progress/done`), `notice` (тосты). Длинные действия (`vpn.best`, `route.audit`, `updates.update_all`, `zapret.rescan`, `wizard.*`) возвращают `job_id`, второй такой же тип отклоняется `accepted=false, reason=busy` — как `jobs.py` в Windows.

Почему не оставить «QML вызывает CLI»: один вызов — новый процесс Python (100–250 мс), 5–7 `Process`-блоков уже несут 100+ строк таймаутов в `Panel.qml` (комментарии про зависший `Process` это фиксируют), нет событий (граф 1 Гц невозможен), нет единого `busy`, а действия конкурируют с guard. CLI остаётся транспортом, но только как клиент к API.

---

## 4. Выбор UI и языка ядра

### 4.1 UI: QML против webview

| Критерий | (а) QML-панель | (б) webview + веб-фронтенд Windows |
|---|---|---|
| Жизнь в баре Omarchy | нативно: `barWidget`, popup, клавиатура уже реализованы в `Panel.qml` | отдельное окно; бар остаётся без панели или с урезанной |
| Объём работы | ≈2.5–3 тыс. строк QML: разбить 4246-строчный `Panel.qml`, добавить граф/вкладки/мастер | адаптер `api.py` (≈700), статический сервер + токен, pywebview/PyQtWebEngine (нет в базовом Omarchy), порт 8.5 тыс. строк JS/CSS |
| Единая кодовая база с Windows | концептуально (те же экраны), код разный | буквально тот же фронт, но два хоста (WebView2/WebKit) и два моста |
| Производительность | граф 1 Гц на Canvas — дёшево; нет лишнего процесса | WebEngine — +150–300 МБ RSS, тяжёлый старт |
| Оффлайн | полностью | полностью, но зависимость от runtime |
| Зависимости | те же, что у shell | python3-pywebview + QtWebEngine/WebKitGTK — новые пакеты, `pacman` без пароля невозможен |
| Клавиатура/темы | нативно, из `bar.foreground`/`Style` | нужно повторять тему в CSS |

**Рекомендация: (а) QML.** Граф — `Canvas` (две ломаные rx/tx, заливка, автомасштаб по max окна, минимум 64 КиБ/с; обновление по событию `traffic` без анимации кадра). Карточки — `Repeater` + `Rectangle`. Вкладки — свой `TabStrip` (`Repeater` + индикатор + `StackLayout`), потому что `QtQuick.Controls` тянет стиль, не совпадающий с Omarchy. Анимации — `Behavior on color/opacity`, `NumberAnimation` на индикатор вкладки и раскрытие секций; «дорогие» списки не анимировать. Мастер и настройки — страницы того же popup (`StackView`/`Loader`), не отдельные окна.

Веб-фронтенд Windows при этом не выбрасывается: контракт API делается веб-совместимым (те же имена методов/события), поэтому позже можно поднять `http://127.0.0.1:<port>/t/<token>/` для отладки или «окна на большом экране» без переделки бэкенда.

### 4.2 Язык ядра

| Вариант | Плюсы | Минусы | Вердикт |
|---|---|---|---|
| Bash как сейчас | ничего не переписывать | ядро уже **не** Bash: 9 тыс. строк Python; Bash только guard; тесты и типы невозможны; четыре лекаря на двух языках | нет |
| Перенос всего на Python-пакет | один язык, тесты, переиспользование модулей Windows (`history`, `diagnose`, `presets`, `transfer`, `secrets`, `profiles` — логика платформонезависима), stdlib | переписать guard (1790 строк) и разложить монолиты | **да** |
| Гибрид (Python + Bash-адаптеры) | меньше работы сразу | два владельца действий, тот же дефект структуры остаётся | только как переходный шаг Ф0–Ф3 |

**Рекомендация: Python-пакет `omavpn_core` + тонкие Bash-адаптеры только там, где они уже отлажены и root-овые** (`zapret-autotune`, `zapret-setup.sh`, `zapret-blockcheck.sh`). Python — системный `python3` (Arch), только stdlib, без venv: `fcntl`, `subprocess`, `socket`, `http.client`, `json`, `ipaddress`, `concurrent.futures`. Это снимает вопрос «пакеты только в venv»: зависимостей нет.

---

## 5. Фазы и вехи

Порядок строгий: каждая фаза опирается на предыдущую. Оценки — человеко-дни, без буфера.

| Фаза | Содержание | Зависит от | Дни | Критерий готовности |
|---|---|---|---|---|
| **Ф0. Каркас** | `lib/omavpn_core` (paths/config/store/state), `state.json` схема v2, миграция `settings/state/кэшей` с бэкапом, `fsm`-скелет, `api.py` на unix-socket, `bin/omavpn-agent` + unit, `bin/omavpnctl`, CLI-обёртки, спайк «QML ↔ watch» | — | 11 | агент стартует под systemd --user; `omavpnctl status` отдаёт снапшот `rev>0`; `omavpnctl watch` печатает NDJSON; старые `omavpn status`/`bypass-status` работают через пакет; миграция идемпотентна на копии HOME |
| **Ф1. Дашборд** | статус-пайплайн (vpn/zapret/tgws/direct/health/audit из текущих функций), `traffic.py` + ring buffer, `activity.py`, `icon` с гистерезисом, QML: `Popup/Header/TabStrip/Card/ServiceRow/TrafficGraph/ActivityList` | Ф0 | 11 | граф живой (реальные КиБ/с при загрузке), иконка не дёргается, 5 карточек на главной, вкладки переключаются, `busy` блокирует кнопки |
| **Ф2. VPN и серверы** | `core/vpn.py` (перенос `build_singbox`, `spawn`, `wait_port/iface`, `choose`), `subscription.py`, job `vpn.best/probe`, `VpnCard/ServerList`, режимы tun/proxy, strict, autoconnect через агент | Ф1 | 6 | выбор региона/сервера из UI применяется; `★`/`●`/задержки совпадают с `probe.json`; во время `best` строки не кликаются; autoconnect поднимает VPN после логина |
| **Ф3. Профили (наборы маршрутов)** | `core/profiles.py` (kinds, paths, 10 шаблонов: CS2, Dota 2, Valorant, Roblox, Warframe, Minecraft, Steam-загрузки, Twitch-стрим, OBS, голос Discord; namespace `profile_routes`), включение наборов доменов/процессов в `build_singbox`, страница профилей, статус «профиль активен». **Без второго TUN.** | Ф2 | 7 | профиль `game` добавляет свои домены в direct/zapret-ветку; выключение снимает только `profile_routes`, ручные `xray_routes` целы (golden-тест); `sing-box check` и живой трафик |
| **Ф4. Guard-FSM** | порт `omavpn-guard` в `core/fsm.py`+`supervisor.py`, слияние с `heal()`/health-heal, дедлайны, `backoff`, `streak`, `try_nodes`, `yt_maybe_return`, `tgws_churn_fix`, `route_force`; удаление таймеров лечения из QML; `netmem.py` | Ф2 | 11 | kill -9 sing-box → ровно один перезапуск; смена сети → одна запись в activity; маршрутный аудит не перезапускает туннель; при stale-отчёте heal не срабатывает; в журнале нет двух лекарей |
| **Ф5. Мастер, пресеты, перенос** | `core/wizard.py` (8 шагов), `presets.py` (4 сценария), `transfer.py` (экспорт/импорт), QML `wizard/*`, страницы настроек | Ф2, Ф3 | 8 | на чистом HOME мастер проходит 8 шагов; пресет меняет только 3 ключа; импорт даёт отчёт `applied/skipped/dropped` и бэкап |
| **Ф6. Диагностика, история, свои проверки** | `history.py` (48 ч/2000), `diagnose.py`, `checks.py` + редактор проверок, страница «История», `DiagnoseCard` | Ф1, Ф4 | 8 | история переживает рестарт агента; диагноз даёт одну причину/действие; своя tcp/https-проверка появляется в списке и влияет на level согласно важности |
| **Ф7. Обновления, panic, секреты, темы** | `updater.py` (перенос), `panic.disable_all`, `secrets.py` во всех выводах, `theme_mode`, тумблеры поведения | Ф0, Ф1 | 6 | panic гасит всё и показывает прямой интернет; в журнале/логах нет UUID/ключей; тема переключается без рестарта; «Обновить всё» возвращает VPN на прежнем сервере |
| **Ф8. Полировка** | анимации, пустые/ошибочные состояния, клавиатура, a11y, `docs/api.md`, обновление `docs/architecture.md`, e2e-прогон | все | 6 | визуальная приёмка плагина, e2e-сценарии раздела 8 проходят, README/CHANGELOG обновлены |

**Итого: 74 дня.** Параллелить можно Ф3 и Ф4 после Ф2 (разные файлы), Ф5 и Ф6 после Ф4 (Ф5 зависит от Ф3 — профили в мастере). Реально: 1 разработчик — 15 недель; 2 разработчика — 9–10 недель.

---

## 6. Файловый список задач

### 6.1 Бэкенд omavpn (создать)

| Файл | Содержание |
|---|---|
| `lib/omavpn_core/paths.py` | XDG-пути, `OMAVPN_ROOT` для тестов/песочницы |
| `lib/omavpn_core/store.py` | `atomic_write`, чтение JSON со схемой, `*.bak-<ts>`, `rev` |
| `lib/omavpn_core/config.py` | `DEFAULT_SETTINGS`, миграции v1→v2, валидация, `set_settings` |
| `lib/omavpn_core/state.py` | dataclass/schema снапшота, слияние intent+observed, derived-поля (`icon`, `diagnose`, `vpnOn`) |
| `lib/omavpn_core/fsm.py` | состояния, события, переходы, дедлайны, политика heal/backoff |
| `lib/omavpn_core/supervisor.py` | цикл: sample 1 Гц, health по расписанию, guard, audit, updates, traffic, запись state |
| `lib/omavpn_core/vpn.py` | `build_singbox`, `build_xray`, `spawn/stop/wait_*`, `is_on`, `caps_ok`, `iface_stats` |
| `lib/omavpn_core/subscription.py` | парсинг Happ-подписки, `profiles/nodes`, `probe_all`, `probe_best`, `choose` |
| `lib/omavpn_core/routes.py` | `route_overrides`, `route_set/unset`, `route_entries`, `clean_domain` |
| `lib/omavpn_core/audit.py` | `run_route_audit`, `run_route_recheck`, `route_state`, lock |
| `lib/omavpn_core/health.py` | 7 встроенных проверок, `verdict`, `level`, кэш-секция |
| `lib/omavpn_core/checks.py` | пользовательские https/tcp-проверки, лимит 10, порядок |
| `lib/omavpn_core/zapret.py` | systemd-адаптер, чтение `/var/lib/zapret-autotune`, `request_rescan` |
| `lib/omavpn_core/tgws.py` | статус, порт, churn, рестарт user-unit |
| `lib/omavpn_core/traffic.py` | счётчики iface/процессов, EWMA, ring buffer 120 |
| `lib/omavpn_core/profiles.py` | модель профилей, шаблоны, `apply/remove`, вклад в `build_singbox` |
| `lib/omavpn_core/presets.py` | 4 сценария, `apply/active` |
| `lib/omavpn_core/history.py` | append/summary, окно 48 ч, ≤2000 |
| `lib/omavpn_core/diagnose.py` | причина+действие, режим «всё кроме РФ» |
| `lib/omavpn_core/transfer.py` | экспорт/импорт, `SECRET_KEYS`, отчёт, бэкап |
| `lib/omavpn_core/wizard.py` | 8 шагов, `state.wizard`, `needs_run` |
| `lib/omavpn_core/panic.py` | `disable_all`, проба прямого интернета, шаги |
| `lib/omavpn_core/secrets.py` | `redact_link/text/obj` (порт логики Windows) |
| `lib/omavpn_core/updater.py` | проверка/установка, `installed_versions`, `update_all` |
| `lib/omavpn_core/activity.py` | журнал действий (60 записей) |
| `lib/omavpn_core/api.py` | JSON-RPC, белый список методов, `job.cancel` |
| `lib/omavpn_core/events.py` | подписчики, дроссель `state` по `rev`, NDJSON |
| `lib/omavpn_core/jobs.py` | длинные задачи, single-flight, прогресс |
| `lib/omavpn_core/cli.py` | argparse-фасад для `omavpn`/`bypass-status`/`omavpnctl` |
| `bin/omavpn-agent` | entrypoint демона |
| `bin/omavpnctl` | `status/watch/action/job` |
| `system/omavpn-agent.service` | systemd --user, `Restart=on-failure`, `WatchdogSec` |
| `tests/test_*.py` | state/config/fsm/health/routes/audit/profiles/presets/transfer/secrets/history/diagnose/traffic/api-contract/golden-singbox |
| `docs/api.md` | контракт: методы, события, схема, коды ошибок |

### 6.2 Бэкенд (переписать/удалить)

| Файл | Действие |
|---|---|
| `bin/omavpn` | сжать до обёртки `cli.main()`; подкоманды и JSON-вывод сохранить 1:1 (скрипты не ломаются) |
| `bin/bypass-status` | обёртка: `collect()`/`--health`/`--route-audit` → методы API; вывод прежний |
| `bin/omavpn-updater` | обёртка над `core/updater.py` |
| `bin/omavpn-guard` | удалить после Ф4; на один релиз оставить шим, который зовёт `omavpnctl action guard.tick` |
| `install.sh` / `uninstall.sh` | ставить `lib/` и unit, миграция, не перетирать `state.json` |
| `docs/architecture.md`, `README.md`, `CHANGELOG.md` | новая схема слоёв и команд |

### 6.3 QML-плагин

| Файл | Действие |
|---|---|
| `Panel.qml` | сжать до ~700 строк: иконка бара + popup-хост + `Backend` |
| `components/Backend.qml` | singleton: `watch`-процесс, `lastSnapshot`, `invoke(method,args)`, `job/busy`, без таймеров лечения |
| `components/StatusIcon.qml` | иконка по `state.icon` |
| `components/Popup.qml`, `Header.qml`, `TabStrip.qml`, `Card.qml`, `ServiceRow.qml`, `ActivityList.qml` | каркас панели и вкладки |
| `components/TrafficGraph.qml`, `Sparkline.qml` | Canvas-граф и мини-спарклайны |
| `components/VpnCard.qml`, `ServerList.qml` | VPN, регионы, серверы, `★`/`●`/задержки |
| `components/HealthList.qml`, `UpdatesCard.qml`, `DiagnoseCard.qml`, `ProfileCard.qml` | сервисы, обновления, диагноз, профили |
| `pages/DashboardPage.qml`, `RoutesPage.qml`, `ProfilesPage.qml`, `HistoryPage.qml`, `SettingsPage.qml`, `RefilterPage.qml`, `SubscriptionPage.qml` | вкладки |
| `wizard/Wizard.qml` + `StepTransfer/Components/Vpn/Telegram/Profiles/Strategy/Verify/Autostart.qml` | мастер 8 шагов |
| `components/ConfirmDialog.qml`, `Toast.qml`, `Theme.qml` | подтверждения, тосты, токены темы |
| `manifest.json` | оставить `bar-widget`; добавить в `schema` ключи `autoheal`, `theme` (если решим настраивать из Omarchy settings) |

---

## 7. Риски

| Риск | Вероятность/эффект | Снижение |
|---|---|---|
| QML не умеет unix-socket → нужен `watch`-процесс | средняя/средний | спайк в Ф0 (полдня); `omavpnctl watch` с `python -u`, явный flush, `SplitParser`; тест «5 событий за 5 с» |
| Агент не может управлять системным zapret без пароля | высокая/средний | только `systemctl`/polkit; при отказе — `needs_privileges` и кнопка, никаких `pkexec` из цикла; panic честно сообщает, что не остановил |
| Регрессия маршрутизации при выносе `build_singbox` | средняя/высокий | golden-тесты: конфиг до/после на 5 профилях сети, сравнение без волатильных полей; `sing-box check` + живой прогон |
| Два писателя (CLI и агент) при аварии | средняя/высокий | CLI — только клиент; аварийный локальный режим ограничен `status/off` и берёт `ctrl.lock` |
| Потеря данных при миграции (`route_overrides`, refilter, подписка) | низкая/высокий | миграция с бэкапом в `state.bak-<ts>`, идемпотентность, тест на копии HOME, `OMAVPN_ROOT` |
| Sleep/wake и смена сети ломают TUN (уже известно: `DEFAULT_ROUTE_WAIT`) | высокая/средний | сохранить текущие ожидания/повторы, вынести в FSM как явные дедлайны, тест «сеть пропала → появилась» |
| Профили на Linux (TUN глобальный) | решено/низкий | профиль = набор маршрутов + режим, без второго туннеля (подтверждено 06.12.2026) |
| Объём QML: 4246 строк превращаются в 6–7 тыс. | высокая/средний | разбить на файлы до начала работ, `Loader` по вкладкам, не анимировать списки, ревью размера на каждой фазе |
| `system-TUN` не работает, остаётся gvisor | известный/низкий | не менять умолчание; `stack` — явная настройка, `mixed`→`gvisor` |
| Секреты утекают через события/журнал | средняя/высокий | `redact` на границе API, тест «в снапшоте нет `vless://` и UUID» |
| Самообновление перетирает рабочую копию во время разработки | средняя/средний | обновления только с тега, `--only`, отключить автообновление на dev-профиле |
| Оценка: полировка и мастер обычно +30 % | высокая/средний | буфер 10 % в плане, Ф8 отдельная, объём фиксируется по файлам |

---

## 8. Проверки и приёмка

Общие (каждая фаза):

```bash
python3 -m pytest -q tests/                     # юнит + контракт
OMAVPN_ROOT=/tmp/omavpn-test ./bin/omavpnctl status | jq -e '.schema==2 and .rev>0'
./bin/omavpnctl watch --count 5                 # 5 строк NDJSON, не виснет
systemctl --user status omavpn-agent            # active (running), без рестарт-петель
journalctl --user -u omavpn-agent -n 50         # нет traceback
```

По фазам:

- **Ф0:** миграция на копии `HOME` (подписка, `route_overrides`, `settings.json` v1) → `state.json` v2, `*.bak` на месте, повторный запуск ничего не меняет; `omavpn status`, `bypass-status --json`, `omavpn-updater --state-json` дают прежнюю форму ответа.
- **Ф1:** скачать файл 50 МБ → `traffic.rx` растёт, `series` ≥ 60 точек, граф в QML двигается; убить `youtube`-пробу (`kill -STOP`) → дедлайн 5 с, статус `warn`, флаг не залипает; иконка: 3 подряд `down` → красная, один `ok` → сразу зелёная.
- **Ф2:** `vpn.best` — job с прогрессом, во время job `vpn.select` возвращает `busy`; после job `★` и `●` совпадают с `probe.json`; `systemctl --user restart omavpn-agent` при `autoconnect=true` поднимает VPN.
- **Ф3:** golden-сравнение `singbox.json` до/после включения профиля `game`; `sing-box check`; живой трафик игры/YouTube; удаление профиля возвращает конфиг к baseline.
- **Ф4:** `kill -9` sing-box → один перезапуск, в `activity` одна запись, `rev` растёт без цикла; отключить Wi-Fi на 30 с → heal не чаще политики; подменить `health.checked` на старый → heal не срабатывает; запустить аудит с изменением маршрута → туннель не перезапускается, `uptime` не сбрасывается.
- **Ф5:** чистый `OMAVPN_ROOT` → мастер 8 шагов, каждый шаг можно пропустить кроме стратегии; пресет меняет ровно `routing_mode`, `youtube_via_vpn`, `blocked_list_enabled`; импорт битого файла → `dropped`, конфиг не испорчен.
- **Ф6:** рестарт агента → история на месте, `summary.uptime` не скачет; своя https-проверка с неверной подстрокой → `bad`, важная → `level=degraded`; диагноз при `vpn off` даёт «включить VPN», а не «сбой».
- **Ф7:** `panic.disable_all` → sing-box/xray/tgws остановлены, zapret — если polkit разрешил, иначе шаг `skipped` с причиной; прямой интернет проверен; в `journalctl` и `activity` нет `vless://`, UUID, `publicKey`; тема light/dark переключается без рестарта.
- **Ф8:** визуальная приёмка (`omarchy restart shell`, открыть popup, пройти все вкладки, клавиатурой), e2e-сценарии: «холодный старт», «сон/пробуждение», «смена сети», «VPN выключен руками — агент не включает молча», «нет интернета».

Критерий приёмки фазы: все команды выше зелёные + ручной сценарий записан в `CHANGELOG.md` с датой.

---

## 9. Решения и открытые вопросы

**Решено 06.12.2026 (подтверждено пользователем):**

1. **Бар-виджет обязателен.** Панель живёт в баре Omarchy — вариант (а), QML, без отдельного окна и без webview. UI-пункт 4.1 закрыт в пользу QML окончательно.
2. **Python-пакет `omavpn_core` + демон `omavpn-agent` (systemd --user) — согласовано.** CLI становится клиентом API, состояние пишет только агент. Дефект «четыре лекаря» закрывается единым FSM (раздел 3.3).
3. **Профили = набор маршрутов**, отдельного TUN на профиль нет (TUN глобальный, стек gvisor). Профиль добавляет домены/`process_name` и режим в `build_singbox()`, второй туннель не создаёт. Вариант «второй TUN» (+10–15 дней) снят с рассмотрения.

**Открыты:**

4. **Оставлять ли совместимость CLI 1:1** (`omavpn on/status/route …`, `bypass-status --health`)? План сохраняет; если скриптов нет — можно упростить.
5. **Panic: гасить ли zapret** (интернет станет хуже, YouTube/Discord могут отвалиться) или только VPN и tg-ws? И как поступать, если polkit просит пароль — пропускать шаг с отчётом?
6. **Тема:** следовать только Omarchy (auto) или нужен явный light/dark override? План делает auto основным, override — опцией.
7. **История:** 48 ч/2000 записей как в SPEC или короче (24 ч), чтобы не рос файл?
8. **Веб-фронтенд в будущем:** нужен ли доступ к панели из браузера (тогда API сразу делаем HTTP+токен, а не только unix-socket)? План оставляет контракт совместимым, но транспорт — unix-socket.

---

## 10. Сверка с CHANGELOG bypass-tray 2.0.0–2.0.3 (06.12.2026)

Источник: `bypass-tray/CHANGELOG.md` (2.0.0 — 04.12, 2.0.1/2.0.2 — 05.12, 2.0.3 — 06.12) и сверка с кодом (`presets.py`, `profiles.py`, `diagnostics.py`, `telegram*.py`, `updates.py`, `self_update.py`, `history.py`, `api.py`). Ниже — что план уже покрывает, что уточнить и что **не покрыто**.

### 10.1 Покрыто планом (уточнить детали)

| Фича Windows (версия) | Где в плане | Уточнение |
|---|---|---|
| 4 сценария «Просто работает / Игры / Стримы / Максимум» (2.0.0) | п.26 пресеты | Добавить хранение `scenario_snapshot`, чтобы отличать «пользователь поменял сам» от значений сценария (в Windows есть отдельный снапшот) |
| Профили игр/стримов, отдельный namespace `profile_routes`, выключение не трогает пользовательские `xray_routes` (2.0.0/2.0.2) | п.29 профили | Явно зафиксировать: профиль пишет свои записи в `profile_routes`, удаление снимает только их, конфликт с ручными правилами → `warnings`; список 10 шаблонов: CS2, Dota 2, Valorant, Roblox, Warframe, Minecraft, Steam-загрузки, Twitch-стрим, OBS, голос Discord |
| YouTube через VPN флагом (2.0.0/2.0.2) | п.22 | По умолчанию `youtube_via_vpn=true` (в Windows блокировка YouTube идёт по DNS) |
| «Отключить всё» с честным отчётом по шагам (2.0.2/2.0.3) | п.31 panic | Уже есть «отчёт по шагам»; добавить «не трогать чужой системный прокси» и «TUN снимается при выходе» (в Linux — `panic` и `STOPPING`/`autoconnect=false`) |
| Мастер 8 шагов (2.0.2) | п.30 | Шаги: Перенос → Компоненты → VPN → Telegram → Профили → Стратегия → Проверка → Готово |
| Загрузка серверов ссылками/подпиской/JSON, «Выбрать лучший», не писать «подключено» до реального подъёма (2.0.2/2.0.3) | п.3, п.14, FSM | Уже в FSM (CONNECTING→ON); явно не показывать «connected», пока `vpn.state=on` |
| Изолированный профиль (`--config-dir`) не трогает системные настройки (2.0.2) | `OMAVPN_ROOT` | Уже заложено через `OMAVPN_ROOT` |
| Автообновление компонентов (2.0.2) | п.9 updater | Оставить |

### 10.2 Не покрыто планом — добавить (≈+14 дней)

| # | Пробел | Что из Windows (версия) | Куда в плане | Дни |
|---|---|---|---|---|
| G1 | **Сетевая карта пути** (это и есть «граф»): WAN → TUN → развилка «прямой / обход DPI / VPN» + колонка адресатов (YouTube, Discord, Telegram, заблокированные), фактический путь каждого сервиса считается на лету по маршрутам и режимам, не статичная картинка | 2.0.0 «Схема сети и живые пробы» | Новая карточка/страница `NetworkMap.qml` (Canvas/ShapePath) поверх `routes`/`intent`; добавить в Ф1 рядом с traffic-графом | 4 |
| G2 | **Карточка Telegram с готовым конфигом**: сервер/порт/тип — SOCKS5 `127.0.0.1:10818` (Xray) или ссылка `tg://proxy` (мост tg-ws), копирование каждого поля, пошаговая инструкция | 2.0.2 | `TelegramCard.qml` + методы `telegram.config` в API | 2 |
| G3 | **Диагностика как список проблем**, каждая с `severity` (error/warn/info), объяснением и кнопкой исправления `fix_action` (поставить компоненты, переустановить zapret, поднять права, выключить TUN и т.п.); секреты не читаются | 2.0.0 `diagnostics.py` | Изменить п.25: вместо «одна причина + одно действие» — список `diagnose.items[]` с `fix_action`; `DiagnoseCard` с кнопками | 2 (вместо 2.5 → ~4.5) |
| G4 | **Маршрут Discord переключаемый**: по умолчанию через обход DPI (голос остаётся на UDP), VPN — запасной путь; настройка `discord_via` | 2.0.0 | Добавить `settings.discord_via` + `discord.via` в API + индикатор в карточке (рядом с `youtube_via_vpn`) | 1 |
| G5 | **Обновление программы с SHA256 и откатом**, если новая сборка не запустилась; самообновление из интерфейса (2.0.2+) | 2.0.2/2.0.3 `updates.py:_rollback`, `self_update.py` | Усилить п.9: проверка SHA256, бэкап, `_rollback` при неудачном старте; кнопка «Обновить программу» | 1.5 |
| G6 | **Удаление из интерфейса** (с/без настроек) | 2.0.2 | Кнопка в `SettingsPage.qml` → `app.uninstall(with_settings)` | 1 |
| G7 | **Лимиты импорта**: 512 КБ входа, ≤500 ссылок; пустой импорт не стирает прежний список | 2.0.2/2.0.3 | Уточнить п.27 `transfer.import` | 0.5 |
| G8 | **Startup-лог с ротацией 256 КБ** и флаг `--diagnose` (версия, каталог конфига, права, состояние службы, порт, хвост лога) | 2.0.1 | `supervisor.py` startup-log + `omavpnctl diagnose` | 1 |
| G9 | **Второй экземпляр** не выходит молча, а показывает панель | 2.0.1 | Агент единственный; `omavpnctl ui` поднимает/фокусирует popup | 0.5 |
| G10 | **Статистика трафика** через Xray `api statsquery` (на Windows psutil не видит байты сокетов) | 2.0.0 | Для Linux `iface_stats` обычно достаточно; добавить опц. разбивку по прокси Xray в `traffic.py` | 0.5 |

### 10.3 Числовые/семантические расхождения — исправить в матрице

- **История (п.24):** в Windows `MAX_ROWS=500`, `MAX_AGE_HOURS=48` (`history.py`), а в плане «≤2000». Привести к **500 записей / 48 ч** (или осознанно решить иное в вопросе 7).
- **Health-кэш (п.14):** в Windows результат живёт **10 минут** (потом устаревает и повторяется), в плане 15 мин. Выровнять на 10 мин либо зафиксировать выбор.
- **Диагностика (п.25):** SPEC 2.16 говорит «одна причина + одно действие», но фактическая реализация 2.0.0+ — **список** с `fix_action`. Принять вариант «список» (как реально в Windows) — см. G3.

### 10.4 Не переносится как есть (зависят от winws2)

- **Режим YouTube WS** (`utils\youtube_ws.enabled`: `disabled/ws-fake/ws-disorder/ws-disorder2`) и **игровой фильтр** (`utils\game_filter.enabled`: `disabled/all/tcp/udp` с полосами портов) — это флаги zapret 2.0 `winws2` на Windows. В Linux zapret работает через `nfqws` с иными стратегиями. Решение: **не копировать флаги**, а отразить смысл (обход YouTube через DPI-стратегию, игровой фильтр по портам) в `core/zapret.py` и стратегиях `nfqws`, если соответствующие опции доступны; иначе — задокументировать как «нет прямого аналога». **Обновление:** на Linux цель — тоже zapret **2.x** (`bol-van/zapret2`, ядро `nfqws2`; Windows-аналог — `winws2`). Компонент обновлений уже переведён на `bol-van/zapret2`; миграция рантайма (`nfqws`→`nfqws2`, конфиг `/opt/zapret/config` → конфиг zapret2) — отдельная задача.

**Итог сверки:** план покрывает ~80% фич 2.0.0–2.0.3. С добавлением G1–G10 оценка растёт с ≈74 до **≈88 человеко-дней** (с буфером ≈97). Критично не пропустить **G1 (сетевая карта пути)** — именно она в Windows является «графом на главной», а в плане пока был только график rx/tx.
