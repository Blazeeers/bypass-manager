# BASELINE — исходное состояние проекта (инвентаризация)

- **Исходный commit SHA:** `6c354b78ef5580f36fa00ebe1c3b1f518d20b246`
  (ветки `main` и `Go-migration` на момент инвентаризации указывают на него).
- **Дата инвентаризации:** 14.12.2026.
- **Ветка работы:** `Go-migration` (создана на основе `main`, tree clean).

## Версии инструментов

| Инструмент | Версия |
|------------|--------|
| git | 2.55.0.windows.3 |
| Go | go1.27.4 windows/amd64 (установлен в ходе подготовки, winget `GoLang.Go`) |
| Python (venv проекта) | см. вывод ниже |

Python-версия и результаты проверок зафиксированы в
[SETUP-REPORT.md](SETUP-REPORT.md).

## Структура Python-проекта (фактическое состояние)

Монорепо `bypass-manager` v0.2.0 (не в релизе; фазы 0–6 PLAN.md завершены):

| Каталог | Назначение |
|---------|------------|
| `src/bypass_manager/core/domain/` | чистая логика без I/O: blocked, config, guard, health, links/{import_input,parsing}, manifest, migrate, panic, presets, profile_templates, routes, secrets, transfer, updates, versions, wizard, xrayconfig, xraygeneration |
| `src/bypass_manager/core/services/` | оркестрация I/O через порты: guardheal, healthprobe, manifest/{errors,installer,loader}, migrate, panicrun, ports, subcache, updatescheck |
| `src/bypass_manager/daemon/` | локальный IPC-сервис JSON-RPC 2.0: context, dispatcher, errors, events, handlers, jobs, journal, jsonrpc, protocol, registry, state, transport, update_guard |
| `src/bypass_manager/manifest/` | `components.json` — закреплённые версии и sha256 компонентов |
| `src/bypass_manager/platforms/` | адаптеры: archives, archive_install, base, common, setpublish, store; linux/{installer,services,system}; windows/{elevation,processes,proxy,services,tun} |
| `packages/ipc-client/` | самостоятельный IPC-клиент v1 (0.1.0): client, errors, framing, protocol, transport |
| `packages/updater/` | самостоятельный транзакционный обновлятор (0.1.0): coordinator, phases, policy, releases, server, updater |
| `apps/bypass-tray/` | Windows-приложение (значок трея + web-панель), вендорено |
| `apps/bypass-omarchy/` | Linux/Omarchy-приложение (CLI `omavpn` + агент + плагин панели), вендорено |
| `tools/` | CI-утилиты: stats, validate_manifest, gen_ipc_registry, ci_xray_goldens, ci_wheel_check, ci_daemon_e2e, contract_table, capture_goldens_* |
| `tests/` | офлайн-тесты ядра (~60 модулей + корпусы + goldens) |
| `.github/workflows/ci.yml` | Python-CI: ядро (ubuntu+windows × Python 3.10–3.13), apps-tray (windows), apps-omarchy (ubuntu), xray-test, wheel-e2e |
| `docs/` | CONTRACT.md, IPC.md, DESIGN.md, decisions.md (D-001…D-060), RELEASE.md, inventory/, support/ |
| `contracts/ipc/` | IPC-контракты |

## Публичные API и CLI

- Ядро — библиотека (`bypass_manager`), публичный контракт действий —
  [docs/CONTRACT.md](../CONTRACT.md).
- Демон — команда `bypass-managerd` / `python -m bypass_manager.daemon`,
  JSON-RPC 2.0, транспорт: Unix-сокет (Linux) / TCP-loopback (Windows) —
  [docs/IPC.md](../IPC.md).
- IPC-клиент — пакет `bypass_manager_ipc` (0.1.0).
- Обновлятор — пакет `bypass_manager_updater` (0.1.0), CLI через `__main__`.
- Приложения: tray — GUI; omarchy — CLI `omavpn` + агент.

## Доменные модели и бизнес-логика

Разбор ссылок (vless/vmess/trojan/ss/socks + аддитивные транспорты omarchy),
генерация и трансформация конфигов Xray, маршрутизация (routes), пресеты и
сценарии, wizard-FSM (обе модели: omarchy + tray), health-вердикты, guard
(эскалация с бэкоффами), panic, миграция данных, перенос настроек
(transfer), сравнение версий (два алгоритма), secrets, blocked (GeoSiteList),
манифест компонентов (sha256 до распаковки, атомарная замена).

## Системные адаптеры и IPC

- Windows: элевация (UAC), процессы, системный прокси (реестр/netsh),
  службы, TUN (wintun/tun2socks).
- Linux: установщик, службы (systemd/pkexec), система, sing-box TUN,
  zapret2, опрос шлюза.
- IPC: JSON-RPC 2.0 поверх Unix-сокета/TCP, журнал операций, события,
  jobs, update_guard.

## Хранение состояния

JSON-файлы в каталогах приложения/ядра (%APPDATA% XDG), FileSecretsStore
(межпроцессная блокировка .lock-файла), манифест components.json,
журнал демона, goldens-корпусы в `tests/`.

## Обработка ошибок

Типизированные ошибки домена (WizardError, PresetError, RuntimeError-
семантика links), коды ошибок IPC (error_codes в реестре), FEATURE_UNAVAILABLE
для неподключённых действий, fail-closed принципы (аудиты D-серии).

## Существующие тесты

- Ядро: ~1100+ офлайн-тестов pytest (корпуса links/routes/presets/wizard/
  health/guard/updates/transfer/migrate + goldens xraygeneration/xrayconfig).
- apps: tray unittest (~1388), omarchy pytest (~1527).
- CI-проверки: правила импортов, реестр IPC, валидатор манифеста,
  xray -test golden, wheel-e2e.

## Известные ограничения и незавершённое

1. **Системные адаптеры демона не подключены** (этап P7): рабочий запуск
   не симулирует управление соединением; `connection.control`/`checks`/
   `panic` отвечают `FEATURE_UNAVAILABLE` (README, аудит c2dbaa8 D05).
2. **Приложения не используют IPC-клиент**: импортируют ядро напрямую
   (аудит c2dbaa8 Q04); независимое обновление ядра требует перевода.
3. **Релиз не опубликован**: v0.2.0 — тег и публикация после явного решения
   владельца (docs/RELEASE.md).
4. Шов Clock в wizard (домен не на 100% свободен от системных часов, Q08).
5. Двойной резолвер sing-box (linux-TUN) не объединялся (§16).

## Результаты проверок на момент инвентаризации

См. [SETUP-REPORT.md](SETUP-REPORT.md) (раздел «Результаты проверок»):
прогон Python-тестов ядра, Go-проверки, CI-ревизия.

## Замечание для переноса

Python-реализация — исторический эталон поведения. Известные ошибки
Python-реализации (в т.ч. перечисленные выше ограничения) не становятся
обязательным поведением новой Go-реализации; расхождения фиксируются в
`go/contracts/parity.tsv` (колонка known_divergences).