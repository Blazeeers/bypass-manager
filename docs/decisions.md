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

## D-019. Шаг C1: установщики omarchy читают пины из манифеста (09.12.2026)

Продолжение D-017/D-018; закрывает linux-часть приёмки фазы 1
(«install.sh — на чтение манифеста») в доступном объёме:

- **Хелпер** `apps/bypass-omarchy/bin/manifest-read.py`: манифест +
  архитектура → shell-присваивания `MAN_XRAY_*`/`MAN_SB_*`/`MAN_TGWS_*`
  для eval. Поиск манифеста: `--manifest` → `$BYPASS_MANAGER_MANIFEST` →
  поиск вверх от хелпера. Коды: 0 — пины; 1 — нет манифеста/схемы;
  2 — неизвестная архитектура (явно заданная `--arch` НЕ откатывается на
  uname — смоук цикла 1 поймал обратное); 3 — TODO-хеш/незакреплённая
  версия (§5.2.1).
- **install.sh**: манифест-блок после `verify_sha256` (до маркерного
  блока); дефолты версий `env > манифест > хардкод`; внутри
  assets-by-arch паттерн `${MAN_*:-фолбэк}` — маркерный тест
  test_install_arch_assets.py остаётся герметичным и не менялся.
- **Фолбэки сохранены** (хардкод-хеши в блоке): при недоступном
  манифесте поведение прежнее; тест дрейфа сверяет фолбэки с манифестом
  по всем четырём архитектурам — молчаливый разъезд невозможен.
- **guard SB_ASSET**: имя ассета sing-box содержит версию — имя
  манифеста применяется только если версия тоже из манифеста;
  env-переопределение `SB_VER` строит имя само (иначе URL уехал в 404 —
  найдено в цикле 1).
- **tgwsproxy/install.sh**: тот же приём; arm64 без ассета релиза →
  пустые пины → сборка из исходников (существующее поведение сохранено);
  иконка вне манифеста (не менялась).
- **Отказ без манифеста**: самостоятельный запуск install.sh вне
  монорепо больше не работает — монорепо-дисциплина (решение владельца
  09.12.2026); обход — `$BYPASS_MANAGER_MANIFEST`.
- **C2 (полная бутстрап-цепочка §5.3: sha256 архива ядра → распаковка →
  манифест) — после упаковки ядра** (стыкуется с фазой 1+); тегов
  релиза пока нет по решению владельца.

## D-020. Фаза 2, подшаг 2A: листовые модули secrets и сравнение версий (09.12.2026)

- `core/domain/secrets.py` — копия из bypass-omarchy 4.1.2 (суперсет
  tray: маскировка ссылок подписок в свободном тексте, `__all__`);
  29 чистых тестов tray проходят против omarchy-реализации БЕЗ изменений
  — совместимость поведения обоих проектов подтверждена юнионом тестов,
  golden-конфликтов нет. Интеграционный класс ActivityRedactionTests
  (журнал activity) оставлен в приложении намеренно — он тестирует
  модуль приложения, не ядра.
- `core/domain/versions.py` — `version_key` по алгоритму omarchy
  (суперсет: «Xray 26.3.27 (…)», «sing-box version 1.14.1»,
  четырёхчастная «4.0.11.1», «1.0.8-1») + публичный шов `version_gt`
  (в приложениях сравнение кортежей живёт в двух местах). Юнион
  тест-кейсов tray и omarchy — `tests/test_versions.py`.
- Приложения НЕ менялись (переключение — фаза 5): tray-сьют = базовые
  62 падения (дифф пуст), omarchy — 1527 passed.
- План фазы 2: 2A secrets+версии (этот) → 2B blocked-валидация →
  2C presets-данные → 2D transfer → 2E links-остаток (подписочный
  кэш — сервисный, нужны порты; вероятнее фаза 4).

## D-021. Фаза 2, подшаг 2B: blocked-валидация в ядро (09.12.2026)

- `core/domain/blocked.py` — чистый protobuf-разбор GeoSiteList из
  bypass-tray `blocked.py` (копирование без переписывания:
  `read_varint`/`take`/`skip_field`/`parse_site`/`parse_bytes`); прикладные
  части (пути, stat-кэш, `_xray_test`, состояния, загрузка) НЕ портились.
