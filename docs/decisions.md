# Журнал решений (docs/decisions.md)

Решения по расхождениям двух проектов и по правкам issue #1. Формат:
решение → обоснование → где Applied.

## D-001. Формат манифеста — JSON (issue #1, P0.3)

YAML тянет PyYAML (нарушает «только stdlib»); TOML через `tomllib` —
только с 3.11 при заявленных 3.10. Решение: `manifest/components.json`,
читается stdlib `json`. Applied: manifest/components.json,
tools/validate_manifest.py.

## D-002. src-layout, пакет `bypass_manager` (issue #1, P0.2)

`core/` и `platforms/` в корне — не устанавливаемый пакет; `import core` —
слишком общее имя. Решение: src-layout `src/bypass_manager/`, дистрибутив
`bypass-manager`, SemVer + теги + CHANGELOG. Applied: pyproject.toml,
модель поставки — PLAN.md §6 (потребление пиннутым тегом; submodule —
отложенная альтернатива).

## D-003. Трёхслойное ядро: domain / services / platforms (issue #1, P0.1)

«Ядро без системных вызовов» противоречило составу ядра (traffic, updates,
manifest, health делают I/O). Решение: `core/domain` — чистые функции;
`core/services` — I/O через порты; `platforms/*` — реализации. Правила
импортов проверяет tests/test_import_rules.py (AST, не regexp).

## D-004. Эталон links — bypass-tray; linux-парсинг сверяется в фазе 2

`vpn_import.py` + парсинг `xray.py` чище и покрытее (лимиты 512 КБ/500).
В 4.1.2 парсинг живёт в `bin/omavpn` (`parse_share_links`), а не в
`vpn.py` (обёртка над `run_omavpn`). Расхождения поведения (в т.ч. linux
DC-фиксы) фиксируются golden-тестами в фазе 2. Applied:
core/domain/links (порт), tests/test_links_*.py.

## D-005. Домен не логирует: `_warn_once` убран

