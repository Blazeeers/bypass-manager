# Changelog

Все заметные изменения проекта.
Формат — [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/),
версии — [SemVer](https://semver.org/lang/ru/).

## [Unreleased]

### Добавлено

#### Самостоятельный API bypass-manager (план standalone-api, P1–P5)

Локальный процесс `bypass-managerd` с JSON-RPC 2.0 IPC v1 и отдельный
обновлятор; ядро остаётся чистым доменом/сервисами.

**Демон (`src/bypass_manager/daemon/`).**
- Протокол v1: кадры (UTF-8 JSON + LF, лимит 1 МиБ, вложенность ≤32), строгий
  разбор (без дублей ключей/NaN), стабильные `kind` ошибок в `error.data`.
- Реестр из 29 методов (`registry.py`) + зеркало `contracts/ipc/v1/registry.json`
  (`tools/gen_ipc_registry.py`, `--check` для CI).
- Состояние с ревизиями `config_rev`/`catalog_rev` (`state.py`), шина событий
  с `seq`, буфером и ограниченными очередями подписчиков (`events.py`),
  SQLite-журнал операций/заданий с отпечатком без секретов (`journal.py`),
  менеджер заданий с одним исполнителем (`jobs.py`).
- Идемпотентный приём мутаций по `operation_id` (повтор — до проверки ревизии,
  конфликт — `OPERATION_CONFLICT`) (`context.py`).
- Диспетчер: рукопожатие `core.hello`, каналы команд/событий, лимит соединений
  (`dispatcher.py`); транспорт Unix-сокет/TCP-loopback с `endpoint.json`
  (`transport.py`); точка входа `python -m bypass_manager.daemon` (`__main__.py`).
- Координация транзакции обновления `prepare/commit/abort` (`update_guard.py`).

**Контракты (`contracts/ipc/v1/`).** `registry.json` и JSON-схемы запроса,
ответа, ошибки, события и снимка состояния.

**Клиентский пакет (`packages/ipc-client/`, `bypass_manager_ipc`).**
Самостоятельный клиент (не импортирует ядро): подключение по эндпоинту,
`core.hello`, запросы, подписка на события, переподключение с backoff до 30 с.

**Пакет обновлятора (`packages/updater/`, `bypass_manager_updater`).**
Транзакционная установка по фазам `checking→staging→draining→backed_up→
switching→verifying→committed` с откатом `rolling_back→rolled_back`; политика
каналов/версий; симулированный источник выпусков; свой IPC-эндпоинт `updater.*`.

**Тесты и правила.** `tests/ipc/` (кадры, реестр, диспетчер), `tests/upgrade/`
(транзакция), `tests/compat/` (совпадение констант демона и клиента,
независимость клиента); расширен `tests/test_import_rules.py` (границы демона,
независимость клиент/обновлятор). Документация: `docs/IPC.md`, решения
D-061…D-066 в `docs/decisions.md`.

### Исправлено

#### Внешнее ревью 0.2.0 (2e50dfe, 13.12.2026) — issue #3: 33 замечания (P0×3, P1×15, P2×15)

Ревью зафиксировало 54 замечания; исправлены и покрыты тестами. Счётчики:
ядро 1401+86 subtests, tray 1751+1123, воспроизведения ревью 10/10
(``test_review.py`` — Приложение Б ревью, добавлен в репозиторий).

**Маршрутизация (R).**
- R01/R02 (P0): ``balancerTag`` resolves per-group — unrelated balancer no
  longer masks an empty node set (traffic went ``direct`` while status
  showed «connected»); with zero nodes the Bot API entry is block-only.
  Goldens ``xrayconfig_transform`` regenerated (monolith delegates to core).
- R03: explicit node choice now moves the selected node to the default
  outbound and rewrites common node-select rules; special routes/block kept.
- R04: Bot API rule uses exact ``full:api.telegram.org`` (bare domain
  substring-matched ``api.telegram.org.example.test``).
- R05: dangling ``balancerTag`` (group not declared) is neutralised to the
  block exit instead of invalidating the whole config; the service block
  tag reserves a free name (no ``existing tag found`` collision).
- R06: empty ``proxy_keys`` no longer emits a ``domain=[]`` rule (Xray
  rejected the entire config with «no effective fields»).
- R07: ``geoip:*`` route entries go to the ``ip`` field (not ``domain``);
  IP categories excluded from DNS domain lists.

**Ссылки/импорт (I).**
- I01: empty ``vless://`` (no id/host) rejected before descriptor build —
  a bad import can no longer wipe the working server list.
- I03: xhttp/httpupgrade ``path``/``host``/``mode`` carried through
  JSON→link→outbound (were dropped, defaults substituted).
- I05: port parsing distinguishes missing from invalid; ``:0`` and
  out-of-range (1–65535) are refusals; vmess ``"1e400"`` no longer breaks
  mixed import with ``OverflowError``; subscription URL with a bad port is
  not accepted.
- I06: JSON arrays of server objects are parsed (were silently skipped).

**Секреты/кэш подписки (S).**
- S01/S02: redaction covers ``socks5`` links and ``pass`` fields; a reused
  tuple no longer returns the original secret.
- S05/S06: subscription cache strips URLs from node names and error text
  (tokens never reach the file or panel snapshot); ``{"servers": 42}`` no
  longer breaks ``load``/``summary``/``save_failed``.

**Файлы/миграция/параллельность (F).**
- F01 (P0): unreadable file aborts migration (no default overwrite);
  corrupt file is replaced only after a confirmed backup.
- F02/F03: ``replace_set`` writes an operation journal (exact backup paths
  + phase); recovery restores only the journal's backups (foreign
  ``.bak-*`` survive) and a ``placed`` phase only finishes cleanup.
- F04: the names map is validated before the first move — a ``KeyError``
  can no longer bypass the OSError rollback.
- F08: comparison snapshot is taken before ``transform`` — in-place
  mutations now reach disk.
- F09: target-name matching uses a single normalised (lowercase) key
  (``sub/TOOL`` + ``names={"tool": …}`` installs as ``desired``).

**Манифест (M).**
- M01: wintun ``sha256`` corrected to the downloaded-ZIP digest (matches
  the developer-published sum per the review); network re-verification
  pending (wintun.net unreachable from the build env).
- M02: ``file`` form requires ``sha256`` (installer rejects otherwise);
  ``pinned``/``release_tag`` normalised — whitespace around ``latest`` no
  longer passes validation.
- M03: non-UTF-8 manifest raises ``ManifestError`` (not
  ``UnicodeDecodeError``) from the read phase.

**Платформа/здоровье/мастер (W/H).**
- W05: PAC ownership checks the exact local address first and the marker
  in the path — a foreign ``corp.test/bypass-tray.pac`` is no longer
  deleted from ``AutoConfigURL``.
- W06: the progress callback receives a copy — it can no longer flip the
  emergency-stop ``ok``.
- H02: Http ports (core + tray) return the real status (204/206 not
  replaced by 200) and preserve the error body.
- H03: one failing probe no longer aborts the whole health report.
- H05: update cache key includes ``installed`` and ``kind``.
- H06/H07: corrupt release metadata no longer stops the aggregate;
  Unicode digits (``²``) no longer raise in version comparison.
- H08/H09: wizard — a completed step is removed from ``skipped``; a
  rejected transition no longer cancels the snooze.

Отложены (требуют реальной ОС/сети или межприложенческих решений): R08,
I02, I04, I07, S03, S04, F05–F07, M04, M05, W01–W04, H01, H04, Q01–Q04.

### Добавлено

#### Хвост D-014/§5.4: распаковка/комплект — примитивы и хелпер в ``platforms/``, делегирование tray и omavpn (D-060)
Решение владельца 12.12.2026: скоуп «C — полная интеграция», проводка —
«платформенный хелпер». Граница D-014 не изменилась: ядровой
``ComponentInstaller`` ставит ОДИН ассет; распаковка/комплект —
платформенная забота.
- **``platforms/archives.py`` (184)**: безопасная распаковка zip/tar.gz —
  zip-slip/tar-traversal (путь member внутри dest), отказ спецфайлов tar
  (symlink/hardlink/char/blk/fifo), ``data_filter`` (3.11.4+), выборка
  members по leaf-имени, ``format`` (явная ветка — артефакты с ненадёжным
  именем: омальшн URL-suffix), ``ArchiveError`` — честный отказ.
- **``platforms/setpublish.py`` (149)**: ``swap_staged`` (одна цель;
  схема omavpn — свободный сосед с префиксом, при сбое исключение) +
  ``replace_set`` (уровень комплекта; схема tray — бэкапы
  ``<имя>.bak-<pid>``, откат набора, при сбое ``False``). Схемы бэкапов
  вендоренные по Source-приложению, соглашения об ошибках = потребители.
- **``platforms/archive_install.py`` (78)**: ``install_archive_set`` —
  распаковка members в staging (каталог-родитель цели — атомарный rename
  в одной ФС) → порог размера → ``replace_set``; загрузка — на
  вызывающем.
- **tray (делегирование, нейтральное)**: ``xray._download_core`` →
  хелпер (CORE_FILES, порог 1 МиБ); ``xray._replace_set`` → обёртка на
  ``replace_set`` (сигнатура сохранена); ``components._extract_archive``
  (новый шов) ×3; ``components_auto._install_xray`` → ``archives.extract``.
  Ленивые импорты; замена каталога zapret (race-guard WinError 32)
  осталась вендоренной.
- **omavpn (делегирование, нейтральное)**: ``_safe_members_zip``/
  ``_safe_extract_tar`` удалены → ``archives.extract`` (zapret —
  ``format`` через ``is_zipfile``-сниффинг); ``_swap_staged`` → обёртка
  ``swap_staged`` (вендоренный префикс сохранён); ``_restore_*``/
  ``_install_file`` остались вендоренными (композиции).
- **Тесты**: ядро +27 (archives 14 + setpublish 6 + archive_install 7);
  мутации 10/10 пойманы. Батарея: ядро 1417+86; omarchy 1536; tray
  (unittest discover, Linux) — дифф к baseline до правок пуст (1748 ran,
  37F/27E/5skip платформозависимые; приоритетные 64 OK).

#### Хвост D-048/5E: ядерный store (``platforms/store.py``) + делегирование omarchy (D-059)
Решение владельца 12.12.2026 «строить ядерный store + делегировать».
- **``platforms/store.py`` (+274)**: побайтовый перенос omarchy
  ``lib/omavpn_core/store.py`` в ядро (платформенный примитив — семантика
  прав 0600/0700, fcntl-лока, fsync, штампованных бэкапов и ретраев не
  абстрагируется Fs-портом; прецедент raw-os примитива — ``FileSecretsStore``
  в ``platforms/common.py``; дисциплина ``core/services`` — только порты).
  API: ``JsonLoad``/``atomic_write``/``file_lock``/``load_json``/
  ``save_json``/``backup_file``/``bump_rev``. POSIX-first, деградация на
  Windows (fcntl no-op). Логика побайтово идентична оригиналу (diff-сверка;
  единственное отличие — импорт ``Iterator`` из ``collections.abc``, ruff
  UP035).
- **omarchy ``lib/omavpn_core/store.py`` (+29/−243)**: module-level
  re-export из ядерного store; потребители (config/history/state/
  transfer/migrate) не меняются. Отклонение от ленивого паттерна 3E
  обосновано: потребители импортируют функции ИМЕНАМИ на уровне модуля,
  ядро — жёсткая зависимость omarchy.
- **Тесты**: ядро ``tests/test_platforms_store.py`` (+172: порт 9 тестов
  omarchy + 2 теста ``file_lock`` — эксклюзивность flock закрывает пробел
  мутации «лок отключён»); omarchy ``test_store.py`` (+12: identity-пин
  делегирования).
- **Эквивалентность**: логика побайтово идентична (diff); identity-пин
  re-export; мутации S1–S6 ловятся. Батарея: ядро **1390+86**, omarchy
  **1536**, tray **1422** (дифф к базе пуст — tray не использует
  omavpn_core.store); ruff/CJK чисто.
- **Попутчно починена регрессия wizard-хвоста (D-058, ``0d71eaa``)**:
  core-тест ``test_live_omarchy_wizard_match_core`` сравнивал
  ``wz._normalise``/``wz._configured``/``wz.time`` — D-058 удалил их из
  omarchy wizard.py; пропущен при верификации хвоста (прогнан только
  omarchy-сьют). Фикс: сравнение приведено к пост-делегировательному
  состоянию (убраны сравнения приватных хелперов, время мокируется
  глобально). Урок: после прикладных делегирующих изменений, на которые
  ссылаются core live-сравнения, перезапускать core-сьют.