- Добавлен `is_valid(data, *, min_size, min_count)` — пороги явные:
  в tray это `MIN_SIZE=1_000_000`/`MIN_COUNT=50_000`; ядро их не навязывает.
- Тесты: 19 (синтетический protobuf + сценарии smoke-тестов tray «обрезанный
  файл»/«мусор с сигнатурой»); сверка с РЕАЛЬНЫМИ данными
  `data/geosite-refilter.dat` (1.74 МБ, 81395 доменов): tray `_parse` и
  core `parse_bytes` — идентичный результат; `_valid` == `is_valid`.
- Приложение не менялось (переключение `blocked._parse/_valid` на ядро —
  фаза 5); tray-сьют = базовые 62 (дифф пуст), omarchy = 1527.
- План фазы 2: 2A ✓ → 2B ✓ → 2C presets-данные → 2D transfer →
  2E links-остаток.

## D-022. Фаза 2, подшаг 2C: пресеты и шаблоны профилей (09.12.2026)

Ревью-разведка показала: семантика пресетов двух проектов РАСХОДИТСЯ
(кандидаты в golden-тесты, как routes/health/wizard):

- tray: ``apply(cfg, id) -> НОВЫЙ словарь`` (cfg не меняется), активный
  сценарий — по matching значений; каталог из 4 пресетов + сценарии для
  новичков (values/files/restart/warn — привязка к zapret-файлам);
- omarchy: ``apply(settings, id)`` мутирует на месте + ``scenario_snapshot``
  + список ``changed``; активный — по снимку; ``PresetError`` на неизвестный
  id; 2 сценария («Просто работает», «Максимум»).

Что сделано в 2C (чистый leaf без слияния семантик):

- ``core/domain/presets.py`` — копия omarchy-модуля с ЕДИНСТВЕННОЙ
  адаптацией: ``DEFAULT_SETTINGS`` приложения → явный параметр ``defaults``
  (ядро не импортирует конфиг приложения). Механический дифф против
  оригинала: только параметр и 4 места вызова — логика идентична.
  Юнион-тесты: 10 перенесённых omarchy-кейсов + 3 новых на параметр
  ``defaults`` (включая нормализацию строк «TRUE» как в конфиге).
- ``core/domain/profile_templates.py`` — побайтовая копия tray
  ``profile_templates.py`` (10 шаблонов; модуль чист — только
  ``__future__``); докстринг — провенанс. Тесты: 6 (каталог, описания,
  tun-флаги, get, копии из ``list_templates``).
- Каталог tray (4 пресета + сценарии) и слияние apply/active — ФАЗА 4 по
  golden-тестам обеих семантик; ``custom_profiles.validate/create`` —
  фаза 4/5 (прикладные, 684 строки с I/O).
- Приложения не менялись: tray-сьют = базовые 62 (дифф пуст), omarchy =
  1527 passed; ядро = 195 passed.

## D-023. Завершение фазы 2: переносы отложены, где метод «копирование» неприменим (09.12.2026)

Разведка 2D (transfer) и 2E (links-остаток) показала: их метод из §9
«копирование + переименование импортов» НЕприменим — зависимости ещё не
существуют в ядре:

- **transfer**: tray `transfer.py` (333 строки) тянет ``config``/``networks``
  /``routes``; omarchy `transfer.py` (660 строк) — ``config``/``paths``/
  ``store.backup_file``/``secrets``. Семантики разошлись (tray: safe/full +
  бэкап + `_coerce_setting`; omarchy: состояние подписки + canonical +
  лимиты 512 КБ/500). Конфиг и маршруты — фаза 4, пути/склад — фаза 5.
  Перенос: **фаза 4** по golden-тестам обеих семантик (экспорт/импорт).
- **links-остаток** (`vpn_subscription.py`, 137 строк): кэш-файл, привязанный
  к ``config.config_dir()/atomic_write`` + ``activity.log`` — это сервисный
  дизайн (порты Fs/Paths/Notify), а не копия. Перенос: **фаза 4/5** как
  сервис с портами.
- **слияние семантик пресетов** — уже отложено в фазу 4 (D-022).

Итого фаза 2 закрыта в чистом объёме: перенесены secrets, version_key/version_gt,
blocked-валидация, механика пресетов (omarchy + defaults), шаблоны профилей
(tray) — 5 модулей, 73 теста юниона/адаптации. Отложено с причинами:
transfer, links-остаток, слияние пресетов → фаза 4; пути/склад/кэш → фаза 5.

