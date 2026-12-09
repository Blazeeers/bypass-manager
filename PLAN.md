# PLAN.md — план подготовки общей программы (bypass-manager)

Статус: черновик v1, 09.12.2026. Основан на полном чтении обоих проектов:
`Blazeeers/bypass-tray` v2.0.3.1 (Windows) и `Blazeeers/bypass-omarchy` 4.1.2
(Linux/Omarchy). Оба — MIT, автор один.

## 1. Видение и границы

**Цель:** одно чистое ядро на Python 3.10+ (stdlib; psutil — только в трафике),
из которого оба приложения собираются поверх: Windows-трей (pystray +
pywebview/Tk) и Linux-виджет (QML-бар + CLI + агент JSON-RPC). Ядро знает
«что делать», адаптеры — «чем делать на этой ОС».

**Границы (что НЕ объединяется никогда):**

- Обход DPI: WinDivert + winws2 (Windows) против nfqueue/zapret2 (Linux) —
  разные механизмы ядра.
- TUN: tun2socks + wintun (Windows) против sing-box (Linux).
- «Системный прокси» — концепт Windows (реестр HKCU); на Linux глобального
  прокси нет.
- Трей/бар: pystray против Quickshell QML.
- Элевация: UAC против sudo/polkit.
- Упаковка: PyInstaller ONEDIR против install.sh/git + AUR.

**Принцип:** ядро — только логика без системных вызовов. Всё, что трогает
систему, — за интерфейсами адаптеров (`platforms/base.py`).

## 2. Текущее состояние (факты для решения)

| | bypass-tray (Windows) | bypass-omarchy (Linux) |
|---|---|---|
| Ядро | 55 модулей, ~34 тыс. строк (`src/bypass_tray/`) | 31 модуль, ~18,5 тыс. строк (`lib/omavpn_core/`) |
| UI | web (JS/CSS) + pywebview, Tk-запас; pystray | QML-виджет бара; CLI; панель через JSON-RPC-агент |
| Тесты | 1686 unittest, офлайн-контракт | ~1472 pytest |
| Xray | да (скачивается из releases/latest БЕЗ хеша) | да (версия+sha256 закреплены в install.sh) |
| Автообновление компонентов | ЧАСОМ молча ставит (дефолт True) | только проверка, установка явной кнопкой |
| TUN | tun2socks v2.7.0 + wintun 0.14.1 | sing-box 1.14.1 |
| Обход DPI | zapret 2.0 (Flowseal), служба | zapret/zapret2 (bol-van), юниты |
| Мост | tg-ws-proxy (Flowseal) | tg-ws-proxy (Flowseal) + сборка из исходников |
| Парсинг ссылок | vpn_import.py (чистый, покрыт) | внутри vpn.py |
| Валидация конфига Xray | нет (`xray -test` только для гео-файлов) | да: `-test` на временной копии `.json` |
| Частичный сбой GitHub | молча «актуально» | partial + кэш 10 мин |
| Убийство процессов | по имени (taskkill /im) | по точному пути |
| Дедлайн «Отключить всё» | нет общего | 200 с |
| Telegram API-вход для ботов | нет (только доменное правило) | да: HTTP 127.0.0.1:10810, fail-closed |

Вывод: ядра параллельны (~20 совпадающих по смыслу модулей), но разошлись в
детализации. Где реализация лучше — брать её; расхождения фиксировать в §4.

## 3. Структура репозитория