#### Фаза 6, подшаг 6F: финальный аудит — фаза 6 закрыта (D-057)
- Аудит-батарея (многократные прогоны): ядро **1379+86** ×2 (рост
  фазы 6: +2 дрейф-пина CONTRACT, +4 `core_outdated`, +5
  support-контракта); omarchy **1532** ×2; tray **1422** (1420+2
  дизайн-токенов), 62 платформозависимых (26+36) — дифф к базе пуст ×2;
  ruff чисто; правила импортов 6; CJK-скан чист; ленивость обеих
  обёрток проверена (чистый процесс); версия 0.2.0 (contract.json
  сверен).
- Критерии приёмки §9 фазы 6: DESIGN-токены (6A), CONTRACT финал
  (schema_version + аддитивность + таблица 71+85 + дрейф-пин, 6B),
  версионирование + CHANGELOG (6C), docs/support (6D), модель доверия +
  подпись Windows (6E) — выполнены.
- Открытые хвосты (отдельные шаги по решению владельца): C2-бутстрап,
  распаковка/комплект §5.4, установка обновлений, Store-миграция,
  Shell-шина, smoke-сборки, тег v0.2.0/публикация, Authenticode,
  omarchy wizard.py (кандидат).
- Трекер актуализирован: отложения фазы 2 (transfer 4F, пресеты 5G,
  links-остаток 5D.4) и родители фаз 3/4 — закрыты; реестр: строка
  updates расширена `core_outdated`.

#### Фаза 6, подшаг 6E: модель доверия апдейтера + подпись Windows (D-056)
- **Решение владельца 11.12.2026**: «манифест внутри релиза ядра»
  (§5.3 вариант A) — `manifest/components.json` внутри архива релиза
  ядра; отдельной поверхности атаки (манифест отдельным файлом) нет.
  Альтернативы (minisign/Sigstore-подпись манифеста; статус-кво)
  отклонены.
- **`docs/RELEASE.md`** — секции «Модель доверия» (цепочка: sha256
  архива ядра в установщике → распаковка → манифест из архива →
  sha256 компонентов до установки (§5.2); якоря доверия; что НЕ
  покрывает решение) и «Подпись Windows-сборки» (Authenticode/
  SmartScreen: что подписывать — релизные `bypass-tray.exe`;
  требования к сертификату EV/OV + timestamp; `signtool sign/verify`;
  хук в build.bat — при внедрении; до сертификата — без подписи,
  SmartScreen «неизвестный издатель» — норма).
- Сознательно не сделано (отдельные шаги по решению владельца):
  архивный бутстрап C2 (sha256 архива ядра в установщиках); реальная
  Authenticode-подпись (сертификат); подключение `core_outdated` к
  апдейтерам (интеграция).

#### Фаза 6, подшаг 6D: docs/support — контракт для ИИ-агентов (D-055)
- **`docs/support/contract.json`** — машинный контракт монорепо для
  сторонних ИИ-агентов (образец — bypass-omarchy): приложения (tray
  v2.0.3.1 pywebview-мост; omarchy v4.1.2 JSON-RPC unix-сокет;
  `version` == `__version__`), ссылка на CONTRACT.md §5 как единый
  источник таблиц, инварианты (healthy/unhealthy/not_health_evidence),
  4 уровня действий (read_only/network_read/needs_confirmation/
  forbidden) + классификация семейств обеих сторон + механики
  перезапуска (omarchy restart-agent, tray relaunch_elevated), отчёты
  (omavpnctl report/setup-plan; tray — API-фасад), agent_permissions
  (push/теги/манифест — никогда без владельца).
- **`docs/support/README.md`** — обзор + что разрешено агенту
  (report/setup-plan read-only; рестарт — только после подтверждения).
- **`docs/support/setup.md`** — установка с нуля (обе ОС): install.sh
  (порядок шагов, --plugin-only), настройка (подписка → сценарий →
  профиль → VPN → обход → проверки); tray install/setup/build/run.bat,
  мастер 8 шагов.
- **`docs/support/runbook.md`** — 7 сценариев (симптом → вопрос →
  диагностика read-only → действие уровня → если не помогло) + общие
  правила эскалации.
- **Дрейф-пин `tests/test_support_contract.py`** (5 тестов): секции;
  версия == `__version__`; ссылки существуют; уровни согласованы.
- Механика отчётов не новая: omarchy — `support.py`/`omavpnctl`
  (вендорены); tray — диагностика через API-фасад. Новая отчётная
  механика для tray — интеграция (отдельный шаг).
- Ядро 1379+86; ruff чисто; CJK-скан чист.

#### Фаза 6, подшаг 6C: версионирование + подготовка релиза + «ядро устарело» (D-054)
- **Схема версий** (D-002 продолжение): единый источник `__version__`
  (pyproject `attr`); SemVer; теги `v*`; CHANGELOG — секция на версию.
  **Бамп 0.1.0 → 0.2.0** (подготовка первого релиза; тег `v0.2.0` —
  после аудита и решения о пуше).
- **`docs/RELEASE.md`** — операционный документ: схема версий;
  процедура релиза (аудит → CHANGELOG → тег → пуш по решению → пины
  sha256 архива); цепочка доверия §5.3 (решение владельца 11.12.2026:
  манифест внутри релиза ядра; бутстрап sha256 → распаковка → манифест;
  текущее состояние: install.sh из дерева монорепо, install.bat/build.bat
  — pip install корня; архивный бутстрап — пункт C2); механизм
  «ядро устарело».
- **Атом `core_outdated(installed, pinned)`** (`core/domain/updates.py`,
  §13): закреплённая версия новее установленной — `True` (доменный
  `is_newer`; битая/пустая версия — честный `False`). Платформенные
  апдейтеры остаются платформенными и зовут атом. PLAN §13 называл место
  «core/services/updates» — сравнение чистое, атом в домене (отклонение
  зафиксировано в D-054). Тесты +4.
- Ядро 1374+67; ruff чисто; CJK-скан чист.

#### Фаза 6, подшаг 6B: CONTRACT.md финал — полная таблица действий + дрейф-пин (D-053)
- **CONTRACT.md — статус финал**: §5 таблицы «действие → аргументы →
  ответ (payload) → побочные эффекты → job» по источникам монорепо:
  tray 71 действий (`ACTIONS`/`_handlers`) + omarchy 85 методов
  (if-цепочка + групповые множества + динамические ветви — union
  источников; черновик фазы 0 считал 82 по апстриму 4.0.11.1). Общие
  формы ответа в преамбуле (tray-конверт `{accepted, job, error}` +
  payload-белый список; omarchy — словарь результата / JSON-RPC error /
  `needs_privileges` обычный ответ).
- **§3 — решения фазы 6**: эквивалентности (panic/VPN/сценарий/zapret/
  стратегия/TG-WS/компоненты/снимок) + кандидаты «что добавить куда» +
  «не унифицируются» (PLAN §16); внедрение в приложения — отдельный
  шаг (решение владельца о сроках).