## D-024. Фаза 3, подшаг 3A: xrayconfig — трансформация из монолита + golden-механика (09.12.2026)

- `core/domain/xrayconfig.py` — честное извлечение трансформации
  `build_xray` из `bin/omavpn` (omarchy 4.1.2, строки 3063–3192 +
  хелперы `_num/_strip_balancers/_fix_balancer_fallback/_balancer_covers_nodes/
  _balancer_selects_nodes/_as_selectors/_selector_matches`). Отличия от
  монолита — только четыре, все задокументированы в докстринге модуля:
  (1) константы портов/тегов — параметрами (дефолты = значения
  монолита: 10808/10809/10810/telegram-api/api.telegram.org/
  telegram-api-block); (2) `warn(...)` → возвращаемый список
  `warnings`; (3) ноды — `list[str]` тегов (монолит: словари из
  `nodes()`); (4) проверка границ профиля осталась в приложении
  (она про `get_configs`). Путь логов — параметр `xray_log`
  (монолит: `STATE / "xray.log"`, прикладной путь).
- **Golden-механика** (новая для проекта): `tools/capture_goldens_xrayconfig.py`
  грузит вендоренный монолит через `SourceFileLoader` со стабами
  `get_configs/nodes/warn`, HOME фиксируется до импорта (XRAY_LOG
  вычисляется на уровне модуля — иначе golden зависел бы от машины),
  и САМОВЕРИФИЦИРУЕТСЯ: расхождение монолита с ядром прерывает захват.
  Итог: `tests/goldens/xrayconfig_transform.json` — 6 сценариев
  (явная нода + конфликт telegram-api inbound; «Авто» с покрытием
  селектора и починкой fallbackTag; непокрытие → первая нода;
  balancerTag без balancers; нет нод + правило балансировщика;
  нет нод и балансировщика → block-only fail-closed).
- `tests/test_xrayconfig.py`: 6 golden-сверок + живое сравнение с
  монолитом (защита от дрейфа: вендор изменился — перезахват и разбор
  причин) + 3 юнита хелперов. Самосвертка поймала реальное расхождение
  при написании: индексация `nd[i]["tag"]` при тегах-строках (7 мест).
- Сокс-часть links (socks/socks5 + явная ошибка неподдерживаемых схем)
  — **3A.2, отдельным подшагом**: семантика расходится (монолит
  бросает RuntimeError со списком схем; наш parse_input молча
  предупреждает) — нужны golden-тесты и решение, как в D-022.

## D-025. Фаза 3, подшаг 3A.2: links — надмножество из монолита (socks, явные ошибки) (09.12.2026)

Эталон для vless/vmess/trojan/ss остаётся tray/ядро (фаза 0, эквивалентность
перепроверена скриптом: 0 расхождений). Из монолита ``bin/omavpn``
(``_SHARE_PARSERS``/``parse_share_links``) взято надмножество:

- ``parse_socks`` — форма дескриптор ядра; форма outbound и дефолтный порт
  1080 — из ``_parse_socks`` монолита. Эквивалентность — структурный
  golden (4 ссылки: outbound/имя/inbounds совпадают побайтово).
- Схемы ``socks``/``socks5``/``shadowsocks`` (алиас ss) — в
  ``SUPPORTED_SCHEMES``/``_LINK_SEPARATOR``/``parse_link``.
- ``SHARE_LINK_UNSUPPORTED`` = {hysteria2, hy2, hysteria, tuic, wireguard,
  wg} — константа монолита.
- ``parse_share_links`` — семантика монолита: ``#``/пустые/без ``://``
  пропускаются; неподдерживаемые схемы — в множество; пустой результат +
  неподдерживаемые есть → ``RuntimeError`` со списком схем (отсортированным);
  ошибки парсеров ПРОПАГАГИРУЮТСЯ.

Расхождения монолита (задокументированы, эквивалентность НЕ заявляется):
vless — flow сохраняется без tcp-проверки (ядро отбрасывает для не-tcp),
``_stream_settings`` свои правила (h2→http, sni/peer/host-фолбэк,
allowinsecure, reality/xtls→reality, spx), fingerprint без дефолта
"chrome" (у ядра есть); vmess — разбор проще (нет нормализаций ядра);
ss — нет SIP002-плагина (ядро имеет) и нет проверки порта (ядро имеет);
socks — пустой хост монолит принимает (пустой адрес в конфиге), ядро
отклоняет (ValueError). Эталон ужесточения — ядро (§4).

