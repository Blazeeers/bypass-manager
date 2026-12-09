# Промт: создание общего ядра в репозитории bypass-manager

Скопируй этот текст целиком агенту (или разработчику), вместе с приложенным
PLAN.md — он кладётся в корень нового репозитория как файл плана.

---

## Миссия

Создай открытый репозиторий `Blazeeers/bypass-manager` — общее кроссплатформенное
ядро для двух существующих приложений обхода блокировок, и подготовь его структуру
так, чтобы оба проекта могли постепенно перенести в него общую логику:

1. `Blazeeers/bypass-tray` — Windows-версия («Обходы», v2.0.3.1): Python 3.10+,
   трей pystray + web-интерфейс pywebview (WebView2) с Tk-запасом; Xray,
   zapret 2.0 (winws2 + WinDivert, служба Windows), tg-ws-proxy, TUN
   (tun2socks + wintun). Сборка PyInstaller ONEDIR (`dist\Обходы`), ~1686 тестов
   unittest. Ядро `src/bypass_tray/` — 55 модулей, ~34 тыс. строк.
2. `Blazeeers/bypass-omarchy` — Linux/Omarchy-версия (4.1.2): ядро
   `lib/omavpn_core/` — 31 Python-модуль, ~18,5 тыс. строк; CLI (omavpn,
   omavpnctl, omavpn-agent с JSON-RPC на unix-сокете, omavpn-guard — bash);
   QML-виджет в бар Omarchy (`shell-plugin/bypass-status`); Xray + sing-box
   (TUN), zapret/zapret2 (nfqueue), tg-ws-proxy; установка bash-скриптом
   с закреплёнными версиями и sha256. ~1472 теста pytest.

Оба проекта — MIT, автор один, функциональность во многом параллельная
(профили, пресеты, подписки, секреты, журнал, история, трафик, перенос, мастер,
паника, апдейты, статус, health-пробы). Цель — не слияние «одна программа на все
ОС навсегда», а **общее чистое ядро + платформенные адаптеры**, из которого оба
приложения собираются поверх.

## Архитектура (принять как стартовую, спорные места фиксировать в PLAN.md)

```
bypass-manager/
├── PLAN.md                  # план подготовки (приложен)
├── core/                    # ЧИСТЫЙ Python: ноль платформенных импортов
│   ├── config/              # нормализация, миграции, дефолты
│   ├── links/               # парсинг vless/vmess/trojan/ss, подписки, base64
│   ├── profiles/            # каталог профилей, пресеты, шаблоны
│   ├── xrayconfig/          # генерация конфига Xray и правил маршрутизации
│   ├── secrets/             # маскирование ссылок, UUID, ключей
│   ├── health/              # HTTP/TCP-пробы, уровни, вердикты (без сети в тестах)
│   ├── history/             # журнал действий, история уровня, трафик (psutil)
│   ├── transfer/            # экспорт/импорт настроек
│   ├── wizard/              # конечный автомат мастера
│   ├── updates/             # GitHub-теги, сравнение версий, кэш
│   ├── manifest/            # манифест компонентов: версии + sha256 + ассеты
│   ├── panic/               # порядок «Отключить всё» (вызовы адаптера)
│   └── contract/            # контракт API: белый список действий, JSON-схемы
├── platforms/
│   ├── windows/             # winreg, sc.exe, UAC, WinDivert, wintun, pystray
│   └── linux/               # systemd, NM-хуки, polkit/sudo, nfqueue, sing-box
├── manifest/
│   └── components.yaml      # закрепок версий и sha256 (см. PLAN.md §5)
├── tests/                   # общие тесты ядра, офлайн
├── .github/workflows/       # CI: тесты ядра на linux + windows
└── docs/
```

Жёсткие правила ядра:

- В `core/` запрещены `winreg`, `ctypes.windll`, `subprocess` с системными
  командами, `sys.platform`-ветвления по системным вызовам. Всё, что трогает
  систему, — только через интерфейс адаптера (`platforms/base.py`, protocols).
- Тесты ядра — офлайн: сеть, процессы и файлы только во временных каталогах
  (как в обоих существующих проектах).
- Python 3.10+, без внешних зависимостей в ядре (stdlib + psutil в трафике);
  комментарии и сообщения — на русском, как в обоих проектах.
- Лицензия MIT, Copyright (c) 2026 blazeeers.

## Манифест компонентов — ядро идеи «само понимание, куда установлено»