```
bypass-manager/
├── PLAN.md
├── README.md
├── pyproject.toml              # bypass-manager, Python >=3.10, dev: pytest
├── core/                       # ЧИСТЫЙ Python, ноль системных вызовов
│   ├── __init__.py
│   ├── config/                 # дефолты, нормализация, миграции, пути-контракт
│   ├── links/                  # vless/vmess/trojan/ss, base64-подписки, JSON
│   ├── profiles/               # каталог профилей, пресеты, шаблоны, кастомные
│   ├── routes/                 # правила маршрутизации, оверрайды, аудит-данные
│   ├── xrayconfig/             # генерация конфига Xray (superset режимов)
│   ├── secrets/                # маскирование ссылок, UUID, ключей REALITY
│   ├── health/                 # пробы HTTP/TCP, уровни, вердикты, эскалация
│   ├── history/                # журнал действий, история уровня, сводки
│   ├── traffic/                # счётчики (psutil), xray statsquery, EMA
│   ├── transfer/               # экспорт/импорт настроек (safe/full)
│   ├── wizard/                 # конечный автомат мастера, schema-миграции
│   ├── updates/                # GitHub-теги, сравнение версий, partial-кэш
│   ├── manifest/               # загрузчик компонентов: манифест + sha256
│   ├── panic/                  # порядок «Отключить всё», отчёт по шагам
│   ├── telegram/               # режимы xray/tgws, конфиги, подсказки
│   ├── blocked/                # Re:filter: валидация, состояние обновления
│   ├── jobs/                   # реестр фоновых задач (прогресс, отмена)
│   └── contract/               # API-контракт: белый список действий, схемы
├── platforms/
│   ├── base.py                 # protocols: Services, DpiBypass, Tun,
│   │                           #   SystemProxy, Elevation, Tray, NetworkWatch,
│   │                           #   Processes, Installer
│   ├── windows/                # из bypass-tray: winreg, sc.exe, UAC, netsh,
│   │                           #   WinDivert, wintun, pystray, taskkill→по пути
│   └── linux/                  # из bypass-omarchy: systemd, NM-хуки, polkit,
│                               #   nfqueue/zapret2, sing-box, unix-сокет
├── manifest/
│   └── components.yaml         # версии + sha256 + ассеты (§5)
├── tests/                      # общие офлайн-тесты ядра
├── .github/workflows/          # CI: pytest на ubuntu + windows
└── docs/
    ├── CONTRACT.md             # контракт API (общий для обоих UI)
    └── decisions.md            # журнал решений по расхождениям (§4)
```

Правило импортов: `core/*` не импортирует `platforms/*`; адаптеры могут
импортировать ядро. Кросс-проверка grep-тестом в CI.

## 4. Соответствие модулей и правила выбора эталона

Правило при расхождении: брать реализацию с лучшими тестами и более свежим
фиксом; решение записывать в `docs/decisions.md`.