Форма ``parse_share_links`` — дескрипторы ядра (``parse_link``), а не
полные конфиги монолита (``remarks``/``inbounds``/``outbounds`` с
прикладными дефолтами): обвязка — дело приложения, фаза 3E. Текст ошибки
``parse_link`` о неподдерживаемых расходится намеренно (надмножество
схем); скрипт эквивалентности трактует пару сообщений как
тип-эквивалентную (записан в скрипт).

Тесты: 19 (``tests/test_links_socks.py``) — юниты parse_socks, конвейер
links_from_text/parse_input, семантика parse_share_links, эквивалентность
socks с монолитом.

## D-026. Фаза 3, подшаг 3B: генерация конфига Xray из tray `build_config` (09.12.2026)

- `core/domain/xraygeneration.py` (779 строк) — честное извлечение
  `build_config` (340 строк, 18 параметров) и его замыкания зависимостей из
  bypass-tray v2.0.3.1: хелперы (`_proxy_targets`, `_dns_section`,
  `_ordered_outbounds`, `_normalise_domains`, `_domain_rule`,
  `_server_identity/_server_tag/_find_server/_server_outbound`,
  `_is_ip_like`), константы доменов/DoH/verify (`PROXY_DOMAINS`,
  `YOUTUBE/DISCORD_STREAM_DOMAINS`, `DISCORD_GROUP`, `VERIFY_HOST`,
  `DOH_IPS`, `DNS_RU_SERVER`, `DNS_DOH_SERVERS`), `BuiltConfig` (dict +
  `.warnings`).
- **Метод — механическое извлечение**: одноразовый скрипт берёт блоки через
  ast по точным границам узлов (+прилегающие комментарии), швы — явным
  списком замен. Сверка: 30 блоков побайтово идентичны оригиналам после
  швов; 2 документированные формат-нормы (перенос `PROXY_DOMAINS`,
  скобки в `_server_tag` — 90→88 симв.) — семантика не тронута.
- **Швы** (отличия ядра от tray):
  1. `_proxy_targets`: `servers=None` → пустой список (в tray — кэш
     `cached_servers()` приложения); приложение передаёт кэш явно (3E).
     Поведение шва задокументировано тестом: честный откат на текущий
     сервер с предупреждением, конфиг собирается.
  2. `_server_outbound`: `parse_link` — из `core/domain/links` (эквивалентность
     tray-парсеру проверена в фазе 0).
  3. Копии tray ДО слияния фазы 4: `routes.clean_domain/
     normalize_user_domain/normalise_routes/SERVICE_DOMAINS/_KEEP_PREFIXES/
     _REGEX_PREFIXES` и `config.ROUTING_MODES/DISCORD_VIA_MODES/
     normalise_routing_mode/normalise_discord_via` — в фазе 4 маршруты
     объединяются по golden-тестам обеих сторон; копия tray — база
     tray-стороны.
  4. Ленивые `from . import routes` / `config.*`-вызовы → локальные копии
     того же модуля.
- **Goldens** (`tests/test_xraygeneration.py`, 19 тестов): живое сравнение
  core и tray `build_config` на корпусе из 16 кейсов (blocked/all, TUN,
  youtube/discord/game/stream-флаги, приоритетные домены, dns_hosts,
  кастомные порты, аудит-домены, user_routes v1/v2/пусто/неизвестный
  сервер, сервер из ссылки — разбор через parse_link, blocked_rule) +
  2 структурных (порядок geoip:telegram выше geoip:ru; первый outbound —
  маршрут по умолчанию) + 1 шов-тест. Выход (конфиг + предупреждения)
  совпадает побайтово.
- Приложения не менялись (переключение — 3E); ядро 243 passed.

## D-027. Фаза 3, подшаг 3C: суперсет-аудит §9 и замороженные goldens генерации (09.12.2026)

**Аудит списка суперсета из PLAN.md §9 (фаза 3):**

