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

## Что это

**bypass-manager** — это **ядро (библиотека)**, а не самостоятельное приложение.
У него нет своего интерфейса, значка в трее или службы: оно хранит общий «мозг»
двух готовых приложений обхода DPI и блокировок, которые собираются поверх него:

| Приложение | Платформа | Интерфейс |
|------------|-----------|-----------|
| **[bypass-tray](https://github.com/Blazeeers/bypass-tray)** | Windows | значок в трее «Обходы» + web-панель |
| **[bypass-omarchy](https://github.com/Blazeeers/bypass-omarchy)** | Linux / Omarchy | CLI `omavpn` + агент + плагин панели |

Чтобы реально обходить блокировки, устанавливают **приложение** (tray или
omarchy) — оно использует ядро для генерации конфигов, подписок, проверок и
обновлений.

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
  внедрённый порт.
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

1. **Компоненты.** Ядро читает [`manifest/components.json`](manifest/components.json)
   — единственный источник правды о версиях и хешах. Загрузка из закреплённых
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
python tools/validate_manifest.py manifest/components.json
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
| [docs/decisions.md](docs/decisions.md) | журнал решений (D-001…D-060) |
| [docs/RELEASE.md](docs/RELEASE.md) | процедура релиза |
| [CHANGELOG.md](CHANGELOG.md) | изменения |
| [docs/support/](docs/support) | контракт для ИИ-агентов поддержки |

## Статус

**Версия 0.2.0 — не в релизе.** Фазы 0–6 [PLAN.md](PLAN.md) завершены, ядро
готово и покрыт тестами; тег и публикация — после явного решения владельца
(процедура в [docs/RELEASE.md](docs/RELEASE.md)). Открытые пункты — в
[STATUS.md](STATUS.md).

## Лицензия

[MIT](LICENSE) © 2026 Blazeeers