В эталоне `parse_vless` предупреждает через `_warn_once` при flow без tcp —
это I/O (журнал). В чистом домене flow отбрасывается молча; предупреждение
поднимает слой сервисов (порт Notify/Logging). Поведение для пользователя
не меняется: ссылка с flow на ws/grpc по-прежнему разбирается без flow.
Applied: core/domain/links/parsing.py::parse_vless; тест
test_flow_is_dropped_without_tcp (без mock'а предупреждения).

## D-006. Протокол `Shell` вместо `Tray` (issue #1, P1)

На Linux нет трея — там бар (Quickshell) через события агента. Протокол
`Shell` описывает оболочку пользователя нейтрально: Windows — pystray-меню,
Linux — события бара. Applied: platforms/base.py::Shell; тест
test_tray_replaced_by_shell.

## D-007. tgws: точный тег 1.10.4; имена ассетов исправлены

`latest-checked` исключён (issue #1, P0.3): закреплён тег `v1.10.4` —
та же версия, что пинит bypass-omarchy (`tgwsproxy/install.sh`). Имена
ассетов сверены с GitHub (релиз v1.10.4): `TgWsProxy_windows.exe` (в плане
v1 ошибочно `TgWsProxy_windows_x64.zip`), `TgWsProxy_linux_amd64` — сырой
бинарь без архива; linux-arm64 ассета у релиза НЕТ — работает
build-from-source fallback (как в bypass-omarchy 4.1.1). Applied:
manifest/components.json.

## D-008. Хеши манифеста сверены с GitHub 09.12.2026

Все ассеты xray (5 архитектур), sing-box (4), tun2socks, wintun, tgws (2)
скачаны из закреплённых релизов, sha256 посчитаны локально
(`sha256sum`). Закреплённые в install.sh bypass-omarchy хеши (xray
linux/amd64, sing-box linux/amd64, tgws linux/amd64) — совпали. wintun —
вне GitHub (wintun.net), хеш посчитан локально, источник помечен в
манифесте. TODO остались только там, где не закреплена сама версия:
zapret (windows/linux), refilter. Чек-лист §5.2.1 закрыт для всех
ассетов текущих закреплённых версий.

## D-009. Строки ядра — «всё по-русски» (issue #1, P2)

Оба проекта русскоязычные; сознательное решение до первого общего модуля
с пользовательским текстом: русские строки без каталогов переводов. Если
появится локализация — английские ключи + каталоги; решение пересмотреть
до фазы 4 (поведение с текстами вердиктов).

## D-010. Линт: line-length 88, UP012 игнорируется

Портированный код из bypass-tray выдерживает максимум 86 символов;
пероформат эталона нарушил бы правило фазы 2 («копирование без правок»).
`encode("utf-8")` оставлен явным (UP012) — читаемость. Applied:
pyproject.toml [tool.ruff].

## D-011. `urllib.parse` разрешён в домене

Запрет для домена — на сетевой I/O (`urllib.request`, `urllib.error`,
`http.client`), а не на весь `urllib`: `urllib.parse` — чистый синтаксис
URL, без которого разбор ссылок немыслим. Applied:
tests/test_import_rules.py::DOMAIN_FORBIDDEN.

## D-012. Потребление ядра приложениями — пиннутый тег (PLAN.md §6)

Первоначально: приложения пинят тег `bypass-manager` (не submodule —
слишком много трения для двух репозиториев одного автора); рассинхрон
ловит ночной CI приложений против `bypass-manager@main`. Решение
пересмотреть, если теги окажутся неудобны к фазе 5.

**ЗАМЕНЕНО D-016 (09.12.2026):** монорепо — приложения вендорены в
bypass-manager, отдельные потребители тега не планируются.

## D-013. Порт `Locks` для сериализации обновлений (§5.4.2)

Публикация одного компонента сериализуется локом; механика платформенная
(flock на Linux, мьютекс/лок-файл на Windows), реализация — в адаптерах,
ядро использует только `acquire`/`release`. Девятый порт добавлен в фазе 1
по необходимости §5.4. Applied: core/services/ports.py::Locks,
core/services/manifest/installer.py.

## D-014. Граница фазы 1: файловая публикация одного ассета

Ядровой загрузчик ставит ОДИН ассет компонента: загрузка → sha256-сверка
до публикации → staging в том же каталоге → атомарная замена одним
rename; обрыв записи не оставляет полуправого файла, параллельный запуск
отклоняется локом, занятый файл — честный отказ (§5.4.5, процесс не
убиваем), прежний файл сохраняется бэкапом (лимит 3). Распаковка архивов
(xray zip, sing-box tar.gz) и переключение комплекта «бинарник+гео-базы»
(junction/symlink) — забота платформенных адаптеров (фаза 5); компоненты
платформенной формы (zapret, refilter) ядро честно не ставит. Applied:
core/services/manifest/, tests/test_manifest_installer.py.

## D-015. URL загрузок и нормализация тега

GitHub-релизы — по закреплённому тегу; wintun — через `url_base` (вне
GitHub). «latest» источником установки никогда не бывает (§5.5.2).
Нормализация (обновлено 09.12.2026): явный `release_tag` в манифесте
перекрывает нормализацию — у части проектов теги без префикса `v`
(zapret-discord-youtube `2.0.0`, Re-filter-lists `25112026`); без
`release_tag` применяется `pinned` с префиксом `v` (XTLS, SagerNet —
`v<версия>`; tun2socks закреплён как `v2.7.0` — двойного `vv` не будет).
Applied: core/domain/manifest.py::asset_url, manifest/components.json.

## D-016. Монорепо: приложения вендорены в bypass-manager (решение
владельца, 09.12.2026)

Исходные репозитории bypass-tray и bypass-omarchy заморожены: изменения
в них не вносятся. Рабочие копии — снапшоты без истории:
`apps/bypass-tray` — v2.0.3.1 (commit def3d8b), `apps/bypass-omarchy` —
v4.1.2 (commit 073db4f). История — в исходных репозиториях; там же
ведётся переписка по приложениям. Внедрение ядра (подключение
загрузчиков, адаптеры фазы 5) — в монорепо. Общий CI гоняет сьюты обоих
приложений на штатной ОС: tray — windows-latest (часть тестов
платформозависима: schtasks XML, winreg, CRLF — на Linux они падают
закономерно, это не регрессия), omarchy — ubuntu-latest. Заменяет
модель потребления «пиннутый тег» (D-012) и правит §6/§12 PLAN.md.

## D-017. Шов интеграции bypass-tray с ядром (фаза 1, шаг A, 09.12.2026)

Первое внедрение — путь `xray.ensure_core/_download_core`:

- Точка входа — `apps/bypass-tray/src/bypass_tray/manager.py`:
  `fetch_verified_asset(component, dest)` со настоящими портами
  (Http — urllib, Fs — pathlib с `os.replace`, Locks — лок-файл
  portable); пути манифеста: env `BYPASS_MANAGER_MANIFEST` → PyInstaller
  bundle (`sys._MEIPASS`) → поиск вверх от модуля (в монорепо находит
  корневой `manifest/components.json`).
- Импорт manager в `xray.py` — **ленивый** (внутри функции): tray не
  ломается, если ядро не установлено; любая неудача загрузки сохраняется
  по старому контракту (`False` → ensure_core вернёт None).
- Транспорт оставлен на `urllib` сознательно: моки `urlopen` в сьютe
  tray продолжают работать.
- `CORE_URL` в xray.py ВОССТАНОВЛЕН после удаления: `components_auto`
  (часовая автоустановка, второй путь загрузки) ещё использует его —
  «по одному модулю за раз»: миграция components_auto/install_zapret/
  install_tgws/blocked на manager — шаг B фазы 1. Дыра «latest без
  хеша» через components_auto закрывается там же.
- CI apps-tray ставит ядро (`pip install -e .`) перед прогоном сьютa.
- Проверка интеграции: полный tray-сьют 1381 тест, список падений
  идентичен базовому (62 платформозависимых), новых падений ноль
  (сверка диффом с оригинальным деревом v2.0.3.1).

## D-018. Шаг B: все пути загрузок tray — на манифест (09.12.2026)

Продолжение D-017; закрывает приёмку фазы 1 для Windows
(ensure_core/install_zapret/install_tgws/blocked.update):

- **Манифест**: сплит `zapret` → `zapret` (форма `assets`, windows/amd64,
  тег числовой `2.0.0`) + `zapret2` (форма `file`, linux, `v1.0.8`,
  `mode: manual` — автоустановки нет, только проверка+хеш). Платформенная
  форма sub-словарей из манифеста ушла; ветка в установщике сохранена для
  будущего.
- **Ядро**: ComponentInstaller поддерживает форму `file` (repo/file/
  release_tag/pinned/sha256 на верхнем уровне). Порядок проверок:
  форма → pinned → имя файла → sha256 → только потом URL (цикл 1:
  голый ValueError из asset_url не должен просачиваться вместо
  ManifestError).
- **Tray**: шов `_fetch_verified`/`_pinned_version` в каждом мигрированном
  модуле (components, components_auto, blocked) с ленивым импортом
  manager — тесты подменяют шов, приложение не ломается без ядра.
  Мигрированы: `install_zapret`, `install_tgws`, `update_zapret`,
  `_install_xray` (часовая автоустановка), `blocked.update`. Удалены
  мёртвые `xray.CORE_URL`, `blocked.SOURCE_URL`,
  `components_auto._download`.
- **Информационные пути** оставляют `latest_asset` намеренно (§5.5.2:
  «latest» — только информация «что вышло»): `latest_zapret_release`
  (бейдж обновления) и `_update_zapret_isolated` (проверка релиза без
  установки).
- Прогресс-коллбэки (`progress`) сохранены в сигнатурах для совместимости
  API; загрузчик манифеста не репортит пошагово (зафиксировано в докстрингах).