- **§4 — политика версий снимка зафиксирована**: `schema_version ≥ 1`,
  расширения — только аддитивные поля, breaking — подъём версии +
  CHANGELOG ядра (правка issue #1 P2).
- **Тулза `tools/contract_table.py`** — каркас таблицы (AST tray:
  `_handlers` из `__init__`, ключи запроса args/params, вызовы-
  подсказки, I/O-маркеры, JOB_ACTIONS; omarchy: if-цепочка + SERVICE/
  PRESET/TRANSFER/WIZARD_METHODS + BOOL_SETTINGS + динамические
  `refilter.*`/`tgws.*`).
- **Дрейф-пин `tests/test_contract_table.py`** (2 теста): имена §5.1 ==
  `ACTIONS`, §5.2 == извлечение omarchy; расхождение — падение.
  Проба: имя-призрак ловится.
- Ядро 1370+67 (1368+2); ruff чисто.

#### Фаза 6, подшаг 6A: DESIGN-токены — единый источник палитры (D-052)
- **`docs/DESIGN.md`** — описание палитры монорепо: роли 42 токенов
  (цвета/поверхности/текст/акцент/статусы, оверлей, схема карты,
  типографика, отступы/радиусы/высоты), модель тем dark/light/auto
  (`data-theme` + `prefers-color-scheme`, ключ `bypass.theme`), порядок
  добавления токена. Канон — `web/css/tokens.css` (tray web).
- **Токен `--overlay`** (scrim модалок, `rgba(0,0,0,0.55)`, общий для
  обеих тем) — единственный цветовой литерал вне токенов
  (`.dialog::backdrop` в `app.css`) tokenизирован: `var(--overlay)`;
  рендер побайтово тот же. JS/HTML — литералов нет (проверено).
- **Drift-пин** `tests/test_design_tokens.py` (tray, 2 теста): в
  `app.css`/`map.css` нет цветовых литералов вне `var(--token)`; каждый
  токен `tokens.css` описан в DESIGN.md.
- **QML omarchy — вне CSS-палитры** (решение 6A): палитра хост-шелла,
  адаптивная модель; маппинг не выполняется — зафиксировано в DESIGN.md.
- Сьюты: tray 1422 (1420+2; дифф к базе пуст); web-тесты зелёные.

### Удалено

#### Фаза 5, подшаг 5H: старый склад tray_-атомов первого слоя + аудит (D-051)
- **Ядро ``core/domain/presets.py``** (+15/−90): удалены атомы
  первого слоя ``tray_get``/``tray_title``/``tray_apply``/``tray_matches``/
  ``tray_active`` + ``_TRAY_BY_ID`` (склад D-036: СТАРАЯ tray-семантика
  «новый словарь + matching-active»). Приложения делегировали первый слой
  единому контракту (5G.3) — атомы никому не нужны. ``TRAY_PRESETS``
  сохранён: эталонный каталог tray (golden-секции ``unified`` с
  ``catalog="tray"`` + drift-пин литерала приложения). Сценарный слой 4K
  (``tray_get_scenario``/``tray_apply_scenario``/``tray_scenario_state``)
  — живой, не удаляется.
- **Корпус** ``tests/presets_corpus.py``: удалены секции первого слоя
  ``TRAY_APPLY_CASES``/``TRAY_GET_CASES``/``TRAY_MATCHES_CASES``/
  ``TRAY_ACTIVE_CASES`` (входы для живого сравнения перенесены: apply/
  active — UNIFIED-подмножества каталога tray, get/title — пробники).
- **Goldens**: 99 → 56 кейсов (−43: секции ``tray_apply``/``tray_get``/
  ``tray_title``/``tray_matches``/``tray_active`` удалены); перезахват с
  самосверкой (tray сценарные 30 + unified 22 + omarchy active 4).
- **Тесты** ``tests/test_presets_tray.py``: 114 → 69 (−45: golden 43 +
  юниты ``test_tray_apply_atom_is_stale_until_5h``/
  ``test_tray_active_atom_is_matching_unified_is_snapshot``/
  ``test_tray_defaults_seam``; +1 ``test_unified_active_without_snapshot_
  is_not_active``); живое сравнение tray-side перестроено на UNIFIED-
  подмножества + пробники get/title.
- **Аудит сессии (итог фазы 5)**: ядро 1368+67; omarchy 1532; tray 1420
  (дифф к базе пуст — 62 платформозависимых); ruff (src/tests/tools)
  чисто; правила импортов 6; CJK-скан чист; ленивость обеих обёрток
  проверена (чистый процесс). Мутации 5H — 4/4 (нечистота apply, дрейф
  TRAY_PRESETS, потеря PresetError, пропуск снимка).

### Изменено

#### Хвост после фазы 6: делегирование omarchy ``wizard.py`` ядру FSM (D-058)
Инструкция владельца 11.12.2026 «закрывай хвосты» — кандидат
«omarchy wizard.py (вне декомпозиции 6A–6F)» закрыт делегированием по
образцу presets (5G.2/5G.3).
- **``lib/omavpn_core/wizard.py`` (+45/−228)**: обёртка-делегат —
  ленивый аксессор ``_core()`` (паттерн 3E); публичные функции FSM
  (``blank``/``status``/``next``/``back``/``skip``/``finish``/``later``/
  ``reset``/``needs_run``) → ядерные атомы (канон omarchy в ядре с 4H).
  ``WizardError`` — PEP 562 ``__getattr__`` (идентичность класса с ядром).
  Литералы ``STEPS``/``SKIPPABLE``/``SNOOZE_SECONDS`` — прикладные
  константы + drift-пин. Приватные хелперы и мёртвые импорты (``copy``/
  ``time``) удалены.
- **Поведение не меняется**: канонический FSM в ядре — копия omarchy
  wizard.py (4H, самосверка golden-корпусом 58 кейсов); ``now``-шов
  ядерных переходов по умолчанию ``None`` → ``time`` (идентично
  оригиналу). Сигнатуры модуля сохранены (``api.py`` не тронут; 4 файла
  тестов мастера — 65 тестов — зелёные БЕЗ правок).
- **Тесты**: +3 drift/identity пина (``test_wizard.py`` 17→20):
  константы == ядро; ``WizardError`` идентичен; проводка app==ядро.
- Сьюты: omarchy **1535** (1532+3); ruff чисто; CJK-скан чист;
  ленивость проверена (чистый процесс). Мутации 5/5 (чужой атом, потеря
  now-шва, идентичность, дрейф STEPS, finish→reset).

#### Фаза 5, подшаг 5G: единый контракт apply/active пресетов — чистота + снимок (D-050)
Продуктовый выбор владельца 10.12.2026 («Единый: чистота + снимок»;
объём фазы 5 — 5G+5H). Три коммита: 5G.1 ядро (83ce087), 5G.2 omarchy
(138f64d), 5G.3 tray (3358150).
- **Ядро (5G.1)**: единые ``apply``/``active``/``get``/``presets``/
  ``title`` с параметром ``catalog`` (каталоги продуктовые и не сливаются:
  omarchy ``PRESETS``, tray ``TRAY_PRESETS``). ``apply`` ЧИСТАЯ: новый
  словарь (значения + ``scenario_snapshot``) в ответе ``"settings"``,
  неизвестный id — ``PresetError``; ``active`` — по снимку (форма канона
  не меняется). tray_-атомы первого слоя (склад D-036) — устарели,
  удаление 5H. Уточнение: ``scenario_id`` НЕ пишется (канон omarchy его
  не имеет; конфликт с ключом сценарного слоя tray 4K).
- **Goldens**: секция ``unified`` (apply 14 + active 8) — захват ИЗ ЯДРА
  с самосверкой инвариантов (чистота, round-trip, снимок==значения,
  changed-пересчёт, каталог-изоляция); omarchy apply (6) удалена
  (заменена unified); tray-секции атомов + omarchy active + 4K — без
  изменений (посекционное сравнение SAME). Захват: ``_sort_input`` —
  рекурсивная сортировка ключей (``sort_keys`` golden vs порядок снимка
  в ``changed_keys``).
- **omarchy (5G.2)**: ``lib/omavpn_core/presets.py`` (+46/−109) —
  обёртка-делегат (ленивый ``_core()``; ``PresetError`` — PEP 562
  ``__getattr__``, идентичность класса с ядром; ленивость проверена).
  Вызывающие: RPC ``preset.apply`` + setup-ветка — ``pop("settings")``
  (форма RPC-ответа не меняется). quick_setup-тест дополнен проверкой
  сохранённого конфига (пробел: сохранение не проверялось).
- **tray (5G.3)**: ``presets.py`` (+38/−59) — первый слой на единые
  функции (каталог PRESETS + шов DEFAULTS); ``PresetError`` — PEP 562;
  мёртвый код удалён (``_BY_ID``/``_matches``/импорт нормализатора).
  ``settings_ui.py`` (+53/−11) — flow чипов под снимковую семантику:
  ``_preset_pending_snapshot`` (снимок клика живёт до «Сохранить»),
  ``_preset_state`` (pending приоритетнее saved), подсветка по
  применённому сценарию, ``plan["changed"]`` вместо сравнения словарей,
  PresetError-страж; ``_save``: pending→cfg + очистка + тост по id
  до/после; ``reload``: сброс устаревшего pending.
- **Тесты**: test_presets.py (tray) переписан под единый контракт (25) +
  ChipFlowTests (flow чипов с фейковым self — пробел покрытия закрыт);
  test_core_delegation.py (+5: drift каталога, проводка, идентичность
  PresetError, шов на пустом cfg); тесты omarchy — мутационные пины под
  чистоту + drift/идентичность/шов/проводка; живое сравнение
  test_presets_tray.py перестроено под делегированные стороны.
- **Сьюты**: ядро 1413+67 (было 1390+67); omarchy 1532 (1527+5); tray
  1420 (1405+15; дифф к базе пуст — 62 платформозависимых); ruff чисто
  (вендоренные settings_ui/api.py — ошибки, что на HEAD); CJK-скан чист;
  ленивость обеих обёрток проверена. Мутации: 5G.2 — 5/5, 5G.3 — 7/7
  (pending→cfg, очистка, подсветка, клики, шов, тост, чужой каталог).

#### Фаза 5, подшаг 5F: переключение 4J/4K — wizard-переходы и сценарии tray на ядерные атомы (D-049)
- **tray ``wizard.py``**: ``Wizard`` — класс-обёртка: 14 методов и
  модульный ``is_done`` делегированы ядерным атомам ``tray_*`` (побайтовые
  копии 4J) через аксессор ``_core()`` (ленивый импорт, паттерн 3E/5E).
  Вырезка ``state["wizard"]`` в ``load`` и ``needs_run`` (I/O) —
  прикладные. Удалён ставший мёртвым этим изменением код: ``_blank``/
  ``_copy``/``_known``/``import time``. ``reset``: ядерный ``tray_reset``
  затирает состояние на месте (оригинал заменял словарь новым) —
  наблюдаемо одно и то же (``data`` внутренний, наружу — копия
  ``to_state``); оговорка в докстринге.
- **tray ``presets.py``**: сценарный слой (4K) — ``get_scenario``/
  ``apply_scenario``/``scenario_state`` на ядерные атомы с швом
  ``defaults`` (передаётся ``DEFAULTS`` приложения). Удалён мёртвый код:
  ``_scenario_value``/``_SCENARIO_BY_ID`` + 4 осиротевших импорта
  нормализаторов. **Первый слой (``PRESETS``/``apply``/``active`` и др.)
  не тронут** — слияние контрактов это 5G (нужен продуктовый выбор,
  D-036).
- **Новый tray-тест ``test_core_delegation.py`` (10 тестов)**: drift
  констант приложения и ядра (``STEPS``/``SKIPPABLE``/``SCHEMA``;
  ``SCENARIOS``/предупреждение); шов ``DEFAULTS`` — ``changed``/``manual``
  для пустого конфига и снимка с недостающими ключами посчитаны руками
  (при потере шва списки меняются — мутации M1/M2); проводка —
  прикладные функции равны ядерным атомам.
- **Ядерный ``test_wizard_core.py``**: мокировка времени живого сравнения —
  глобальная ``mock.patch("time.time")`` вместо ``tray_wizard.time``
  (после делегирования ``time`` в модуле приложения нет). Живое сравнение
  tray-vs-ядро тавтологично (вендоренный класс вызывает ядро) — постоянные
  стражи: замороженные goldens (захвачены из оригинала) + вендоренный сьют.
- **Эквивалентность (дифференциал с оригиналом HEAD)**: корпус
  ``TRAY_WIZARD_CASES`` (37 кейсов: 28 успешных + 9 ошибок — тип и текст) +
  7 модульных ``is_done`` + 6 ad-hoc defense-кейсов + 304 ключей
  сценарного корпуса (19 конфигов: пустой/полный/частичный/строковые
  булевы/мусор/снимок с недостающими ключами/не-словарь) — BEFORE == AFTER
  побайтово идентично (время мокировано NOW в обоих прогонах).
- Сьюты: tray 1405 (1395+10; дифф к базе пуст — 62 платформозависимых);
  ядро 1390+67; omarchy 1527 (не менялся); ruff чисто; правила импортов 6;
  ленивость проверена. 7 мутаций (шов DEFAULTS ×2; проводка wizard ×4;
  чужой атом) — все ловятся.

#### Фаза 5, подшаг 5E: внедрение миграции (4A.2) — нейтральное делегирование (D-048)
- **omarchy ``lib/omavpn_core/migrate.py`` (+28/−52)**: семь хелперов
  (``_truthy``/``_as_int``/``_as_float``/``_json_norm``/``_norm_domain``/
  ``_route_overrides``; ``_count_entries`` — подсчёт ядерный, чтение/
  заметки прикладные) делегированы ядерным атомам (4A) через аксессор
  ``_core()`` — ленивый импорт (паттерн 3E: приложение не ломается на
  импорте без ядра; ядро — жёсткая зависимость самой миграции).
  ``load_json``/``backup_file``/``save_json`` (store) НЕ делегированы:
  ядерный механизм требует порт Fs + явный stamp + права бэкапов (omarchy
  store: 0600) — linux-Fs-адаптер с правами предмет фазы 5. Удалён мёртвый
  ``import json`` (осиротел от делегирования).
- **tray ``config.py`` (+19/−15)**: ``normalise_auto_update_components`` —
  обёртка на ядро (ленивый импорт, 3E); ``_migrate_routes`` — доменные
  атомы ``is_valid_domain``/``normalize_user_domain`` в ядро
  (``core.domain.routes`` — побайтовая копия tray-базы, 4B); сборка
  (конфликт/очистка) — прикладная.
- **Объём**: таблица §12.1 (``migrate_auto_update`` — «нет ключа → False» +
  маркер ``already_migrated``) — изменение поведения: вендоренный tray-тест
  пиннит «нет ключа → True без перезаписи»; остаётся ядерным механизмом до
  отдельного шага миграции обновления (с одобрением владельца). 5E —
  только побайтово идентичные копии: поведение не меняется ни на байт.
- **Новый tray-тест ``test_config_migrate_routes.py`` (4 теста)**: пиннит
  сборку ``_migrate_routes`` — при конфликте побеждает direct (страж
  ``name not in mapping`` ВО ВТОРОМ цикле — обнаружено мутационным прогоном:
  «setdefault→assignment» эквивалентный мутант), нормализация регистра,
  пропуск невалидных записей, очистка старых ключей. Пробел покрытия
  существовал до 5E — закрыт тестом, поведение не меняет.
- **Эквивалентность (golden-сверка с оригиналами)**: 8 сценариев
  ``migrate_legacy`` × 2 прогона (чисто; v1_full со строковыми формами
  truthy/as_int/as_float; битые settings/state; v2_state; идентичные
  настройки; оверрайды; direct-списки) — BEFORE (оригинал HEAD) == AFTER
  (делегированный): отчёты побайтово идентичны (штампы ``<stamp>``, пути
  ``<root>``). Сьюты: omarchy 1527 зелёный; tray 1395 (1391+4; дифф к базе
  пуст — 62 платформозависимых); ядро 1390+67; ruff чисто; ленивость
  проверена (импорт приложений без ядра — ``bypass_manager`` не в
  sys.modules).
- Проверки (5 циклов): ревью diff (мёртвый импорт удалён); 5 мутаций —
  все ловятся (детектор усилен: перепроверка при расхождении отчётов —
  флейк-защита; фикстуры усилены строковыми формами truthy — регистр
  пиннится заметкой «vpn.state=on»); edge-ревью (ленивость); достаточность;
  полная батарея.

### Добавлено (фаза 5, подшаг 5D.4: subcache + updatescheck — хвосты оркестрации)
- **Кэш узлов подписки** `core/services/subcache.py` (172 строки) —
  достоверная копия tray `vpn_subscription.py` со швами (fs/clock-порты,
  разбор ссылок — доменный `parse_link` (3A), on_warn вместо tray
  `activity.log`). **Правило безопасности дословно из tray**: в кэше
  только имя/протокол/адрес/порт — ни ссылки, ни URL подписки (ключ/
  токен не попадают в файл и снимок экрана); тест проверяет прямо в
  файле кэша. Семантика tray: битые ссылки пропускаются; ни одна не
  разобралась — `empty` (подписка действительно пуста); `save_failed`
  хранит прежние узлы; запись best-effort (D-047).
- **Проверка обновлений** `core/services/updatescheck.py` (186 строк) —
  решения доменные (updates.py 4E: parse_release/strip_v/is_newer/
  is_outdated/package_compare), оркестрация — сервис: загрузка релиза
  швом Http (URL-шаблон GitHub API — копия omarchy `_GITHUB_LATEST`),
  кэш швом Fs (правила omarchy: период 24 ч, сбойная проверка —
  PARTIAL_TTL 600 с), partial-флаг агрегата. `kind="package"` —
  пакетное сравнение (epoch/version/pkgrel), `kind="app"` — версия
  программы + архив по точному имени `obhody-<version>.zip` (сценарий
  «прерванная публикация» — честный outdated=None с причиной). Сценарий
  PLAN §9 «частичный сбой GitHub» — на фейковом Http-порту.
- **Отложения задокументированы (D-047)**: установка обновлений
  (скачивание/распаковка/UAC/self_update) — адаптеры/внедрение (D-014);
  оркестрация transfer — композиция приложения на внедрении (домен 4F
  завершён; I/O-обвязка тянет прикладные config/routes/profiles); снимки
  сети (tray networks.py/omarchy netmap.py) — платформенные механизмы
  адаптеров, протокол NetworkWatch покрыт GatewayPollingWatch (common).
- Тесты: `test_subcache_service.py` (15) + `test_updatescheck_service.py`
  (18): нормализация, безопасность кэша, пустая/битая подписка,
  save_failed, best-effort, fetch-отказы, package/app-ветки, прерванная
  публикация, draft/prerelease, кэш-период, PARTIAL_TTL, force, битый
  кэш, hours=0, check_all partial/empty.
- Ядро 1390 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто; приложения на базе (не менялись). Проверки (5 циклов): сверка
  констант/текстов/правил с источниками (tray/omarchy) — точное
  совпадение; 10 мутаций на оба сервиса — все ловятся; edge-ревью (+5
  тестов); достаточность; полная батарея + языковой скан чист.
- **Итог 5D**: health-пробы (5D.1), guard-heal (5D.2), panic-дедлайн
  (5D.3), updates+подписка (5D.4) — хвосты фазы 4 в части I/O-
  оркестрации закрыты.

### Добавлено (фаза 5, подшаг 5D.3: panicrun — движок аварийного выключения)
- Хвост D-033 (panic с дедлайном — I/O-оркестрация фазы 4; PLAN §4/§9
  «panic с дедлайном 200 с»): сервис `core/services/panicrun.py` (157
  строк) — движок аварийного выключения: tray `disable_all` (отчёт по
  шагам, изоляция, прогресс, итоговая проба) + omarchy `_run_guard`/
  `_needs_privileges`/`_probe_step` (честный skipped, отказ прав, проба
  не валит отчёт) (D-046).
- `PanicRunner(clock, probe, on_progress, deadline)` — `disable_all(
  steps)` → `{"ok", "steps", "internet_direct", "internet_note",
  "deadline", "elapsed"}`. **Дедлайн 200 с** — бюджет ЗАПУСКА шагов
  (зависший обработчик вытеснить нельзя, свои таймауты — дело швов);
  шаг после исчерпания бюджета — честный skipped «дедлайн 200 с
  выдержан»; проба выполняется независимо (это проверка).
- Копия omarchy `_run_guard`: нет обработчика — skipped «нет
  обработчика: действие не подключено»; исключение — error «TypeName:
  exc»; отказ прав (флаг `needs_privileges` или `error`) — skipped с
  причиной; приоритет reason>message>error; `False`/dict без `ok` —
  error; `True`/None — мягкий успех omarchy (tray на `True` ронял шаг).
  Копия tray: ok-итог (ни одного error + интернет не ответил ошибкой;
  skipped/дедлайн не портят итог), прогресс-колбэк (баг не рвёт
  выключение), копия `_probe_step` (True/False/None/исключение/шов).
- Лексика результата: tray ok/error/skipped (канон); omarchy done/
  failed → ok/error на внедрении. Порядок шагов — дело вызывающего
  (стороны различаются); механизмы остановки — адаптеры 5B/5C + швы;
  правила владения прокси — домен 4D.
- `tests/test_panicrun_service.py` (18 тестов): основной путь и форма
  отчёта, изоляция, честный skipped×3, приоритеты причины, формы
  результатов, проба (4 исхода + шов), дедлайн-гейт, прогресс, пустой
  план, мусорные id/title, не-булев ответ пробы.
- Ядро 1357 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто; приложения на базе (не менялись). Проверки (5 циклов): сверка
  — 7 текстов omarchy дословно + решения точь-в-точь; 8 мутаций — все
  ловятся; edge-ревью (+3 теста); достаточность; полная батарея +
  языковой скан чист.

### Добавлено (фаза 5, подшаг 5D.2: guardheal — эскалация VPN-серверов)
- Хвост D-033 (guard-heal — I/O-оркестрация): сервис
  `core/services/guardheal.py` (244 строки) — машина состояния эскалации
  VPN-серверов: решения принимает доменный guard (4D: бэкоффы 15/30/60
  мин, лимит 5 серверов, сломанные сервисы, срез), состояние — явное
  (замена модульных глобалов tray), I/O — швами (D-045).
- `GuardHealPolicy`: `reset`/`snapshot` (доменный `escalation_snapshot`)/
  `sync_network` (ошибка/пустой ключ НЕ сбрасывает эскалацию — семантика
  tray; смена сети — сброс)/`heal_vpn(proxy, health, cfg)` → действия
  формы tray `_action` с дословно скопированными текстами.
- Швы: `network_key_fn` (tray `_sync_network`/networks.current),
  `switch_server_fn(exclude, cfg)` (`xray.switch_server`), `tun_running_fn`
  (`tun.status`), `escalate_fn(broken, cfg)` (`routes.enable_service_proxy`),
  порт `clock`, `on_event` (журнал; дроссель «раз в час» — политика
  приложения). Решения: гейты → TUN-guard → лимит серверов → эскалация
  оверрайда маршрутов (сбой записи не закрепляет, повтор отсекается) →
  бэкофф → exclude (host+name текущего и новых серверов).
- Отклонения задокументированы: контракт шва dict (легаси-список tray —
  дело приложения); не-словарь входы защищены (tray падал); шаги heal
  остальных сервисов (tgws/tun/zapret/routes) — на внедрении с адаптерами
  Services/Process (5B/5C).
- `tests/test_guardheal_service.py` (21 тест): гейты, TUN-guard, бэкофф
  900 с, переключение (успех/отказ/exception/шов не задан), эскалация
  (8 ветвей), смена сети, срез/сброс, мусорные входы, живучесть при
  мёртвом приёмнике событий. Фейковые швы (PLAN §9).
- Ядро 1339 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто; приложения на базе (не менялись). Проверки (5 циклов): сверка
  текстов с tray в рантайме; 8 мутаций — все ловятся; edge-ревью (+3
  теста); достаточность; полная батарея + языковой скан чист.

### Добавлено (фаза 5, подшаг 5D.1: healthprobe — оркестрация проб поверх портов)
- Хвост D-032 (health-пробы — I/O-оркестрация отложена в фазу 5): сервис
  `core/services/healthprobe.py` (226 строк) — I/O-слой проб поверх
  портов Net/Http/Clock: решения принимает домен (`health.py`, 4C),
  сервис выполняет ввод-вывод (D-044).
- `HealthProbeRunner.run(cfg, items)` → `{"items", "verdict", "checked",
  "problems"}`: нормализация записей и кламп таймаута (домен), ветки via
  direct/proxy/auto (прямой запрос, фолбэк через прокси, честный отказ),
  ожидания expect (any/2xx/число/подстрока), именование ошибок (домен
  `why`/`custom_item_state`: критичная своя проверка — bad,
  второстепенная — warn), агрегация (домен `verdict`: пустой отчёт —
  warn), tcp-пробы (задержка мс/-1).
- Швы вместо живых проб (D-032 «пробы через порты + внедрение»):
  `builtin_probes` — карта имя пробы → функция `(record, timeout)`
  (встроенные пробы tray health.py — 1413 строк, переплетены с живыми —
  цель внедрения на rollout); `via_proxy` — проба через прокси (порт Http
  — только напрямую).
- Правила честности: проба без подключения — warn с точной причиной, не
  тихий «ok»; мусор от шва (не-словарь/без числового status) — честный
  отказ; не-числовой код порта — «некорректный ответ порта»; cfg
  не-словарь — как отсутствие health_items.
- `tests/test_healthprobe_service.py` (31 тест): вердикты, expect-правила,
  все ветки via, tcp, builtin-шов (вызов/отказ по правилу домена/
  некорректный результат/без подключения), проблемы нормализации,
  check=False, путь cfg, дефолты, кламп таймаута, метка checked,
  честность мусора. Фейковые порты (PLAN §9).
- Ядро 1318 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто; приложения на базе (не менялись). Проверки (5 циклов): ревью —
  три нечестные ветки исправлены до коммита (прокси-результат без status
  проходил как «ok»; не-числовой код — ValueError наружу; cfg
  не-словарь — AttributeError); 8 мутаций — все ловятся; edge-ревью
  (+3 теста); достаточность; полная батарея + языковой скан чист.

### Добавлено (фаза 5, подшаг 5C: platforms/windows — адаптеры из tray)
- Адаптеры протоколов `platforms/base.py` на windows-механиках из
  вендоренного bypass-tray v2.0.3.1 (`actions.py`/`tun.py`/`xray.py`);
  швы (runner/elevate_fn/is_admin_fn/popen/terminate/alive_fn/
  winreg_module/shell_execute_fn/refresh_fn) — точки подмены контрактных
  тестов: реальные sc.exe/UAC/winreg тесты не зовут; реальная платформа —
  CI windows (прецедент issue #2) (D-043).
- **Перенос в common**: ОС-независимые адаптеры протоколов перенесены из
  `platforms/linux` в `platforms.common` — `GatewayPollingWatch` (опрос
  шлюза диспетчеризуется по ОС) и `ManifestComponentInstaller`
  (манифестная установка); реэкспорт в `platforms.linux` сохраняет
  совместимость импортов.
- `services.py`: `_decode` (OEM-цепочка utf-8→cp866→cp1251→replace —
  AST-идентичен tray `actions._decode`), `_default_runner`
  (CREATE_NO_WINDOW с платформенным guard), `WindowsServices` (query —
  4 состояния tray `service_state`; state — протокольное отображение;
  start/stop/restart — sc.exe + швы элевации), `WinwsDpiBypass` (служба
  «zapret», стратегия швами reader/writer, честный install-дефолт +
  шов install_command).
- `tun.py`: `Tun2SocksTun` (state-файл `{"pid","started"}` — паттерн tray
  tun.py; остановка — terminate-шов (дефолт nt: `taskkill /f /pid`, POSIX:
  SIGTERM); alive_fn (nt: tasklist по pid; POSIX: /proc); идемпотентный
  запуск; wintun/маршруты/DNS — оркестрация приложения, не дублируется).
- `proxy.py`: `RegistrySystemProxy` (достоверное изъятие tray
  `xray.set_system_proxy`: HKCU Internet Settings; own="host:port";
  бэкап ОДИН РАЗ и только для чужих настроек; disable — «не наш» не
  трогаем, бэкап возвращаем; ProxyOverride — параметр (политика
  приложения); refresh_fn — `_refresh_wininet`; winreg ленивый + шов
  winreg_module (FakeWinreg)).
- `elevation.py`: `UacElevation` (ShellExecuteW «runas», успех > 32,
  ретрай 3/0.8 — константы tray `_elevate`; batch-.bat надёжнее длинного
  cmd /c, .bat не удаляется сразу, stale-уборка 120 с; шов
  shell_execute_fn — дефолт ctypes windll только Windows, вне — честно
  False).
- `processes.py`: `WindowsProcesses` (nt-ветка common: Get-CimInstance по
  точному ExecutablePath + Stop-Process; tasklist CSV; вне протокола —
  `kill_pid`: `taskkill /f /pid` паттерн tray tun.py).
- Протокол `Shell` (pystray) — отложен до интеграции (как Quickshell в
  D-042): маппинг на UI-архитектуру — дело приложения.
- `tests/test_platforms_windows.py` (48 тестов): isinstance протоколов;
  общая идентичность ОС-независимых адаптеров; OEM-декод; состояния
  query/порядок; элевация сервисов; валидация; dpi-шов; tun state +
  идемпотентность + nt-ветка alive; proxy — бэкап один раз/«не наш»/
  восстановление/память/refresh best-effort/отказ бэкапа; elevation —
  ретрай/порог/bat/stale/честный отказ вне Windows; taskkill.
- Ядро 1287 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто (цель py310 поймала многострочную f-строку в `_own` — на Python
  3.10 она невалидна, матрица CI 3.10-3.13); приложения на базе (не
  менялись). Проверки (5 циклов): AST-дифф `_decode` идентичен +
  константы элевации сверены с tray; 12 мутаций на пять модулей — все
  ловятся; edge-ревью (+6 тестов); достаточность (тавтология исправлена,
  языковой скан чист — два инцидента вставших слов пойманы ревью);
  полная батарея.

### Добавлено (фаза 5, подшаг 5B: platforms/linux — адаптеры из omarchy)
- Адаптеры протоколов `platforms/base.py` на linux-механиках из
  вендоренного omarchy 4.1.2; швы (`runner`/`popen`/`terminate`/`environ`/
  `reload_fn`/`gateway_fn`) — точки подмены контрактных тестов: реальные
  systemctl/sing-box/pkexec тесты не зовут (D-042).
- `services.py`: `SystemdServices` (копия паттерна `actions._systemctl`:
  маркеры прав, честное `needs_privileges`, `enable --now`/`disable --now`
  при autostart, `--user`, разбор `is-active`, валидация имени юнита);
  `Zapret2DpiBypass` (выбор юнита копия `_zapret_unit`: override →
  zapret2.service → откат zapret1; стратегия-JSON с валидацией `zapret_set`;
  `install()` — честный отказ «shell-часть» по умолчанию + шов
  `install_command`); `SingBoxTun` (pid-файловый паттерн `bin/omavpn`:
  запуск `sing-box run -c <config>`, сигнал живому pid, идемпотентность,
  `refresh_anti_loop` → шов `reload_fn`).
- `system.py`: `NoopSystemProxy` (на Linux нет глобального прокси — честное
  «не применимо», PLAN §7); `PkexecElevation` (карта команд, pkexec или
  `sudo -n`; политика «pkexec не зовём из автоциклов» — на вызывающем);
  `GatewayPollingWatch` (опрос шлюза потоком: первый тик — состояние, далее
  изменения; ошибка пробы пропускает тик, баг подписчика не убивает поток);
  `LinuxProcesses` (/proc-механика из `common`, урок 4.0.12 вшит).
- `installer.py`: `ManifestComponentInstaller` (Installer поверх
  `ComponentInstaller` фазы 1; `remove_component` — честное удаление
  опубликованного файла с `is_safe_file_name` ДО удаления).
- `tests/test_platforms_linux.py` (43 теста): isinstance всех протоколов;
  конструкции команд; маркеры прав; разбор состояний; выбор юнита;
  валидация стратегии; pid-файл (включая живой жизненный цикл настоящего
  дочернего процесса); детерминизм watch; инсталлер на настоящем
  ComponentInstaller + LocalFs + фейковых http/locks.
- Ядро 1239 passed + 67 подтестов; правила импортов 6 passed; ruff чисто;
  приложения на базе (не менялись). Проверки (5 циклов): сверка
  констант с `actions.py` (юниты/таймаут/маркеры/каталоги — точное
  совпадение); 10 мутаций — все ловятся (первый прогон выявил гонку в
  тесте watch — тесты переписаны детерминированно); edge-ревью (+4 теста:
  мусорный pid-файл, pid=0, пустая команда, платформенная форма remove);
  достаточность; полная батарея + 3 прогона без флейков.

### Добавлено (фаза 5, подшаг 5A: platforms/common.py — реализации портов)
- Начало фазы 5 (решение владельца 10.12.2026: «добивать фазу 5
  полностью»); план подшагов 5A–5H озвучен до кода (D-041). Место
  реализаций диктуют правила импортов CI: прямой I/O запрещён в
  `core/*` и в `platforms/base.py` — значит кроссплатформенные
  реализации портов живут в `platforms/common.py`.
- `platforms/common.py` (491 строка): `SystemClock`, `LocalFs`
  (атомарная запись temp+`os.replace`, бэкапы bak1..bakN с лимитом),
  `AppPaths` (явные каталоги + `from_xdg` XDG/песочница + `from_appdata`
  %APPDATA%; HOME — из того же `environ`), `LockFileLocks` (O_CREAT|
  O_EXCL, stale 300 с, санитизация ключа), `UrllibHttp` (HTTPError→
  (код, пустое тело), max_bytes→OSError, UA — параметр), `SocketNet`
  (`tcp_probe` сокетом мс/-1; `default_gateway`: ip → route -n →
  route print, ошибка → None), `SubprocessProcess` (run/start;
  `kill_exact_path` только по точному пути exe: POSIX `/proc/<pid>/exe`
  + «(deleted)» + SIGTERM, Windows PowerShell Get-CimInstance+Stop-Process;
  `list_by_name`: /proc comm/tasklist CSV), `LoggingNotify`,
  `FileSecretsStore` (JSON через Fs, chmod 0600 POSIX, битый файл —
  честная ошибка).
- База LocalFs/LockFileLocks/UrllibHttp — tray `manager.py` (шаг A,
  D-017): AST-дифф — LocalFs/LockFileLocks идентичны оригиналу,
  UrllibHttp — только обобщение UA. Дедупликация с manager.py — на
  шагах внедрения (5E/5F).
- `tests/test_platforms_common.py` (45 тестов): контракт (isinstance
  каждого протокола) + реальное POSIX-поведение (tmp-каталоги,
  локальный сокет, /proc, сигналы) + Windows-ветки мок-тестами
  (конструкция команд, разбор вывода, диспетчер os.name).
- Ядро 1196 passed + 67 подтестов; правила импортов 6 passed; ruff
  чисто; приложения на базе (не менялись). Проверки (5 циклов):
  AST-дифф с manager.py; 9 мутаций во все классы — все ловятся;
  edge-ревью (ветка «(deleted)» exe, root_env пустой; исправлена
  автономность `environ` — HOME читался из процесса); ручной разбор
  ветвей (остаток — защитные OSError); полная батарея. Windows-ветки —
  мок-верификация конструкции/разбора, реальная платформа — CI windows
  (прецедент issue #2).

### Добавлено (фаза 4, подшаг 4K: presets — сценарии новичков, хвост D-036)
- Хвост D-036 закрыт по решению владельца (10.12.2026): сценарии
  новичков — чистая логика (каталог + нормализация значений), I/O на
  вызывающем (сценарий сам не пишет файлы и не перезапускает сервисы).
  `core/domain/presets.py`: `TRAY_SCENARIOS` (4 сценария: just/games/
  streams/max — копия tray `SCENARIOS` побайтово) + `TRAY_ZAPRET_MISSING_WARNING`
  + `_tray_scenario_value` + `tray_get_scenario`/`tray_apply_scenario`/
  `tray_scenario_state`. Шов `defaults` — как у `tray_matches` (D-036);
  `zapret_dir` читается из cfg. Прикладная оркестрация (запись файлов,
  перезапуск, TUN через `app.set_tun_enabled`) остаётся в приложении.
- `core/domain/config.py`: tray-секция нормализаторов сценариев —
  `normalise_telegram_mode`/`normalise_youtube_ws_mode`/
  `normalise_game_filter_mode`/`normalise_game_filter` + константы
  (`TELEGRAM_MODES`/`YOUTUBE_WS_MODES`/`YOUTUBE_WS_DEFAULT`/
  `GAME_FILTER_MODES` + regex полосы портов); `routing_mode` уже был (4B).
  `GAME_FILTER_RANGE_DEFAULT` не переносится (нормализаторы не используют).
- Golden с обеих сторон (паттерн 3C/…/4G): `tests/presets_corpus.py`
  (`TRAY_GET_SCENARIO_CASES` 10 + `TRAY_SCENARIO_APPLY_CASES` 12 +
  `TRAY_SCENARIO_STATE_CASES` 8) + `tools/capture_goldens_presets.py`
  (прогон вендоренного `presets` против ядра с subset-дефолтами, самосвертка)
  → `tests/goldens/presets_corpus.json` (83 кейса: tray 73 + omarchy 10);
  `tests/test_presets_tray.py` (98 тестов: goldens + живое сравнение
  сценариев + юниты — шов `defaults`, zapret-предупреждение, тот же `cfg`
  при неизвестном id, `manual`, нормализация фильтра, равенство каталога).
- Ядро 1151 passed; ruff чисто; приложения на базе (не менялись — чистый
  объём, переключение обёрток-делегатов фаза 5). Проверки (5 циклов):
  исчерпывающий дифф нормализаторов (60 значений) + каталог побайтово +
  170 комбинаций сценариев; дифференциальный фазз (4000 trial ×
  get+apply+state — расхождений нет); 6 мутаций (нормализация game_filter,
  `scenario_snapshot`, zapret-предупреждение, `manual`, strip в
  get_scenario, пробелы в game_filter) — все ловятся; edge-дифф (границы
  game_filter, `zapret_dir` не-строка, cfg не-словарь, не-строковый
  `scenario_id` — расхождений нет); golden детерминирован.

### Добавлено (фаза 4, подшаг 4J: wizard — tray-переходы, хвост D-037)
- Хвост D-037 закрыт по решению владельца (10.12.2026): tray-переходы —
  чистая логика (модель состояния + `failed:<step>` + schema 1→2), не I/O.
  `core/domain/wizard.py`: tray-секция — функциональные `tray_*`-аналоги
  вендоренного класса `Wizard` (apps/bypass-tray): `tray_normalise`
  (schema 1→2), `tray_load`, `tray_current_step`, `tray_can_back`,
  `tray_can_next`, `tray_advance`/`tray_next`/`tray_skip` (шов Clock
  `now`), `tray_back`, `tray_fail`, `tray_clear_failure`,
  `tray_set_result`, `tray_note`, `tray_reset`, `tray_to_state` (+
  `TRAY_SCHEMA`, внутренние `_tray_copy`/`_tray_known`). Ошибки — обычный
  `ValueError` с теми же сообщениями (golden сверяет имя типа). Прикладной
  `needs_run` (проверка компонентов — I/O) остаётся в приложении. Общий
  словарь шагов (`STEPS`/`SKIPPABLE`) — тот же, что у канонического FSM.
  Унификация API/модели сторон — по-прежнему фаза 5+.
- Golden с обеих сторон (паттерн 3C/…/4H): `tests/wizard_corpus.py`
  (`TRAY_NORMALISE_CASES` 12 + `TRAY_WIZARD_CASES` 37 переходов; старт
  `Wizard.load`/`tray_load`, ошибки по типу+тексту) +
  `tools/capture_goldens_wizard.py` (прогон вендоренного класса `Wizard` с
  мок-временем против ядра с швом `now`, самосвертка до записи) →
  `tests/goldens/wizard_corpus.json` (107 кейсов: omarchy 52 + tray 55);
  `tests/test_wizard_core.py` (130 тестов: goldens + живое сравнение
  переходов + юниты — полный прогон, семантика `failed:`, шов Clock, тип
  `ValueError`).
- Ядро 1113 passed; ruff чисто; приложения на базе (не менялись — чистый
  объём, переключение обёрток-делегатов фаза 5). Проверки: побайтовый
  дифф каждой функции с вендоренным классом; дифференциальный фазз (3000
  trial × 1–6 операций, случайные состояния/последовательности —
  расхождений нет); 6 мутаций (`failed:` в current_step/normalise/can_next,
  skip стратегии, сообщение первого шага в back, reset без затирания) —
  все ловятся; edge-дифф (`failed:` с пустым хвостом, `failed:done`,
  не-строковый ключ notes, `done_at=True`, вложенный results, falsy
  result — 19 кейсов, расхождений нет).

### Добавлено (фаза 4, подшаг 4I: E5 — аддитивные транспорты омальшн в ядро)
- Отложение D-029 (E5 share-парсеры) закрыто по решению владельца:
  **ядро (tray) wins при конфликте (D-025) + аддитивно транспорты омальшн**
  (httpupgrade/xhttp/http/tcp-header + h2→http), которых ядро раньше не
  покрывало (D-038).
- Метод — **аддитивный хелпер, не слияние парсеров**: ядерные парсеры
  (`parse_vless`/`parse_vmess`/`parse_trojan`) обрабатывают ws/grpc/kcp/tcp
  и tls/reality по своим правилам (tray-эквивалентность фазы 0 сохранена —
  существующие ветки не тронуты). Хелпер
  `links/parsing._add_monolith_transport` вызывается после существующей
  транспорт-цепочки и добавляет только непокрывавшиеся транспорты.
  Страховка аддитивности — существующие goldens links (80 тестов прошли
  нетронутыми).
- Известный минорный шов (задокументирован, не в корпусе): омальшн
  `_parse_vmess` мапит `data["type"]` (kcp header) в `headertype`; ядерный
  хелпер читает `params["headertype"]` — влияет только на связку
  vmess+tcp-header.
- Тесты (живое сравнение + замороженные, proportionate аддитивным
  транспортам): `tests/links_transport_corpus.py` (13 новых транспорт-
  ссылок + 3 существующих) + `tests/test_links_monolith_transport.py`
  (24 теста: живое сравнение транспорт-настроек ядра с омальшн
  `_stream_settings` — параметры как у омальшн-парсеров (vless/trojan —
  URL-query, vmess — base64-JSON); замороженные утверждения (все ОС);
  аддитивность). Omavpn-загрузка со скипом на windows (правило fcntl).
- Ядро 1054 passed; ruff чисто; приложения на базе. Проверки: 5 мутаций
  хелпера (h2-алиас, host-список, tcp-header headertype, xhttp mode,
  вставка в trojan) — все ловятся, пробелов нет.
- **ФАЗА 4 (чистый объём, 4A–4I) ЗАКРЫТА; хвосты закрыты (решение
  владельца 10.12.2026):** tray-Wizard-переходы — 4J (D-039), сценарии
  новичков — 4K (D-040). Отложено в фазу 5 (I/O-оркестрация через порты):
  health-пробы, guard-heal, panic-дедлайн, transfer/updates-оркестрация,
  слияние контрактов пресетов.

### Добавлено (фаза 4, подшаг 4H: wizard — чистый FSM мастера)
- `core/domain/wizard.py`: канонический omarchy-FSM мастера настройки
  (PLAN §3 — «FSM-мастер»; PLAN §9 — «golden-тесты routes/health/wizard
  из обоих проектов»): `STEPS`/`SKIPPABLE` (8 шагов онбординга — общий
  словарь сторон; strategy пропустить нельзя), `blank`/`normalise`/
  `report`/`status`/`next`/`back`/`skip`/`finish`/`later`/`reset`/
  `configured`/`needs_run` + **шов Clock** `now` (omarchy `_advance`/
  `finish` зовут `time.time()`; ядро принимает `now` параметром, при
  `None` — поведение оригинала) + tray-хелпер `tray_is_done` (D-037).
- **Расхождение сторон** (не унифицировано): tray-мастер — класс `Wizard`
  с ДРУГОЙ моделью состояния (`schema/results/notes`, без
  `needed`/`done[]`/`snooze_until`) и прикладным `needs_run` (проверка
  установки компонентов — I/O). Ядро несёт канонический omarchy-FSM;
  tray-переходы (`current_step`/`can_back`/`can_next` — требуют
  tray-нормализации) и унификация API — фаза 5+.
- Golden с обеих сторон (паттерн 3C/…/4G): `tests/wizard_corpus.py` +
  `tools/capture_goldens_wizard.py` (самосвертка; vendored-FSM с
  замоканным `time.time`, core — с швом `now`; ошибки по типу+тексту
  `WizardError`) → `tests/goldens/wizard_corpus.json` (58 кейсов);
  `tests/test_wizard_core.py` (71 тест: goldens + живое сравнение +
  юниты переходов/шов Clock/правил needs_run/configured/tray-хелпера).
- Ядро 1030 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  FSM (последний шаг не ставит done, skip стратегии, back с первого шага,
  игнор сна в needs_run, vpn-on в configured, done_at в finish) — все
  ловятся, пробелов нет.

### Добавлено (фаза 4, подшаг 4G: пресеты — tray-каталог + matching-семантика)
- Отложение D-022 закрыто: контракты apply/active сторон **несовместимы**
  (tray: новый словарь + matching-active; omarchy: мутация + snapshot +
  PresetError) — ядро несёт обе семантики: omarchy канонические
  `apply`/`active` (2A) + tray-секция здесь (D-036).
- `core/domain/presets.py` tray-секция: `TRAY_PRESETS` (каталог 4
  сценариев: zapret/vpn/telegram/max — копия tray) + `tray_get`/
  `tray_title`/`tray_apply` (НОВЫЙ словарь, неизвестный id — тот же
  объект)/`tray_matches` (шов `defaults`: tray берёт отсутствующие ключи
  из `DEFAULTS` приложения — ядро принимает дефолты параметром;
  `routing_mode` — через ядерный `config.normalise_routing_mode` 4B)/
  `tray_active` (matching-active).
- **Отложено**: подсистема сценариев новичков (`get_scenario`/
  `apply_scenario`/`scenario_state` — tray-специфична, переплетена с
  `config`); слияние контрактов apply/active в единый — фаза 5+.
- Golden с обеих сторон (паттерн 3C/…/4F): `tests/presets_corpus.py` +
  `tools/capture_goldens_presets.py` (самосвертка; subset-дефолты tray
  (ключи values) и omarchy (`PRESET_KEYS`) хранятся в golden — тест
  самодостаточен) → `tests/goldens/presets_corpus.json` (53 кейса);
  `tests/test_presets_tray.py` (60 тестов: goldens + живое сравнение +
  юниты несовместимости контрактов и шва defaults).
- Ядро 957 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  (мутация вместо нового словаря, булева строка, matching→первый пресет,
  нормализация routing_mode, snapshot, strip в tray_get) — все ловятся
  (пробел strip-кейса закрыт: добавлен `" zapret "`), пробелов нет.

### Добавлено (фаза 4, подшаг 4F: transfer — чистое ядро переноса)
- Отложение D-022/D-023 закрыто в чистом объёме: зависимости
  (`config`/`routes`/`secrets`) теперь в ядре (2A/4B), поэтому чистое ядро
  переносится. Оркестрация export/import и I/O — фаза 5.
- `core/domain/transfer.py`: tray-база — `settings_from` (шов
  `known_keys`: tray итерирует `config.DEFAULTS` — схема приложения, ядро
  принимает ключи параметром), `routes_payload` (через ядерные
  `routes.normalise_routes`/`routes.routes_payload` 4B), `routes_for_export`
  (safe — без имён серверов), `coerce_setting` (списки настроек — СТРОКИ),
  `mode_setting` (через ядерный `config.normalise_routing_mode`) +
  `SECRET_KEYS`/`ROUTES_KEY`/`FORMAT_VERSION`; атомы omarchy — `decode`
  (лимит `MAX_BYTES`), `count_links` (`LINK_RE`), `coerce` (списки
  переноса — СЛОВАРИ), `profile_map`, `routing_signature`,
  `enabled_routing_conflicts`, `fail` + `MAX_BYTES`/`MAX_LINKS`/
  `OMARCHY_SECRET_KEYS`/`META_KEYS` (D-035).
- **Расхождения сторон** (не унифицированы): tray — «safe/full + coerce»
  (списки строк); omarchy — «canonical + лимиты + сигнатуры» (списки
  словарей). Ядро несёт чистое ядро каждой стороны под своими именами;
  слияние семантик export/import — фаза 5.
- **Отложено** (зависимости, фаза 5): `coerce_subscription`/
  `canonical_subscription` (`vpn.valid_subscription_url`), `coerce_profiles`
  (`profiles.validate_import_profile`), оркестрация export/import (файлы/
  бэкап/применение), состояние подписки, сети (`_networks_for_export`).
- Golden с обеих сторон (паттерн 3C/4B/4C/4D/4E): `tests/transfer_corpus.py`
  + `tools/capture_goldens_transfer.py` (самосвертка; `known_keys` в
  golden — тест самодостаточен; bytes/huge/object() — юнит-тесты, вне
  golden: не JSON) → `tests/goldens/transfer_corpus.json` (78 кейсов);
  `tests/test_transfer_core.py` (86 тестов: goldens + живое сравнение +
  юниты шва/bytes/huge/расхождений).
- Ядро 899 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  (kept-строки/kept-словари, регистр сигнатуры, enabled-проверка, лимит
  decode, рекурсия count_links) — все ловятся, пробелов нет.

### Добавлено (фаза 4, подшаг 4E: updates — чистое ядро версий/релиза/URL)
- `core/domain/updates.py`: tray-база — `version_tuple`/`is_newer`
  (версии приложения; ОТЛИЧНЫЙ алгоритм от `versions.version_key`:
  пререлиз по «-»/«+», все-цифровые части, без поиска в середине строки),
  `release_from` (нормализация записи релиза), `safe_url` (только https +
  разрешённые домены GitHub — копия tray `updates._safe_url`),
  `parse_release` (архив по точному имени `obhody-<version>.zip`,
  пререлизы/черновики — пропуск) + константы `ASSET_TEMPLATE`/
  `ALLOWED_UPDATE_HOSTS`; атомы omarchy — `strip_v`/`package_key`/
  `package_compare`/`is_outdated` (пакетное сравнение pacman/AUR
  `epoch:version-pkgrel`; непакетный путь — `versions.version_key`,
  побайтово идентичен omarchy `_version_key` — не дублируется) +
  `PACKAGE_RE`/`EPOCH_PREFIX` (D-034).
- **Шов «partial + явная установка по дефолту»** (PLAN §9): флаг partial —
  результат I/O-оркестрации проверки (фаза 5); «явная установка по
  дефолту» — прикладное решение (миграция `auto_update_components` — 4A
  `migrate_auto_update`, таблица §12.1).
- **Объём**: I/O-механизмы и сценарии — фаза 5 (сервисный уровень на
  фейковых портах): HTTP-загрузки, кэш-файлы, скачивание/распаковка
  архивов, UAC-эскалация (порт Elevation), написание/запуск скрипта
  (`self_update`), оркестрация (`latest_release`/`check`/`start`), флаг
  partial из результатов проверки, сценарии «частичный сбой GitHub»/
  «отказ UAC»/«прерванная публикация».
- Golden с обеих сторон (паттерн 3C/4B/4C/4D): `tests/updates_corpus.py` +
  `tools/capture_goldens_updates.py` (самосвертка vendored==core) →
  `tests/goldens/updates_corpus.json` (88 кейсов); `tests/test_updates_core.py`
  (96 тестов: goldens + живое сравнение + юниты различий tray/omarchy-
  версий, пакетного сравнения, безопасности URL). Tuple-функции
  (`version_tuple`/`package_key`) в golden-тестах нормализуют кортеж →
  список (JSON round-trip).
- Ядро 813 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  (пререлиз в version_tuple, `<=` в is_newer, проверка домена в safe_url,
  пререлиз в parse_release, pkgrel в package_compare, неразборчивая в
  is_outdated) — все ловятся, пробелов нет.

### Добавлено (фаза 4, подшаг 4D: guard/эскалация + panic — чистая политика)
- `core/domain/guard.py`: политика эскалации VPN — `VPN_MAX_SERVERS` (5),
  `VPN_BACKOFFS` (15/30/60 мин), `VPN_HEAL_DELAY` + `vpn_backoff(attempts)`,
  `overdue(last_ts, minutes, now)` (шов Clock: tray зовёт `time.time()`
  сам, ядро принимает `now` параметром), `server_ids(row)`,
  `broken_services(health)`, `escalation_snapshot(...)` — срез эскалации
  от состояния-параметров (в tray состояние — модульные глобалы; ядро
  чистое, приложение передаёт состояние; «оверрайды переживают аудит» —
  прикладное состояние, ядро даёт срез).
- `core/domain/panic.py`: чистое правило владения системным прокси —
  `has_port`/`split_proxy_endpoint`/`proxy_server_is_ours`/
  `proxy_pac_is_ours` + константы (`PROBE_URL`/`PROBE_OK`/`ISOLATED_ERROR`/
  `FOREIGN_PROXY_REASON`/`PROXY_MARKER`/`PROXY_LOCAL_HOSTS`/
  `LOCAL_HOSTS_BARE`): хост сверяется целиком, не подстрокой
  (`127.0.0.1.evil` — чужой); PAC требует локальный хост.
- **Объём**: I/O-механизмы — фаза 5: heal-перезапуски сервисов,
  `_escalate_override` (запись файла + журнал + глобалы), `_sync_network`,
  `restore_system_proxy`/`_stop_vpn`/`_stop_tun`/`_refresh_wininet`
  (реестр/netsh/процессы), `own_proxy_port`/`proxy_is_ours` (фолбэк
  config), `_query_value` (winreg), omarchy `disable_all` (systemctl),
  управление глобалами эскалации, оркестрация panic с дедлайном.
  **kill по точному пути** — контракт порта Process (`kill_exact_path`,
  фаза 0): суперсет tray-подхода «по имени» (`taskkill /im`); реализация —
  адаптеры фазы 5.
- **Расхождение сторон** (D-033, не унифицировано): tray panic — возврат
  прокси/остановка VPN (реестр/netsh); omarchy panic — `disable_all`
  (systemctl). Ядро — чистое правило владения прокси; механизмы —
  адаптеры фазы 5.
- Golden (паттерн 3C/4B/4C): `tests/guard_corpus.py` +
  `tools/capture_goldens_guard.py` (самосвертка; глобалы tray
  устанавливались на время захвата, `overdue` — с mock `time.time`) →
  `tests/goldens/guard_corpus.json` (76 кейсов); `tests/test_guard_core.py`
  (85 тестов: goldens + живое сравнение + юниты политики и расхождений).
- Ядро 717 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  (индекс бэкоффа, «метки нет», список сломанных, next_at, подстрока хоста,
  требование локального хоста PAC) — все ловятся, пробелов нет.

### Добавлено (фаза 4, подшаг 4C: health — чистое ядро вердиктов)
- `core/domain/health.py` (~337 строк): tray-база побайтово — `verdict`
  (агрегация fail/warn/ok; пустой отчёт → warn: «проверок не было» ничем
  не лучше проблемы), `health_item`/`why` (конструкторы), `custom_item_state`
  (отказ — warn, у критичной — bad), `proxied_groups` (флаги маршрута
  YouTube/Discord), нормализация `health_items` (`default_health_items` +
  `health_text/bool/timeout/via/level` + `valid_https/tcp_target` +
  `normalise_expect` + `normalise_health_items` + константы `HEALTH_*`);
  атом omarchy `liveness_changed`/`LIVENESS_CHANGED_KEYS` (копия omavpn
  `changed` — сравнение по ключам состояния без времени `checked_wall`/
  `mono`). Публичные имена — без `_`-префикса tray (D-032).
- **Объём**: per-service вердикт-машины (`_check_youtube/_check_discord/
  _check_zapret/_check_tun/_check_vpn/_check_tgws`/своя) и пробы
  (HTTP/TCP/YouTube-video/TLS/`tun.status()`) — **фаза 5**: переплетены с
  живыми пробами (пробы через порты Net/Http/Process + внедрение).
  `_check_zapret` не взят и при чистой логике — зовёт `_tun_active` →
  `tun.status()` (I/O).
- **Расхождения сторон** (не унифицированы, D-032): tray health — дашборд
  сервисов; omarchy liveness — наблюдаемое состояние VPN/zapret
  (процесс-основа, `/proc`). Ядро несёт чистое ядро каждой стороны.
- Golden с обеих сторон (паттерн 3C/4B): `tests/health_corpus.py` +
  `tools/capture_goldens_health.py` (самосвертка vendored==core) →
  `tests/goldens/health_corpus.json` (123 кейса); `tests/test_health_core.py`
  (125 тестов: goldens + живое сравнение + юниты правил и расхождений).
- Ядро 632 passed; ruff чисто; приложения на базе. Проверки: 6 мутаций
  health-ядра — все ловятся golden/живым сравнением, пробелов нет.

### Добавлено (фаза 4, подшаг 4B: routes — слияние маршрутной логики в ядро)
- Метод: **tray-база побайтово + атомы omarchy отдельными именами**;
  жёсткое унифицирование не делается — стороны расходятся ПОСТРОЕНИЕМ
  (нормализация домена: tray извлекает хост из URL/порта/`*.`, omarchy —
  простой strip; валидация: tray чинит и объясняет, omarchy строго
  отклоняет; хранилища: `xray_routes` route/server vs `route_overrides`
  path/reason/ts; словари режимов: `blocked/all` vs `normal/all`; Discord:
  строка vs bool) — все расхождения документированы (D-031) (PLAN §9:
  «golden-тесты routes из обоих проектов»).
- `core/domain/routes.py` (348 строк): tray-база (`clean_domain`,
  `normalize_user_domain`, `is_valid_domain`, `normalise_routes`,
  `routes_payload`, `user_routes`, `decide`, `decide_route`,
  `_is_stream_domain`, `SERVICE_DOMAINS`, `DEFAULT_DOMAINS` — побайтовые
  копии) + атомы omarchy (`omarchy_norm_domain`, `omarchy_valid_domain` —
  докстринг оригинала дословно, `parse_route_overrides` — warn→notes как
  в `xrayconfig` D-024, `DOMAIN_RE`, `ROUTE_PATHS`).
- `core/domain/config.py` (66 строк): `ROUTING_MODES`/`DISCORD_VIA_MODES`/
  `normalise_routing_mode`/`normalise_discord_via` (tray-копии) + атомы
  omarchy `OMARCHY_ROUTING_MODES`/`omarchy_routing_mode`/
  `omarchy_discord_via_is_vpn`.
- Хирургия `xraygeneration` (+22/−154): регионы копий (маршруты + режимы)
  → импорты `.routes`/`.config`; шов 3B №3 закрыт; мёртвый `import
  urllib.parse` удалён; поведение побайтово прежнее (golden-корпус 16
  кейсов + живое сравнение + замороженные goldens — зелёные).
- Golden с обеих сторон (паттерн 3C): `tests/routes_corpus.py` (единый
  источник входов) + `tools/capture_goldens_routes.py` (захват из
  вендоренных источников с самосверткой) → `tests/goldens/routes_corpus.json`
  (145 кейсов: 96 tray + 49 omarchy); `tests/test_routes_core.py` (153
  теста: goldens + живое сравнение + юниты расхождений + wiring замены
  копий); omavpn-загрузка со скипом на windows (правило fcntl).
- Ядро 507 passed; приложения на базе (не менялись). Пройдены 5 циклов:
  находки — парафразированный докстринг omarchy-атома (восстановлен
  дословно), 3 непокрытые ветви корпуса (добавлены), бессмысленный кейс
  конфликта словаря (заменён), мёртвый импорт (ruff); 6 мутаций + 148
  проб — пробелов нет.

### Добавлено (фаза 4, подшаг 4A: механизм миграции данных в ядро, §11)
- `core/domain/migrate.py` — чистые преобразования: атомы omavpn 4.1.2
  (`truthy`/`as_int`/`as_float`/`json_norm`/`norm_domain`/`count_entries`/
  `route_overrides`; отличия от оригиналов документированы, сверка
  побайтовая) + `normalise_auto_update_components` (копия tray) +
  `migrate_auto_update` — таблица решений §12.1: сохранённое `true`
  (неразличимо со старым дефолтом) → переключение на «проверка + явное
  подтверждение» с заметкой; `false`/мусор/нет ключа → `False`;
  `already_migrated` → выбор пользователя сохраняется (D-030).
- `core/services/migrate.py` — механизм на примитивах существующего
  порта Fs (без хирургии портов): `JsonLoad`/`load_json` (битый файл —
  копия `*.bak-<stamp>` с дедупликацией по содержимому и заметка;
  нечитаемый — честная ошибка без копии; исключений наружу нет),
  `backup_file` (уникальное имя со счётчиком — семантика omarchy),
  `migrate_json_file` (чтение → transform → бэкап перед записью →
  запись только при реальном изменении → отчёт; идемпотентен; ошибки
  transform не глотает — это баг кода).
- Расположения (§11 «%APPDATA% против XDG»): механизм не знает про
  пути — каталог выдаёт вызывающий (порт Paths); тест
  `test_location_independent` подтверждает независимость.
- Внедрение в приложения (omarchy `migrate_legacy`, tray `load_config`)
  — отложено до фазы 5: внедрение по одному модулю за раз, с
  golden-сверкой оригиналов (риск сьютов 1386/1527 без отдельного
  прохода не оправдан).
- Тесты: 95 (`test_migrate_domain.py` — 82 с живым сравнением
  вендоренных оригиналов; `test_migrate_service.py` — 13 по чек-листу
  §11 на фейковом Fs); ядро 354 passed; приложения на базе. Пройдены
  5 циклов: находки — мёртвый параметр `count_entries`, потерянный
  комментарий tray-копии, неточный докстринг (цикл 1); мутации 5/5
  ловятся сьютом (цикл 3); числа записей пересчитаны командами (цикл 5).

### Добавлено (фаза 3, подшаг 3E: переключение приложений на ядро)
- Метод — **обёртка-делегат**: сигнатура приложения и прикладные края
  (швы) остаются, тело делегирует ядро; мёртвый код удалён только после
  сверки ссылок по src+tests+docs+smoke (−1412 строк) (D-029).
- tray: `build_config` → `xraygeneration.build_config` (шов
  `servers=None → cached_servers()` — D-026 №1 закрыт на стороне
  приложения); links-парсеры и `links_from_text` → `core/domain/links`
  (диспетчер `parse_link` и сообщение о неподдерживаемых схемах —
  политика приложения, сохранены; шов `_warn_once` vless-flow без tcp
  воспроизведён — условие и текст как в v2.0.3.1); `blocked._parse` →
  `parse_bytes` (пороги/stat-кэш `_valid` — прикладные).
- Эквивалентность доказана корпусами: links — 33 ссылки + 10 текстов,
  0 расхождений (единственное отличие — молчание ядра о flow, шов
  D-005); blocked — синтетика 8/8 плюс реальная сверка D-021.
- Ревью 3E (5 новых независимых циклов: подлинность по worktree,
  статический аудит, мутационное тестирование, деградация без ядра,
  пересчёт чисел): удалён ставший мёртвым `import fnmatch` (omavpn);
  закрыт пробел покрытия шва `servers=None` — 2 теста
  `ServersSeamTests` (мутация шва теперь ловится); числа записей
  пересчитаны (33 ссылки, −1193 строки tray).
- omarchy: `build_xray` → `xrayconfig.transform_subscription_config`
  (края приложения: граница профиля, теги нод из `nodes()`, `warn`,
  путь `XRAY_LOG`; константы портов/тегов передаются явно); удалён
  мёртвый кластер хелперов балансировщика и `import copy`;
  `_strip_balancers` сохранён (второй вызов — probe-путь).
- CI apps-omarchy ставит ядро (`pip install -e .`): ленивый импорт в
  `build_xray`, как в `manager.py` tray.
- E5 (share-парсеры omavpn) — сознательное отложение: ядро не покрывает
  транспорты монолита (httpupgrade/xhttp/http/tcp-header, D-025);
  слияние — фаза 4 по golden-тестам обеих сторон.
- Сьюты: ядро 259; tray — дифф с базой пуст (62 платформозависимых);
  omarchy — 1527; capture-тулы самосверили 6+16 кейсов, golden-файлы
  не изменились. Пройдены 5 независимых циклов «тесты — ревью — кодер»
  (находки — дефекты проб, не кода).

### Добавлено (фаза 3, подшаг 3D: CI `xray -test` на обеих ОС)
- `tools/ci_xray_goldens.py` — две фазы: `install` (xray из манифеста
  механизмами ядра: валидация + `detect_platform` + `asset_url`; sha256
  до распаковки; несовпадение — отказ) и `test` (22 golden-конфига:
  трансформация 3A + генерация 3C; правка `log.error`; запуск
  `xray -test -c` с `XRAY_LOCATION_ASSET` — паттерн tray).
- CI-задача `xray-test` (матрица ubuntu+windows, timeout 20 мин).
- Живое `xray -test` обнажило нереалистичность фикстур (vless без
  `encryption: "none"`, балансировщик без `tag`, ссылка с
  `security=tcp`) — фикстуры исправлены, golden перезахвачены с
  самосверткой tray/ядро; локально **22/22 на Linux** (D-028).

### Добавлено (фаза 3, подшаг 3C: суперсет-аудит + замороженные goldens)
- Аудит всего списка суперсета PLAN §9 по коду (таблица — D-027): пункты
  Xray-стороны покрыты 3A/3B; DNS-inbound tray-TUN (:53→dns outbound +
  DoH-секция) — в 3B; двойной резолвер sing-box — linux-TUN, по §16 TUN
  не объединяется (адаптер/фаза 5).
- Замороженные goldens генерации: `tools/capture_goldens_xraygeneration.py`
  (захват вывода tray `build_config` с самосверткой tray/ядро) →
  `tests/goldens/xraygeneration_corpus.json` (16 кейсов); единый источник
  входов `tests/xraygen_corpus.py` — goldens и живое сравнение не
  разъедутся. Тесты генерации: 35 (16 замороженных + 16 живых + 2
  структурных + шов); ядро 259 passed.

### Добавлено (фаза 3, подшаг 3B: генерация конфига Xray из tray)
- `core/domain/xraygeneration.py` (779 строк) — честное извлечение
  `build_config` (18 параметров: режимы blocked/all, TUN, droute/game/
  discord/stream-флаги, приоритетные домены, user_routes v1/v2 со своим
  сервером, blocked_rule, dns_hosts, stats-порт) и его замыкания
  зависимостей: хелперы, константы доменов/DoH/verify, `BuiltConfig`,
  копии `routes.clean_domain/normalize_user_domain/normalise_routes/
  SERVICE_DOMAINS` и `config.normalise_*` (до слияния фазы 4).
- Метод — механическое извлечение через ast + текстовая сверка 30
  блоков побайтово (2 формат-нормы 90→88); 4 шва задокументированы
  (D-026), включая graceful-поведение `servers=None`.
- Goldens: живое сравнение core и tray `build_config` на корпусе 16
  кейсов — конфиг и предупреждения совпадают побайтово; + 2
  структурных + 1 шов-тест (19 всего). Ядро 243 passed.

### Добавлено (фаза 3, подшаг 3A.2: links — надмножество из монолита)
- `parse_socks` — формы и дефолтный порт 1080 из `_parse_socks`
  монолита; эквивалентность с ним структурная (4 ссылки побайтово).
- Схемы `socks`/`socks5`/`shadowsocks` (алиас ss) — в Supported-схемах,
  разделителем ссылок и `parse_link`; `SHARE_LINK_UNSUPPORTED`
  (hysteria2/hy2/hysteria/tuic/wireguard/wg).
- `parse_share_links` — семантика монолита: пропуск комментариев/пустых,
  `RuntimeError` со списком неподдерживаемых схем при пустом результате,
  propagate ошибок парсеров; форма — дескрипторы ядра (обвязка конфигов —
  приложение, фаза 3E).
- Расхождения монолита задокументированы (D-025): flow без tcp-проверки,
  свои правила streamSettings, ss без SIP002-плагина, socks без проверки
  хоста и т.д. — эталон ужесточения ядро; эквивалентность с tray
  перепроверена (текст ошибки о неподдерживаемых — тип-эквивалентен).
- Тесты: 19 (`test_links_socks.py`); ядро 224 passed; приложения на базе.

### Добавлено (фаза 3, подшаг 3A: xrayconfig — трансформация конфига)
- `core/domain/xrayconfig.py` — честное извлечение трансформации
  `build_xray` из `bin/omavpn` (omarchy 4.1.2): нормализация inbounds
  (SOCKS 10808/HTTP 10809), вход Bot API (10810) с правилами ДО
  глобальных, выбор ноды с починкой балансировщика (fallbackTag/
  balancerTag/покрытие селектора), blackhole fail-closed. Отличия от
  монолита задокументированы (D-024): константы-параметры, warnings-
  список, теги-строки, границы профиля — в приложении.
- Golden-механика: `tools/capture_goldens_xrayconfig.py` (захват из
  вендоренного монолита через importlib+стабы, фиксированный HOME,
  самосвертка) → `tests/goldens/xrayconfig_transform.json` (6
  сценариев); `tests/test_xrayconfig.py` — 10 тестов (6 golden +
  живое сравнение как защита от дрейфа + 3 юнита хелперов).
- Самосвертка захвата поймала реальное расхождение при написании
  модуля (индексация тегов-строк) — механизм работает.
- Ядро: 205 passed; приложения не менялись (tray diff 0, omarchy 1527).

### Добавлено (фаза 2, подшаг 2C: пресеты и шаблоны профилей)
- `core/domain/presets.py` — сценарии настроек: копия bypass-omarchy
  4.1.2 с единственной адаптацией (явный параметр `defaults` вместо
  импорта конфига приложения); механический дифф подтвердил: логика
  идентична. Юнион-тесты: 10 перенесённых кейсов + 3 новых на `defaults`
  (включая нормализацию строк).
- `core/domain/profile_templates.py` — побайтовая копия tray
  `profile_templates.py` (10 шаблонов: cs2/dota2/valorant/…); 6 тестов
  каталога.
- Зафиксировано расхождение семантик apply/active (tray: новый словарь +
  matching; omarchy: мутация + scenario_snapshot): слияние каталогов и
  семантик — фаза 4 по golden-тестам обеих сторон (D-022).
- Ядро: 195 passed; приложения не менялись (tray = базовые 62, дифф
  пуст; omarchy = 1527).

### Добавлено (фаза 2, подшаг 2B: blocked-валидация в ядро)
- `core/domain/blocked.py` — чистый protobuf-разбор GeoSiteList из
  bypass-tray `blocked.py` (копирование без переписывания) + `is_valid`
  с явными порогами (в tray — `MIN_SIZE`/`MIN_COUNT`, ядро не навязывает).
- Тесты: 19 (синтетический protobuf; сценарии smoke «обрезанный файл»/
  «мусор с сигнатурой»); сверка с реальным `geosite-refilter.dat`
  (1.74 МБ, 81395 доменов): идентичный результат обоих парсеров (D-021).

### Добавлено (фаза 2, подшаг 2A: листовые модули в ядро)
- `core/domain/secrets.py` — маскирование секретов (копия bypass-omarchy
  4.1.2 как суперсета: ссылки/параметры/структуры + ссылки подписок в
  свободном тексте); юнион-тесты: 29 tray-кейсов проходят без изменений
  (конфликтов поведения нет) + 10 омарчи-кейсов (D-020).
- `core/domain/versions.py` — `version_key` (алгоритм omarchy: версия в
  любом месте строки, четырёхчастные, «1.0.8-1», хвостовые нули) +
  публичный `version_gt`; юнион тест-кейсов обоих проектов (15 тестов).
- Приложения не менялись (переключение — фаза 5): tray = базовые 62
  падения (дифф пуст), omarchy = 1527 passed; ядро = 157 passed.

### Добавлено (фаза 1, шаг C1: установщики omarchy на манифест)
- Хелпер `apps/bypass-omarchy/bin/manifest-read.py`: пины xray/sing-box/
  tg-ws-proxy из манифеста монорепо для eval (поиск вверх + env
  `BYPASS_MANAGER_MANIFEST`; коды 0/1/2/3; явный `--arch` не откатывается
  на uname).
- `install.sh` и `tgwsproxy/install.sh`: версии/хеши/имена ассетов —
  из манифеста (приоритет: env > манифест > фолбэк-хардкод). Фолбэки
  сохранены и закрыты тестом дрейфа; guard SB_ASSET не даёт 404 при
  env-переопределении версии; arm64 tgws — по-прежнему сборка из
  исходников. Маркерный тест assets-by-arch герметичен и не менялся.
- Тесты: 16 в `tests/test_manifest_read.py` (архитектуры, отказы,
  env-override, eval под `set -euo pipefail`, дрейф фолбэков); сьют
  omarchy 1527 passed.
- D-019; C2 (полная бутстрап-цепочка §5.3) — после упаковки ядра.

### Добавлено (фаза 1, шаг B: все пути загрузок tray — на манифест)
- Ядро: ComponentInstaller поддерживает форму `file` (одиночный файл
  релиза); порядок проверок — форма → pinned → имя файла → sha256 → URL
  (D-018). Манифест: сплит `zapret` (assets, windows/amd64, тег 2.0.0)
  + `zapret2` (file, linux, v1.0.8, manual).
- Tray: швы `_fetch_verified`/`_pinned_version` (ленивый импорт
  manager); мигрированы `install_zapret`, `install_tgws`,
  `update_zapret`, `_install_xray` (часовая автоустановка),
  `blocked.update` — дыра «latest без хеша» закрыта во всех путях
  установки. Информационные пути (`latest_zapret_release`,
  `_update_zapret_isolated`) оставлены на `latest_asset` намеренно
  (§5.5.2).
- Тесты: ядро 103 (+4: форма file, пустое имя, zapret-ассет, legacy-
  форма); tray 1386 (+5: blocked.update ×2, pinned_version ×3), моки в
  4 файлах перепривязаны на новые швы; падений Tray — ровно базовые 62.
- Пройдены 5 независимых циклов «тесты — ревью — кодер» (новая
  структура разработки): находки — порядок URL в установщике, байтовые
  литералы, W292.

### Добавлено (фаза 1, шаг A: загрузки bypass-tray через ядро)
- `apps/bypass-tray/src/bypass_tray/manager.py`: настоящие порты
  (Http — urllib, Fs — pathlib с `os.replace`, Locks — portable лок-файл),
  поиск манифеста (env → bundle PyInstaller → поиск вверх), точка входа
  `fetch_verified_asset()` (D-017).
- `xray._download_core` переведён на манифест: закреплённый тег + sha256
  до распаковки; ленивый импорт (tray не ломается без установленного
  ядра); старый контракт неудачи (`False`) сохранён. Путь
  `components_auto` (часовая автоустановка) — шаг B.
- `tests/test_manager.py` — 21 офлайн-тест: порты, манифест, загрузка,
  лок-файл (включая stale-отбор), LocalFs (включая ротацию бэкапов),
  UrllibHttp (HTTPError, oversize), распаковка и уборка временных файлов.
- CI apps-tray: установка ядра (`pip install -e .`) перед сьютом.

### Добавлено (монорепо, D-016)
- Вендорены приложения-снапшоты: `apps/bypass-tray` (v2.0.3.1, def3d8b) и
  `apps/bypass-omarchy` (v4.1.2, 073db4f). Исходные репозитории заморожены —
  изменения не вносятся, история остаётся там.
- CI-задачи сьютов приложений: tray — windows-latest (unittest; часть
  тестов платформозависима), omarchy — ubuntu-latest (pytest).
- Общий прогон на Linux: ядро 94 passed; omarchy 4.1.2 — 1511 passed;
  tray — только на Windows (см. CI).
- Починен вендоренный тест omarchy
  `test_running_binary_rejects_inplace_write_but_accepts_rename`: на
  файловых системах раннеров ETXTBSY не возникает — теперь такая среда
  честно скипается (на Linux поведение ядра проверяется как раньше).
  Job-ам приложений добавлены timeout-minutes.

### Добавлено (манифест полностью закреплён)
- zapret: windows `2.0.0` (zapret-discord-youtube-2.0.0.zip), linux
  `v1.0.8` (zapret2-v1.0.8.tar.gz; хеш бинарника linux-x86_64/nfqws2
  сверен с upstream sha256sum.txt — совпал).
- refilter: `25112026` (geosite.dat; в приложении переименовывается в
  geosite-refilter.dat). Чек-лист §5.2.1: **0 TODO-строк**.
- `asset_url`: явный `release_tag` для тегов без префикса `v` (D-015).
- Валидатор: проверка sha256 у формы `file`, если поле присутствует.

### Добавлено (фаза 1 — манифест и загрузчик)
- `core/domain/manifest.py`: валидация схемы манифеста (единый источник
  правды, перенесена из tools), `detect_platform` (честный отказ на
  неизвестной связке §5.5.1), `asset_url` (GitHub-релиз по закреплённому
  тегу / url_base; «latest» не источник — D-015), `verify_sha256`.
- `core/services/manifest/`: `loader` (чтение через порт Fs),
  `ComponentInstaller` — загрузка → sha256-сверка ДО публикации → staging
  в том же каталоге → атомарная замена одним rename; сериализация локом
  (порт `Locks`, D-013), бэкап прежнего файла (лимит 3), занятый файл —
  честный отказ без убийства процессов (§5.4.5); обрыв записи не
  оставляет полуправого файла.
- Порты: `Fs` (read_bytes/write_bytes/mkdir/rename), новый `Locks`.
- Тесты (94 всего): платформа, URL, sha256, приёмка установщика
  §5.4/§9 — хеш, отказы, прерывание, конкурентный запуск, бэкап.

### Изменено
- `tools/validate_manifest.py` — тонкий CLI над доменной валидацией.
- Ядро: установщик передаёт `max_bytes=MAX_ASSET_BYTES` (256 МБ) при
  загрузке ассета — дефолт порта Http (512 КБ) был мал для архивов
  компонентов (+1 тест, 99 всего).

## [0.1.0] — 2026-12-09

Скелет ядра (PLAN.md, фазы 0.1 + 0).

### Добавлено
- PLAN.md v2: учтено ревью issue #1 (трёхслойное ядро, src-layout,
  JSON-манифест, модель поставки, исправленная §4, фазы с оценками и
  критерием завершения).
- src-layout `src/bypass_manager/`: `core/domain` (чистые функции),
  `core/services` (порты I/O), `platforms/base.py` (протоколы адаптеров:
  Services, DpiBypass, Tun, SystemProxy, Elevation, Shell, NetworkWatch,
  Processes, Installer).
- `core/domain/links`: разбор ссылок vless/vmess/trojan/ss, base64-
  подписок и JSON-конфигов Xray; классификация вставки импорта — порт
  `vpn_import.py` + парсинга `xray.py` из bypass-tray (отличие D-005:
  домен не логирует).
- `manifest/components.json`: версии и sha256 компонентов (xray 26.3.27,
  sing-box 1.14.1, tun2socks v2.7.0, wintun 0.14.1, tgws 1.10.4); хеши
  сверены с GitHub 09.12.2026 (D-008); TODO остались только у zapret и
  refilter (не закреплена версия).
- `tools/validate_manifest.py` — валидатор манифеста (структура, формат
  sha256, чек-лист §5.2.1).
- `tools/stats.py` — счётчик модулей/строк/тестов обоих проектов
  (источник правды для чисел PLAN.md §2).
- Тесты (55, офлайн): парсинг ссылок и импорт вставки (порт наборов
  bypass-tray), валидатор манифеста, AST-правила импортов слоёв,
  контрактные тесты портов и протоколов с фейками.
- CI: pytest + ruff + валидатор манифеста на ubuntu и windows,
  матрица Python 3.10–3.13.
- docs: CONTRACT.md (черновик сводки действий обоих API), decisions.md
  (D-001…D-012), inventory/side-effects.md (инвентаризация побочных
  эффектов, фаза 0.1).

[0.1.0]: https://github.com/Blazeeers/bypass-manager/releases/tag/v0.1.0