| Тема | Windows (bypass-tray) | Linux (omavpn_core) | Ядро | Эталон |
|---|---|---|---|---|
| Конфиг, нормализация | config.py (1294) | config.py, migrate.py | core/config | Windows (миграции/бэкапы битых файлов) + linux-идея версионной схемы |
| Пути, state, store | app_paths.py | paths.py, state.py, store.py | core/config (контракт путей) | адаптеры |
| Ссылки/подписка | vpn_import.py, vpn_subscription.py | vpn.py (парсинг) | core/links | Windows (чище, лимиты 512КБ/500) + linux-фиксы DC из конфига |
| Профили/пресеты | profiles.py, presets.py, profile_templates.py, custom_profiles.py | profiles.py, presets.py | core/profiles | Windows (20 профилей, 10 шаблонов, кастомные) + linux «Стандартные» |
| Маршруты/оверрайды | routes.py (1263) | netmap.py, маршруты в vpn.py | core/routes | Windows (аудит, откат, escalation-источники) |
| Генерация конфига Xray | xray.py build_config | vpn.py build_xray | core/xrayconfig | superset: Windows-режимы + linux telegram-api вход и `-test` |
| Секреты | secrets.py | secrets.py | core/secrets | сравнить, вероятно идентичны |
| Health-пробы | health.py (1413) | checks.py, liveness.py | core/health | Windows (глубокая проверка YouTube) + linux «нет стратегии=warn», partial |
| История/журнал | history.py, activity.py | history.py, activity.py | core/history | Windows (500/48ч + 60 записей) |
| Трафик | traffic.py, xraystats.py | traffic.py | core/traffic | Windows (EMA, StatsService) |
| Перенос | transfer.py | transfer.py | core/transfer | Windows (safe/full, бэкапы) |
| Мастер | wizard.py (251) + web/wizard.js | wizard.py, fsm.py | core/wizard | Windows (8 шагов, schema) + linux snooze |
| Обновления | updates.py, components.py, components_auto.py, app_update.py, self_update.py | updater.py (2252) | core/updates + platforms/install | LINUX: partial-статус, sha256, явная установка; Windows-UI кнопки |
| Паника | panic.py | panic.py | core/panic | LINUX: дедлайн 200 с, kill по пути; Windows: отчёт по шагам |
| Guard/надзиратель | guard.py | supervisor.py, fsm.py | core (политика лечения) + адаптеры | Linux fsm (конечный автомат) + windows эскалация 15/30/60 |
| Статус | status.py | status.py, store.py | core/contract (схема снимка) | адаптеры собирают |
| API/фасад | api.py (3639), bridge.py | api.py, server.py (JSON-RPC) | core/contract (белый список действий) | свести в один CONTRACT.md |
| Задачи | jobs.py | jobs.py | core/jobs | Windows (лимит, отмена) |
| Telegram | telegram.py, telegram_config.py | в vpn.py | core/telegram | Windows + linux API-вход и честный путь |
| Blocked-список | blocked.py | (в updater/setup) | core/blocked | Windows (валидация protobuf + -test) |
| Zapret | strategy.py, zapret_core.py | zapret2.py | не ядро: платформенные | — |
| TUN | tun.py | sing-box | не ядро: платформенные | — |
| Droute | droute.py | нет | платформенный (Windows) | — |
| UI | ui.py, settings_ui.py, widgets.py, web_window.py, web/ | shell-plugin QML | не ядро; общие только design-токены (CSS) и контракт действий | — |
| Автозапуск/планировщик | autostart.py, scheduled_task.py | systemd-таймеры | платформенные | — |
| Установка/удаление | install.bat, uninstall.py | install.sh, uninstall.sh | core/manifest (загрузки) + платформенные сценарии | манифест общий |

## 5. Манифест компонентов (`manifest/components.yaml`)

Единственный источник правды о загрузках для обеих ОС. Закрепленные версии —
из `install.sh` bypass-omarchy и CI bypass-tray; sha256linux уже закреплены там
же, остальные проставить после сверки с GitHub (до сверки — `sha256: TODO`,
установщик с TODO-хешем отказывается ставить).