| Пункт | Где покрыт | Тест |
|---|---|---|
| режимы blocked/all | `xraygeneration.build_config` (routing_mode; первый outbound — маршрут по умолчанию) | корпус all_mode/blocked_default + структурный first_outbound |
| TUN-правила | build_config `tun_enabled`: :53→dns outbound, direct только private, dns-секция DoH, AsIs | корпус tun |
| DNS-inbound | tray-TUN: правило :53 + dns outbound (DoH-апстримы) + `_dns_section` (DoH-серверы, bootstrap-hosts, ru-резолвер) — в 3B. **Двойной резолвер sing-box (bin/omavpn build_singbox, hijack-dns) — linux-TUN: по §16 TUN не объединяется**, конфиг sing-box — адаптер/фаза 5 | корпус dns_hosts/tun |
| bot-api правила до Re:filter | трансформация (api_rules ПЕРЕД существующими, 3A) + генерация (правило api.telegram.org до blocked_rule, 3B) | goldens трансформации + корпус |
| telegram-api вход 10810 fail-closed | трансформация (3A): блок-правило, когда выхода нет | goldens 3A (block-only кейс) |
| verify-host через proxy | build_config: правило VERIFY_HOST → proxy (всегда) | корпус (во всех кейсах) |
| geoip:telegram выше РФ | build_config: порядок правил | структурный telegram_above_ru |
| свои сервера правил v2 | user_routes v2 + `_proxy_targets` (отдельный outbound на сервер правила, устойчивый тег) | корпус server_from_link/unknown_server_rule |
| golden-конфиги | замороженные goldens: трансформация (6, 3A) + генерация (16, 3C) + живые сравнения как защита от дрейфа | test_xrayconfig/test_xraygeneration |
| xray -test на обеих ОС (CI ставит ядро из манифеста) | **3D — следующий подшаг** | — |
| битый конфиг не затирает рабочий | атомарная публикация установщика ядра (staging + одиночный rename, шаг B) + путь записи приложения (3E) + xray -test (3D) | тесты манифеста (шаг B) |

**Замороженные goldens генерации** (3C): `tools/capture_goldens_xraygeneration.py`
— захват вывода tray `build_config` для корпуса кейсов с самосверткой
(расхождение tray/ядро прерывает захват) → `tests/goldens/xraygeneration_corpus.json`
(16 кейсов). Источник входов — `tests/xraygen_corpus.py` (единый для теста
и захвата — goldens и живое сравнение не могут разъехаться). Тесты:
замороженные goldens (без зависимости от tray) + живое сравнение
(защита от дрейфа) + структурные + шов-тест = 35.

Попутный фикс цикла 1: `test_first_outbound_is_default_route` после
рефакторинга вызывал кейс all_mode с пустым переопределением (ожидал
proxy, получал direct) — переданы собственные overrides кейса.

## D-028. Фаза 3, подшаг 3D: CI `xray -test` по golden-конфигам на обеих ОС (09.12.2026)

- `tools/ci_xray_goldens.py` — две фазы:
  - `install`: xray ставится **из манифеста** механизмами ядра
    (валидация `domain.manifest.validate`, `detect_platform`, `asset_url` —
    закреплённый тег; «latest» не используется), sha256 сверяется ДО
    распаковки, несовпадение — отказ; каталог: `RUNNER_TEMP`/tempdir;
  - `test`: материализация 22 golden-конфигов (трансформация 3A — 6 +
    генерация 3C — 16) во временный каталог, правка `log.error`
    (детерминированный путь захвата для CI непригоден), запуск
    `xray -test -c <config>` с `XRAY_LOCATION_ASSET` на каталог
    geo-файлов (паттерн tray `blocked._xray_test`).
- CI-задача `xray-test` (матрица ubuntu+windows, timeout 20 мин):
  install → test. «Битый/чужой ассет» роняет установку — приёмка §9
  «битый конфиг не затирает рабочий» получает CI-щит на стороне ядра.
- **Живое подтверждение ценой находок** (цикл 1): первый локальный прогон
  дал 0/22 — живое `xray -test` мгновенно обнажило неполноту фикстур:
  vless-пользователи без `encryption: "none"` (обе наборы фикстур),
  балансировщик без `tag` (трансформация), ссылка с `security=tcp`
  (генерация, `server_from_link` — у Xray security только none/tls/
  reality). Фикстуры исправлены на реалистичные, golden перезахвачены
  (самосвертка tray/ядро сохранила эквивалентность). Второй прогон:
  **22/22 на Linux**; windows-подтверждение — первый CI-прогон.