Единственный источник правды о загрузках: `manifest/components.yaml`.
Схема и стартовые данные (закреплённые версии — из install.sh bypass-omarchy
и CI bypass-tray; хеши нужно сверить с GitHub перед фиксацией):

- `xray` — XTLS/Xray-core, v26.3.27: `Xray-windows-64.zip`,
  `Xray-linux-64.zip`, `Xray-linux-arm64-v8a.zip`, `Xray-linux-arm32-v7a.zip`,
  `Xray-linux-arm32-v6.zip`; sha256 уже закреплены в install.sh для linux.
- `sing-box` — SagerNet/sing-box, 1.14.1: `sing-box-1.14.1-linux-{amd64,arm64,armv7,armv6}.tar.gz`.
- `tun2socks` — xjasonlyu/tun2socks, v2.7.0: `tun2socks-windows-amd64.zip`.
- `wintun` — wintun.net, 0.14.1: `wintun-0.14.1.zip`.
- `tgws` — Flowseal/tg-ws-proxy: ассеты `TgWsProxy_windows*`,
  `TgWsProxy_linux_<arch>`; на архитектурах без готовых сборок — сборка из
  исходников в venv (как в bypass-omarchy 4.1.1).
- `zapret` — Flowseal/zapret-discord-youtube (Windows, winws2) /
  bol-van/zapret2 (Linux, релизный архив с тегом и SHA-256).
- `refilter` — 1andrevich/Re-filter-lists (geosite-refilter.dat).

Правила: загрузок «из latest без хеша» в обоих проектах больше нет; установщик
любой платформы делает `sys.platform` + `uname -m`/архитектура exe → выбирает
ассет → сверяет sha256 → атомарная публикация (временный файл + rename,
бэкап прежней версии с лимитом 3). Это закрывает известную дыру Windows-версии
(часовая автоустановка из releases/latest без проверки) и усиливает Linux-версию
(единый манифест вместо разрозненных крепок в install.sh).

## Задача первого этапа (PR #1)

1. Создать репозиторий `bypass-manager` (public, MIT), кладём `PLAN.md` из
   приложения в корень.
2. Скелет каталогов по схеме выше + `pyproject.toml` (имя `bypass-manager`,
   Python ≥3.10, dev-зависимости: pytest).
3. `platforms/base.py`: protocols-интерфейсы адаптера (Services, DpiBypass,
   Tun, SystemProxy, Elevation, Tray, NetworkWatch, Processes) — только
   сигнатуры и докстринги, реализаций пока нет.
4. Первый перенесённый модуль ядра — `core/links/` (парсинг ссылок и подписок):
   взять за эталон `vpn_import.py` + `vpn_subscription.py` из bypass-tray
   (они чище и покрыты), портировать тесты; сравнить с парсингом
   `lib/omavpn_core/vpn.py` и зафиксировать расхождения в PLAN.md §4.
5. `manifest/components.yaml` со стартовыми данными выше + тест-валидатор
   манифеста (структура, обязательные поля, sha256 формата).
6. CI: pytest ядра на ubuntu-latest и windows-latest, офлайн.
7. `docs/CONTRACT.md`: черновик контракта API (белый список действий из
   `api.py` обоих проектов — свести в одну таблицу, расхождения отметить).

## Критерии готовности этапа

- `pytest` ядра зелёный на обеих ОС, тесты офлайн (ни одного сетевого вызова).
- В `core/` нет ни одного запрещённого импорта (проверить grep-тестом).
- Манифест валиден, хеши для xray/sing-box linux-архитектур taken из
  install.sh bypass-omarchy (они там уже закреплены), остальные — помечены
  `sha256: TODO` до сверки с GitHub.
- PLAN.md лежит в корне, PR #1 ссылается на его разделы.

## Чего НЕ делать на первом этапе

- Не трогать существующие репозитории bypass-tray и bypass-omarchy — сначала
  ядро должно существовать и быть зелёным.
- Не мигрировать UI (QML, pywebview, Tk) — это фазы 5–6 по PLAN.md.
- Не вводить sing-box/tun2socks/wintun в код Windows-адаптера — только
  манифест и протоколы.
- Не добавлять внешних зависимостей в ядро.

## Стиль работы

- Русскоязычные комментарии и сообщения об ошибках — как в обоих проектах.
- Каждый модуль ядра — с офлайн-тестами по образцу существующих наборов
  (bypass-tray: unittest + mock; bypass-omarchy: pytest).
- Спорные решения (что брать за эталон при расхождении двух реализаций) —
  фиксировать в PLAN.md §4 таблицей «решение + обоснование», не молча.