```yaml
version: 1
components:
  xray:
    repo: XTLS/Xray-core
    pinned: "26.3.27"
    assets:
      windows/amd64: {file: Xray-windows-64.zip, sha256: TODO}
      linux/amd64:   {file: Xray-linux-64.zip,
                      sha256: 23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae}
      linux/arm64:   {file: Xray-linux-arm64-v8a.zip,
                      sha256: 4d30283ae614e3057f730f67cd088a42be6fdf91f8639d82cb69e48cde80413c}
      linux/armv7:   {file: Xray-linux-arm32-v7a.zip,
                      sha256: c7265ae13c63ca0241a037df4ef960ad37938c8a67d984cc08834b2cfdf5654b}
      linux/armv6:   {file: Xray-linux-arm32-v6.zip, sha256: TODO}
  sing-box:                      # только linux
    repo: SagerNet/sing-box
    pinned: "1.14.1"
    assets:
      linux/amd64: {file: sing-box-1.14.1-linux-amd64.tar.gz,
                    sha256: 12cb2816b52febb356f6a885b740cc8758c3f30b8ae0ca8edba80f0d2d35343f}
      linux/arm64: {file: sing-box-1.14.1-linux-arm64.tar.gz,
                    sha256: 6060b42fa84c5dcaeae1799af7f61b0f1ae4855d9d5ddc9e02baba17154b3ae2}
      linux/armv7: {file: sing-box-1.14.1-linux-armv7.tar.gz, sha256: TODO}
      linux/armv6: {file: sing-box-1.14.1-linux-armv6.tar.gz, sha256: TODO}
  tun2socks:                     # только windows
    repo: xjasonlyu/tun2socks
    pinned: "v2.7.0"
    assets:
      windows/amd64: {file: tun2socks-windows-amd64.zip, sha256: TODO}
  wintun:                        # только windows
    url_base: https://www.wintun.net/builds
    pinned: "0.14.1"
    assets:
      windows/amd64: {file: wintun-0.14.1.zip, sha256: TODO}
  tgws:
    repo: Flowseal/tg-ws-proxy
    pinned: latest-checked       # тег фиксируется при обновлении манифеста
    assets:
      windows/amd64: {file: TgWsProxy_windows_x64.zip, sha256: TODO}
      linux/amd64:   {file: TgWsProxy_linux_amd64.tar.gz, sha256: TODO}
      linux/arm64:   {file: TgWsProxy_linux_arm64.tar.gz, sha256: TODO}
    fallback: build-from-source  # как в bypass-omarchy 4.1.1
  zapret:                        # платформенно-разные
    windows: {repo: Flowseal/zapret-discord-youtube, pinned: TODO}
    linux:   {repo: bol-van/zapret2, mode: manual}   # автоустановки нет, только проверка+хеш
  refilter:
    repo: 1andrevich/Re-filter-lists
    file: geosite-refilter.dat
    pinned: TODO
```

Правила загрузчика `core/manifest/`:

1. Определение платформы: `sys.platform` + архитектура (`platform.machine`,
   для windows — разрядность exe). Неизвестная связка → честный отказ.
2. Загрузка только по закреплённому тегу/версии из манифеста; «latest» —
   исключительно как информация «что вышло», не как источник установки.
3. sha256 сверяется ДО распаковки; при `TODO` или несовпадении — установка
   отклоняется с понятным текстом (по образцу `verify_sha256` из install.sh).
4. Атомарная публикация: временный файл в том же каталоге → rename; комплект
   (ядро+гео-базы) готовится целиком до публикации; прежнему файлу — бэкап
   жёсткой ссылкой/копией, лимит 3 копии (как в bypass-omarchy 4.0.12).
5. Partial-политика GitHub: сбой одного компонента ≠ «всё актуально»
   (статус partial, кэш ошибки 10 мин, честная строка в UI).

## 6. Платформенные адаптеры (`platforms/base.py`)

Protocols (только сигнатуры + докстринги на первом этапе):

- `Services`: start/stop/restart/state — sc.exe (Windows) / systemctl (Linux).
- `DpiBypass`: install/start/stop/strategy — winws2+WinDivert-служба /
  zapret2-юнит + nfqueue-скрипты.
- `Tun`: start/stop/status/refresh_anti_loop — tun2socks+wintun / sing-box.
- `SystemProxy`: enable/disable/is_ours — реестр HKCU / no-op (на Linux нет
  глобального прокси; адаптер возвращает «не применимо», ядро не падает).
- `Elevation`: elevate(action) — UAC / pkexec+sudo с одним запросом.
- `Tray`: show/hide/icon/menu — pystray / Quickshell-события агента.
- `NetworkWatch`: on_change(callback) — опрос шлюза / NM-dispatcher.
- `Processes`: kill_exact_path, list_by_name — psutil у обеих ОС, но убийство
  только по точному пути exe (урок bypass-omarchy 4.0.12); taskkill/sc stop —
  только внутри платформенного адаптера.
- `Installer`: install_component/remove_component — поверх core/manifest.

Ядро (panic, guard-политика, wizard) вызывает ТОЛЬКО protocols. Тесты ядра
подсовывают фейковые адаптеры — как сейчас подсовываются mock'и в обоих
проектах.

