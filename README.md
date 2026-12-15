> Ветка Go-migration · [Сборка Go](go/README.md) · [Аудит и ограничения](docs/go/AUDIT-3f0709f.md). Описание Python ниже сохранено для сравнения.

<div align="center">

# bypass-manager

**Общее кроссплатформенное ядро для приложений обхода DPI и блокировок**

[![CI](https://github.com/Blazeeers/bypass-manager/actions/workflows/ci.yml/badge.svg)](https://github.com/Blazeeers/bypass-manager/actions/workflows/ci.yml)
[![Python 3.10–3.13](https://img.shields.io/badge/python-3.10%E2%80%933.13-3776AB?logo.python&logoColor=white)](https://www.python.org/downloads/)
[![deps: stdlib only](https://img.shields.io/badge/dependencies-stdlib%20only-success)](#сборка-и-тесты)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![version 0.2.0](https://img.shields.io/badge/version-0.2.0-informational)](CHANGELOG.md)

Чистое ядро · Платформенные адаптеры · Манифест компонентов

</div>

---

## Ветка Go-migration: миграция ядра на Go

Проект находится в процессе миграции ядра с Python на Go (ветка
[`Go-migration`](../../tree/Go-migration), разработка идёт в ней):

- Существующая Python-реализация сохранена без изменений и служит эталоном
  поведения ([BASELINE](docs/go/BASELINE.md));
- Новая реализация — в каталоге [`go/`](go/README.md); стабильная основная
  ветка — `main`;
- Новое ядро (гибридная микроядерная архитектура) находится в разработке:
  [план](docs/GO-PLAN.md) · [статус](docs/go/STATUS.md) ·
  [архитектура](docs/go/ARCHITECTURE.md) ·
  [инструкции разработчика](docs/go/DEVELOPMENT.md).

Текущая версия 0.2.0 (Python) стабильным релизом не объявлена: тег и
публикация — после явного решения владельца (см. раздел «Статус» ниже и
[docs/RELEASE.md](docs/RELEASE.md)).

---

## Что это

**bypass-manager** — это прежде всего **ядро (библиотека)** с общим «мозгом»
обхода DPI и блокировок. Помимо ядра, в дереве есть самостоятельные части —
на разных этапах готовности:

| Часть | Статус | Назначение |
|-------|--------|------------|
| `src/bypass_manager/` | ядро + демон | чистое ядро; `daemon/` — локальный IPC-сервис (JSON-RPC 2.0) |
| `packages/ipc-client/` | **0.1.0** | самостоятельный IPC-клиент v1 (`bypass-manager-ipc-client`) |
| `packages/updater/` | **0.1.0** | самостоятельный транзакционный обновлятор с откатом (`bypass-manager-updater`) |
| `apps/bypass-tray` | приложение | Windows: значок в трее «Обходы» + web-панель |
| `apps/bypass-omarchy` | приложение | Linux/Omarchy: CLI `omavpn` + агент + плагин панели |

**Ограничение симуляции (этап P7).** Системные адаптеры демона (службы, TUN,
системный прокси) ещё не подключены: рабочий запуск до интеграции не
симулирует управление соединением — `connection.control`/`checks`/`panic`
не объявляются в `hello` и отвечают `FEATURE_UNAVAILABLE` (аудит c2dbaa8,
D05). Симуляция без системных эффектов — явный тестовый режим
(`bypass-managerd --simulate`).

**Ограничение интеграции приложений.** Оба приложения пока импортируют ядро
напрямую (вендорены в [`apps/`](apps)) и не используют самостоятельный
IPC-клиент — независимое обновление ядра требует перевода приложений на IPC
(аудит c2dbaa8, Q04).

To actually bypass censorship, you install the **application** (tray or
omarchy) — it uses the core for generating configs, subscriptions, checks, and
updates.

**Зачем ядро.** Раньше логика жила в двух приложениях отдельно и дублировалась
(сборка конфигов Xray, разбор ссылок, health-проверки, установка компонентов).
Вынесение общего в одно ядро даёт **одну реализацию, протестированную один раз
на двух платформах**: ядро на чистом Python (только stdlib), платформенная
специфика — в адаптерах.

## Архитектура

Ядро построено по гексагональному принципу («порты и адаптеры»):

```mermaid
flowchart TB
    tray["bypass-tray<br/>Windows · pywebview"]
    omarchy["bypass-omarchy<br/>Linux · CLI + агент"]

    subgraph core["bypass-manager — ядро (Python stdlib)"]
        direction TB
        services["core/services<br/>оркестрация I/O через порты"]
        domain["core/domain<br/>чистая логика: без I/O"]
        platforms["platforms<br/>адаптеры Windows / Linux"]
        services --> domain
    end

    manifest["manifest/components.json<br/>закреплённые версии + sha256"]
    externals["Xray · sing-box · tun2socks<br/>wintun · tgws · zapret · zapret2"]

    tray -->|"внедряет реализации портов"| core
    omarchy -->|"внедряет реализации портов"| core
    platforms --> manifest --> externals
```

- **`src/bypass_manager/core/domain/`** — чистая логика, ноль I/O: функции
  «данные → данные» (сборка конфига Xray, разбор ссылок, политика guard, FSM
  мастера). Всё тестируется офлайн.
- **`src/bypass_manager/core/services/`** — оркестрация ввода-вывода **только
  через порты** ([`Clock`, `Fs`, `Http`, `Net`, `Process`, `Paths`,
  `SecretsStore`, `Notify`, `Locks`](src/bypass_manager/core/services/ports.py)).
  Ядро никогда не зовёт `time`/`winreg`/`netsh` напрямую — только через
  внедрённый порт. **Исключение (аудит c2dbaa8, Q08):** доменный мастер
  (`core/domain/wizard.py`) при отсутствии переданного времени
  (`now=None`) зовёт `time.time()` — шов `Clock` там необязательный, поэтому
  домен не на 100% свободен от системных часов; вызывающий сторона может
  передать время извне.
- **`src/bypass_manager/platforms/`** — адаптеры Windows (элевация, процессы,
  системный прокси, службы, TUN) и Linux (установщик, службы, система) плюс
  примитивы распаковки и атомарной замены комплекта
  ([`archives`](src/bypass_manager/platforms/archives.py),
  [`setpublish`](src/bypass_manager/platforms/setpublish.py),
  [`archive_install`](src/bypass_manager/platforms/archive_install.py)).

Приложения **вендорены** в [`apps/`](apps) (исходные репозитории заморожены),
импортируют ядро и внедряют свои реализации портов; UI строится по контракту
[`docs/CONTRACT.md`](docs/CONTRACT.md).

## Как это работает

Полный путь — от нажатия «Подключиться» в приложении до туннеля:

1. **Компоненты.** Ядро читает [`manifest/components.json`](src/bypass_manager/manifest/components.json)
   — единственный источник правды о версиях и хешах (часть поставки ядра:
   включается в wheel через package-data, резолвер —
   `core/services/manifest.default_manifest_path`). Загрузка из закреплённых
   релизов, **сверка sha256 до распаковки**, атомарная замена комплекта.
2. **Серверы.** Подписка или ссылки (vless/vmess/trojan/ss/socks) разбираются
   доменным парсером; в кэше узлов — только имя/протокол/адрес/порт (ни ссылок
   с ключами, ни URL с токенами).
3. **Конфиг Xray.** [`xraygeneration`](src/bypass_manager/core/domain/xraygeneration.py)
   из серверов, режимов (YouTube/Discord/игры/TUN) и правил маршрутизации строит
   полный конфиг (inbounds/outbounds/routing/DNS). **Сам Xray ядро не запускает**
   — только генерирует конфиг.
4. **Запуск.** Приложение стартует бинарник Xray с конфигом и настраивает системный
   прокси / TUN через **свой** платформенный адаптер.
5. **Надзиратели.** health-пробы дашборда, guard (эскалация переключения серверов
   с бэкоффами), panic («кнопка тревоги» — отключить всё) — логика ядра,
   исполнение приложением.

## Компоненты

Манифест закрепляет версии и sha256 (сверено 09.12.2026):

| Компонент | Назначение | Платформы |
|-----------|------------|-----------|
| [Xray](https://github.com/XTLS/Xray-core) | ядро туннеля (VLESS/VMess/Trojan…) | win · linux (amd64/arm) |
| [sing-box](https://github.com/SagerNet/sing-box) | альтернативный бэкенд | linux |
| [tun2socks](https://github.com/xjasonlyu/tun2socks) + [wintun](https://www.wintun.net) | TUN-режим | windows |
| [tg-ws-proxy](https://github.com/Flowseal/tg-ws-proxy) | прокси для Telegram (WebSocket) | win · linux |
| [zapret](https://github.com/Flowseal/zapret-discord-youtube) / [zapret2](https://github.com/bol-van/zapret2) | обход DPI (подмена TCP-пакетов) | windows / linux |
| [Re-filter](https://github.com/1andrevich/Re-filter-lists) | списки доменов `geosite.dat` | кросс-платформенно |

## Быстрый старт

Ядро — библиотека; для разработки и тестов нужен Python ≥ 3.10:

```bash
python -m venv .venv
# Windows: .venv\Scripts\activate · Linux/Mac: source .venv/bin/activate
pip install -e ".[dev]"          # ядро + pytest/ruff
```

Готовые приложения устанавливаются из своих репозиториев
([bypass-tray](https://github.com/Blazeeers/bypass-tray),
[bypass-omarchy](https://github.com/Blazeeers/bypass-omarchy)).

## Сборка и тесты

Зависимости только для разработки (pytest, ruff); рантайм — чистый stdlib:

```bash
python -m pytest                          # офлайн-тесты ядра
ruff check src tests tools                # линт
python tools/validate_manifest.py          # манифест — путь из резолвера ядра
python tools/ci_xray_goldens.py install   # Xray из манифеста (sha256 до распаковки)
python tools/ci_xray_goldens.py test      # xray -test по golden-конфигам
```

**CI** гоняет все сьюты на матрице: ядро — `ubuntu` + `windows` × Python
3.10–3.13; omarchy — `ubuntu`; tray — `windows`; плюс `xray -test` по
golden-конфигам на обеих ОС. Актуальные числа тестов — в
[STATUS.md](STATUS.md) и в [CI](https://github.com/Blazeeers/bypass-manager/actions).

## Документация

| Документ | О чём |
|----------|-------|
| [PLAN.md](PLAN.md) | план подготовки (фазы 0–6) |
| [STATUS.md](STATUS.md) | реестр готовности и актуальные числа — источник правды о состоянии |
| [docs/CONTRACT.md](docs/CONTRACT.md) | контракт API ядра (действия/аргументы/ответы для обеих ОС) |
| [docs/IPC.md](docs/IPC.md) | протокол IPC v1: демон, клиент, обновлятор, события |
| [docs/decisions.md](docs/decisions.md) | журнал решений (D-001…D-060) |
| [docs/RELEASE.md](docs/RELEASE.md) | процедура релиза |
| [CHANGELOG.md](CHANGELOG.md) | изменения |
| [docs/support/](docs/support) | контракт для ИИ-агентов поддержки |

### Самостоятельные пакеты и установка

Ядро, демон, IPC-клиент и обновлятор — отдельные пакеты. Клиент и
обновлятор самостоятельны (ядро не импортируют):

```bash
pip install -e .                          # ядро + демон (bypass-managerd)
pip install -e ./packages/ipc-client      # IPC-клиент v1 (0.1.0)
pip install -e ./packages/updater         # обновлятор (0.1.0)
# обновлятор + координация с демоном через IPC:
pip install -e "./packages/updater[ipc]"
```

Демон запускается командой `bypass-managerd` (или
`python -m bypass_manager.daemon`); рабочий запуск до интеграции системных
адаптеров не симулирует управление соединением, тестовый режим — флаг
`--simulate` (аудит c2dbaa8, D05).

## Статус

**Версия 0.2.0 — не в релизе.** Фазы 0–6 [PLAN.md](PLAN.md) завершены, ядро
готово и покрыт тестами; тег и публикация — после явного решения владельца
(процедура в [docs/RELEASE.md](docs/RELEASE.md)). Открытые пункты — в
[STATUS.md](STATUS.md).

## Лицензия

[MIT](LICENSE) © 2026 Blazeeers