- Ядро 259 passed (golden сверяются с перезахваченными файлами);
  ruff чисто; apps не менялись.

## D-029. Фаза 3, подшаг 3E: переключение приложений на ядро (09.12.2026)

Метод переключения — **обёртка-делегат**: функция приложения оставляет
сигнатуру v2.0.3.1/v4.1.2 и прикладные края (шов), тело делегирует ядру.
Удаление мёртвого кода — только после проверки ссылок по всему приложению
(src+tests+docs+smoke) и зелёного диффа сьютa с базой.

- **tray `build_config` → `xraygeneration.build_config`**: обёртка с
  швом `servers=None → cached_servers()` (D-026 №1 закрыт на стороне
  приложения). Удалены: `BuiltConfig`, хелперы серверов
  (`_server_identity/_server_tag/_find_server/_server_outbound`,
  `_proxy_targets`), `_dns_section`, `_ordered_outbounds`,
  `_normalise_domains`, `_domain_rule`, `import hashlib`. Константы
  доменов/DoH сохранены: на них ссылаются тесты, smoke и документация.
- **tray links → `core/domain/links`**: `parse_link`-диспетчер и сообщение
  о неподдерживаемых схемах — политика приложения, сохранены; парсеры
  (`parse_vless/vmess/trojan/ss`) и `links_from_text` делегируют ядру.
  Шов `_warn_once` (vless flow без tcp, D-005) воспроизведён в обёртке
  `parse_vless`: условие и текст как в v2.0.3.1, проверка после успешного
  разбора (битая ссылка — без предупреждения, как в оригинале).
  Эквивалентность доказана корпусом: 38 ссылок + 10 текстов, 0 расхождений
  (единственное отличие — молчание ядра о flow, шов). Удалены:
  `_LINK_SEPARATOR`, `_b64_text`, JSON-кластер (`_json_name/_json_host/
  _json_first/_json_stream_query/_json_link/_json_server_link`,
  `_links_from_json_object`), `_alpn_values`, `_ss_credentials`,
  `_SS_PLUGINS`, `_ss_plugin`, `SUPPORTED_SCHEMES`, `import base64`.
- **tray `blocked._parse` → `blocked.parse_bytes`**: чтение файла —
  прикладное, разбор — ядро. `_valid` (пороги `MIN_SIZE/MIN_COUNT`,
  stat-кэш) не тронут. Синтетическая сверка 8/8 (good/обрезки/мусор/
  пустой/не-UTF-8/oversize) плюс реальная сверка 2B (D-021).
- **omavpn `build_xray` → `xrayconfig.transform_subscription_config`**:
  прикладные края — граница профиля (D-024 п.4), теги нод из `nodes()`,
  `warn` для предупреждений, путь `XRAY_LOG`; константы портов/тегов
  передаются явно (значения приложения первичны). Удалён мёртвый кластер
  хелперов балансировщика (`_as_selectors`, `_selector_matches`,
  `_balancer_covers_nodes`, `_balancer_selects_nodes`,
  `_fix_balancer_fallback`) и `import copy`; `_strip_balancers` сохранён —
  у него второй вызов в probe-пути. Ленивый импорт ядра — тот же приём,
  что в `manager.py` tray; CI apps-omarchy ставит ядро.
- **E5 (share-парсеры omavpn) — отложение**: ядро не покрывает транспорты
  монолита (`httpupgrade/xhttp/http/tcp-header` и свои правила
  `_stream_settings`, D-025) — переключение парсеров сейчас потеряло бы
  поддержку этих транспортов в подписках. «Эталон ужесточения — ядро»
  (D-025) относится к валидации, не к отмене транспортов. Слияние
  парсеров — фаза 4 по golden-тестам обеих сторон (метод «копирование +
  переименование» неприменим, аналогия с D-022/D-023).
- Семантика goldens после переключения: живое сравнение проверяет
  проводку обёртки (аргументы, швы, warn-сопоставление), замороженные
  goldens остаются источником правды; capture-тулы самосверили 6+16
  кейсов, golden-файлы не изменились.
- Пройдены 5 независимых циклов (полный прогон + ревью + пробы):
  находки — только дефекты проб (невалидный `discord_via` в пробе 1,
  путаница схемы и протокола в пробе 2); код не менялся по итогам циклов.