## 7. Контракт API (`core/contract/`, `docs/CONTRACT.md`)

Оба проекта уже имеют белый список действий (Windows `api.ACTIONS`, Linux
`api.py` + JSON-RPC). Задачи:

1. Свести действия в одну таблицу: имя → аргументы → ответ → побочные
   эффекты (системные/сетевые/файловые). Расхождения (есть в одном, нет в
   другом) — список «что добавить куда».
2. Схема снимка состояния (status snapshot) — единый JSON: уровень, сервисы,
   прокси, туннель, маршруты, обновления, история. UI обоих проектов рендерят
   его; расширения — аддитивные поля (как linux `telegram_via` к `tg_path`).
3. Транспорт не унифицируется: Windows — pywebview-мост in-process, Linux —
   JSON-RPC на unix-сокете. Унифицированы имена, аргументы, ответы и правила
   отказа (`accepted: false + error`, без молчаливого успеха).
4. Секреты через контракт не передаются в снимке; только по явному действию
   и с маскированием в журнале (secrets — общее ядро).

## 8. Фазы и критерии приёмки

### Фаза 0 — скелет (PR #1)
Репозиторий, PLAN.md, каталоги, `platforms/base.py` (protocols),
`core/links/` первым модулем (эталон — vpn_import.py Windows + тесты),
манифест + валидатор, CI (ubuntu + windows, офлайн pytest).
**Приёмка:** тесты зелёные на обеих ОС; grep-тест запрещённых импортов в core/
 зелёный; манифест валиден.

### Фаза 1 — манифест и загрузчик (максимальная польза, минимальный риск)
`core/manifest/`: определение платформы, выбор ассета, sha256-сверка,
атомарная публикация, бэкапы (лимит 3), partial-политика GitHub.
**Приёмка:** установщик ставит xray/tgws с проверкой хеша на тестовых
ассетах; битый/чужой хеш — отказ; обрыв записи не оставляет полуправого
бинарника. После фазы оба проекта могут точечно подменить свои загрузки
(Windows: ensure_core/install_zapret/install_tgws/blocked.update;
Linux: install.sh — на чтение манифеста).

### Фаза 2 — чистые модули
links (остаток), profiles/presets/templates/custom, secrets, config-нормализация,
сравнение версий, transfer, history/activity, traffic/xraystats, wizard-FSM,
jobs, blocked. Тесты портируются из обоих проектов (офлайн).
**Приёмка:** каждый модуль имеет тесты из обоих наборов регрессий; расхождения
зафиксированы в decisions.md.

### Фаза 3 — конфиг Xray
`core/xrayconfig/`: superset-генерация (режимы blocked/all, TUN-правила,
DNS-inbound, bot-api правило до Re:filter, telegram-api вход 10810 с
fail-closed, verify-хост через proxy, geoip:telegram выше РФ, свои сервера
правил v2). Валидация `xray -test` на временной копии `.json` — часть ядра
(вызов через адаптер Processes).
**Приёмка:** конфиг проходит `xray -test` на обеих ОС (CI ставит ядро из
манифеста); регрессии test_xray_*, test_tun (XrayTunRuleTests), linux
build_xray-тесты — зелёные; битый конфиг не затирает рабочий.

### Фаза 4 — поведение
health-пробы и вердикты (включая «нет стратегии в сети = warn», partial-статусы),
политика guard/эскалации (15/30/60, до 5 серверов, оверрайды переживают аудит),
panic с дедлайном 200 с и отчётом по шагам, kill по точному пути, updates
(partial + явная установка по дефолту).
**Приёмка:** регрессии health/guard/panic/updates из обоих проектов; сценарий
«частичный сбой GitHub» и «отказ UAC» воспроизводимы тестами.

### Фаза 5 — адаптеры и внедрение в проекты
`platforms/windows/` переносится из bypass-tray (winreg/sc/UAC/netsh/WinDivert/
wintun/pystray), `platforms/linux/` — из bypass-omarchy (systemd/NM/polkit/
nfqueue/sing-box/unix-сокет). Внедрение — по одному модулю за раз:
bypass-tray импортирует core вместо своих модулей, тесты остаются зелёными
(1686 → постепенно общие); bypass-omarchy заменяет модули omavpn_core.
**Приёмка:** в каждом проекте полный набор тестов зелёный после каждого
шага; поведенческих регрессий нет (сверить вручную: TUN-выход, паника,
обновление, импорт VPN).

### Фаза 6 — UI-контракт и релизы
DESIGN-токены (CSS-палитра Windows web — общая), CONTRACT.md актуализирован,
единое версионирование ядра, CHANGELOG ядра, docs/support (контракт для
ИИ-агентов по образцу bypass-omarchy: report/setup-plan/runbook).
**Приёмка:** CONTRACT.md покрывает все действия обоих UI; релиз ядра
проходит smoke обеих платформ.

## 9. Тестирование

- Ядро: офлайн pytest (сеть/процессы/файлы — только temp-каталоги и mock'и),
  как в обоих текущих проектах. Общие регрессии живут в tests/ репозитория.
- CI: две ОС. На windows — без службы/TUN (только чистая логика и манифест);
  на ubuntu — интеграция с sing-box/xray из манифеста в temp-каталог.
- Регрессии из bypass-tray (1686 unittest) и bypass-omarchy (~1472 pytest)
  мигрируют вместе с модулями; до миграции оба проекта остаются источником
  истины о поведении.
- Манифест: тест-валидатор (структура, формат sha256, полнота ассетов) +
  еженедельная CI-проверка «хеш ассета с GitHub совпадает с манифестом»
  (отдельный workflow, не блокирующий релизы).

## 10. Порядок внедрения в существующие проекты

1. bypass-tray (Windows) — первым: у него острее всего дыра с загрузками без
   хешей (часовая автоустановка из latest). Фаза 1 закрывает её; дефолт
   `auto_update_components` с True сменить на «проверка + явная кнопка».
2. bypass-omarchy — переводом install.sh на чтение манифеста (версии/хеши уже
   совпадут автоматически) и заменой модулей omavpn_core ядром по мере готовности.
3. Заморозка расхождений: на время миграции новые фичи добавляются СНАЧАЛА в
   ядро, потом в проекты (иначе миграция бесконечна).

## 11. Риски

- **Расхождение во времени:** пока ядро не готово, проекты продолжают расходиться.
  Меры: заморозка (п.10.3), decisions.md, еженедельная сверка модулей.
- **Два UI-мира:** QML-бар и web-фронт не сливаются; общий только контракт
  действий и design-токены. Не пытаться переписать QML на web — это фича бара.
- **Tk-запас Windows:** легаси (~5 тыс. строк). Решение: Tk остаётся запасным
  режимом на время миграции, затем честно удалить или оставить как есть; в ядро
  не тащить.
- **Один мейнтейнер:** фазы делать по одной, каждая заканчивается зелёным CI
  и рабочими обоими проектами. Никаких «большолитых» слияний.
- **Лицензии:** оба MIT — совместимо; сторонние компоненты (Xray MPL-2.0,
  zapret MIT, tg-ws MIT, Re:filter MIT, wintun, tun2socks, sing-box) —
  как в THIRD_PARTY.md обоих проектов.

## 12. Что не объединяется (итоговый список)

Обход DPI (WinDivert/winws2 ↔ nfqueue/zapret2), TUN (tun2socks+wintun ↔
sing-box), системный прокси (реестр ↔ no-op), трей/бар (pystray ↔ QML),
элевация (UAC ↔ sudo/polkit), упаковка (PyInstaller ↔ install.sh), Droute
(только Windows), systemd-таймеры ↔ планировщик Windows.

Общие только: логика (ядро), контракт действий, манифест загрузок,
design-токены, тесты, документация.
