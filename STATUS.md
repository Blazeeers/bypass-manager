# STATUS.md — реестр проделанной работы

Назначение: отслеживать готовые функции и фазы PLAN.md. Обновлять после
каждого прохода: дописать строку в реестр, отметить фазу, refresh-нуть
«Не сделано». Правила — в конце файла.

Дата начала: 09.12.2026. Все проходы пока — этого же дня.

## Проходы (хронологически)

1. **PLAN.md v2** — ревью issue #1 учтено: трёхслойное ядро, src-layout,
   JSON-манифест, модель поставки, исправленная §4, фазы с оценками.
2. **Фазы 0.1 + 0** — скелет ядра: порты, протоколы, `core/domain/links`
   (порт с эталонной поведенческой сверкой), манифест с проверенными
   sha256, валидатор, CI, документация.
3. **Аудит + фаза 1** — найден и закрыт дырявый валидатор (pinned);
   исправлены числа CONTRACT.md; написан загрузчик компонентов
   (`core/services/manifest`) с приёмкой §5.4/§9.
4. **Монорепо** — приложение вендорены (`apps/`), манифест закреплён
   полностью (0 TODO), общее тестирование (ядро + omarchy + tray),
   CI-задачи приложений.
5. **Устойчивость CI** — ETXTBSY-скип для omarchy на раннерах, timeout
   и `-v` для tray; lessons Windows (cp1252, os.replace) зафиксированы.
6. **Ревью-проход и шаг A интеграции tray** — харденинг имён файлов
   манифеста, фикс max_bytes, `manager.py` + перевод `xray._download_core`
   на манифест (дыра «latest без хеша» через ensure_core закрыта;
   components_auto — шаг B).
7. **Шаг B интеграции tray** — все остальные пути загрузок на манифест
   (install_zapret/install_tgws/update_zapret/часовая автоустановка/
   blocked.update); форма `file` в ядре; сплит zapret/zapret2; пройдены
   5 независимых циклов «тесты — ревью — кодер» по новой структуре
   разработки (D-018).
8. **Шаг C1: установщики omarchy на манифест** — хелпер
   bin/manifest-read.py; install.sh и tgwsproxy/install.sh читают версии
   и хеши xray/sing-box/tgws из манифеста (фолбэки сохранены + тест
   дрейфа); C2 (полная бутстрап-цепочка §5.3) — после упаковки ядра
   (D-019). Опять 5 циклов: найдены откат --arch на uname (rc 2),
   404-имя ассета при env-переопределении SB_VER, опечатка ожидаемого
   значения в тесте.
9. **Фаза 2, подшаг 2A: secrets + сравнение версий** — листовые модули
   в ядро (копирование + юнион-тесты; приложения не тронуты, переключение
   — фаза 5): `core/domain/secrets.py` (база omarchy — суперсет; 29 tray-
   тестов прошли без изменений) и `core/domain/versions.py`
   (`version_key` + `version_gt`). Юнион 54 теста, конфликтов поведения
   не найдено (D-020).
10. **Фаза 2, подшаг 2B: blocked-валидация** — чистый protobuf-разбор
    GeoSiteList из tray `blocked.py` в `core/domain/blocked.py`
    (+ `is_valid` с явными порогами); 19 тестов (синтетика + сценарии
    smoke); сверка с РЕАЛЬНЫМ geosite-refilter.dat (81395 доменов):
    идентичный результат обоих парсеров (D-021).
11. **Аудит 2A/2B по вопросу владельца о скорости циклов** — циклы
    2A/2B были сжатыми (для побайточных копий существенные проверки =
    юнион-тесты + реальные данные + базовый дифф сьютa), проведён
    полный независимый прогон: механические диффы трёх копий против
    оригиналов (расхождения — только переименования/докстринги/
    предкомпилированный regex; логика идентична), secrets.py дочитан
    целиком (372 строки), все числа тестов в доках сверены пересчётом
    (29/10/15/19/176), батареи обоих приложений и эквивалентность
    links — зелёные. Найдено и исправлено: неточность имён тест-файлов
    в докстринге secrets.py.
12. **Фаза 2, подшаг 2C: пресеты и шаблоны профилей** — обнаружено
    расхождение семантик apply/active (tray: новый словарь + matching;
    omarchy: мутация + scenario_snapshot) → слияние отложено в фазу 4
    по golden-тестам (D-022). В ядро: `presets.py` (копия omarchy +
    параметр `defaults`; юнион 10+3 теста) и `profile_templates.py`
    (побайтовая копия tray, 10 шаблонов; 6 тестов). Найден и исправлен
    собственный тест с неверным ожиданием (defaults vs «max»).
13. **Завершение фазы 2 (разведка 2D/2E)** — метод «копирование +
    переименование» неприменим к transfer (зависимости config/routes/
    networks/paths/store отсутствуют в ядре; семантики разошлись) и
    links-остатку (кэш-сервис, привязанный к config/activity — нужен
    дизайн портов). Отложения задокументированы (D-023): transfer и
    слияние пресетов → фаза 4, кэш подписки → фаза 4/5. Фаза 2 закрыта
    в чистом объёме: 5 перенесённых модулей, 73 теста.
14. **Дополнительный аудит (по запросу владельца), 5 циклов** —
    ① батарея: ядро 195, ruff чисто, валидатор 0 TODO, эквивалентность
    links — 0 расхождений, tray 62 (diff 0), omarchy 1527;
    ② ревью 2C: дифф presets против оригинала omarchy — 44 строки, все
    докстринг/происхождение + 3 сигнатуры defaults (логика не тронута);
    templates — 6 строк докстринга; DEFAULTS теста сверены с
    config.DEFAULT_SETTINGS omarchy программно — совпадают;
    ③ кросс-доки: все числа тестов пересчитаны (29/10/15/19/13/6 —
    совпадают с реестром); все SHA реестра существуют в git (кроме
    `def3d8b`/`073db4f` — это коммиты ИСХОДНЫХ репозиториев, провенанс
    вендоров, ожидаемо); git чист, HEAD=origin;
    ④ верификация отложений D-022/D-023: зависимости transfer
    (tray: config/networks/routes; omarchy: config/paths/secrets/
    store.backup_file) и связка vpn_subscription (config.
    config_dir/atomic_write + activity.log) подтверждены grep'ом;
    семантики apply подтверждены кодом (tray: `merged = dict(cfg)` —
    новый словарь; omarchy: `settings.update` + `scenario_snapshot`);
    ⑤ финальная батарея — зелёная. Находок, требующих кода, нет;
    STATUS консолидирован (устаревшие CI-строки, фаза 2 в «Не сделано»
    с причинами отложений, диапазон D-001…D-023).

15. **Фаза 3, подшаг 3A: xrayconfig** — честное извлечение
    трансформации `build_xray` из монолита (4 задокументированных
    отличия: константы-параметры, warnings-список, теги-строки,
    границы профиля — в приложении); новая golden-механика: захват
    через importlib+стабы с самосверкой, 6 сценариев в
    tests/goldens/, живое сравнение как защита от дрейфа; 10 тестов
    (ядро 205). Самосвертка поймала моё расхождение при написании
    (индексация тегов-строк, 7 мест). Сокс-часть links — 3A.2
    (расхождение семантики ошибок, D-024).
16. **Фаза 3, подшаг 3A.2: links — надмножество из монолита** —
    `parse_socks` (эквивалентность `_parse_socks` монолита структурная,
    4 ссылки побайтово), схемы socks/socks5/shadowsocks,
    `SHARE_LINK_UNSUPPORTED`, `parse_share_links` с RuntimeError-
    семантикой и отсортированным списком схем; расхождения монолита
    задокументированы (D-025), эквивалентность с tray перепроверена
    (текст ошибки о неподдерживаемых — тип-эквивалентен, скрипт
    обновлён). 19 тестов (ядро 224); сьюты приложений на базе.
17. **Фаза 3, подшаг 3B: генерация `build_config`** —
    `core/domain/xraygeneration.py` (779 строк): механическое извлечение
    через ast (одноразовый скрипт) + текстовая сверка 30 блоков
    побайтово (2 формат-нормы 90→88) + живое сравнение core и tray
    `build_config` на корпусе 16 кейсов — выход (конфиг + предупреждения)
    совпадает; 4 шва задокументированы (D-026), включая graceful-тест
    шва `servers=None`. 19 тестов (ядро 243); tray-сьют diff 0.
18. **Фаза 3, подшаг 3C: суперсет-аудит §9 + замороженные goldens** —
    аудит всего списка суперсета §9 по коду (таблица — D-027): все
    пункты Xray-стороны покрыты 3A/3B; DNS-inbound tray-TUN (:53→dns
    + DoH-секция) — в 3B; двойной резолвер sing-box — linux-TUN по §16
    не объединяется (адаптер/фаза 5). Замороженные goldens генерации:
    `tools/capture_goldens_xraygeneration.py` (самосвертка tray/ядро) →
    `tests/goldens/xraygeneration_corpus.json` (16 кейсов); единый
    источник входов `tests/xraygen_corpus.py` (тест+захват не разъедутся).
    Тестов 35 (16 замороженных + 16 живых + 2 структурных + шов); ядро
    259; apps не менялись, tray diff 0. Фикс цикла 1: all_mode-кейс
    после рефакторинга вызывался с пустыми overrides.
19. **Фаза 3, подшаг 3D: CI `xray -test` на обеих ОС** —
    `tools/ci_xray_goldens.py` (install: xray из манифеста механизмами
    ядра, sha256 до распаковки; test: 22 golden — 6 трансформация + 16
    генерация, правка log.error, `XRAY_LOCATION_ASSET` — паттерн tray) +
    CI-задача `xray-test` (ubuntu+windows, timeout 20). Живое подтверждение
    ценой находок цикла 1: первый прогон 0/22 — фикстуры были
    нереалистичны (vless без `encryption: "none"`, балансировщик без
    `tag`, ссылка с `security=tcp`); после фиксов golden перезахвачены
    (самосвертка сохранила эквивалентность tray/ядро) — **22/22 на
    Linux**; windows-подтверждение — CI-прогон bd186fe (48357103228):
    ubuntu 22/22, windows 22/22 после cp1252-фикса тула (D-028).
20. **Фаза 3, подшаг 3E: переключение приложений на ядро** — метод:
    обёртка-делегат (сигнатура приложения и прикладные края — швы,
    тело — ядро). tray: `build_config` → `xraygeneration` (шов
    `servers=None → cached_servers()`), links-парсеры и
    `links_from_text` → `core/domain/links` (диспетчер и сообщение —
    политика приложения; шов `_warn_once` vless-flow воспроизведён;
    эквивалентность корпусом: 33 ссылки + 10 текстов, 0 расхождений),
    `blocked._parse` → `parse_bytes` (сверка 8/8). omarchy:
    `build_xray` → `xrayconfig.transform_subscription_config`
    (края: граница профиля, `nodes()`→теги, `warn`, `XRAY_LOG`;
    константы явно). Удалён мёртвый код (−1412 строк) после сверки
    ссылок по src+tests+docs+smoke. CI apps-omarchy ставит ядро.
    E5 (share-парсеры omavpn) — отложение: ядро не покрывает
    транспорты монолита (httpupgrade/xhttp/http), слияние — фаза 4
    (D-029). Пройдены 5 независимых циклов (полный прогон + пробы +
    дифф-ревью): находки — только дефекты проб, код не менялся.
21. **Ревью 3E (по запросу владельца, 5 новых независимых циклов)** —
    метод каждого цикла новый: ① подлинность — старая реализация из
    worktree bd186fe vs новая на корпусах (build_config 17 кейсов +
    позиционная форма; links 31 ссылка + 10 текстов + шов; blocked
    синтетика + РЕАЛЬНЫЙ dat 81395 доменов; omavpn 8 сценариев +
    контроль golden) — **0 расхождений**; ② статический аудит —
    pyflakes по изменённым файлам + скан всех удалённых имён по
    монорепо; ③ мутационное тестирование — 5 мутаций обёрток: 4
    ловятся сьютом, 1 (шов `servers=None`) — НЕ ловится; ④ интеграция
    — call-сайты + деградация без ядра (модули грузятся, вызовы —
    ImportError); ⑤ числа и документы — пересчёт всех чисел записей.
    Находки и фиксы: (a) `import fnmatch` в omavpn стал мёртвым после
    удаления кластера `_selector_matches` — удалён (омarchy 1527);
    (b) пробел покрытия шва `servers=None` — 2 теста
    `ServersSeamTests` в tray `test_routing.py`, мутация M1 теперь
    ловится (проверено повторным наложением); (c) числа «38 ссылок»
    (верно 33 — пересчёт по транскрипту) и «−665 строк» tray (верно
    −1193 по numstat) исправлены в 5 местах; хеш-число коммита
    52ab60a в его сообщении не переписывается (история не меняется).
    Итог: ядро 259, tray 1388 (дифф пуст), omarchy 1527.
22. **Фаза 4, подшаг 4A: механизм миграции данных в ядро (§11)** —
    `core/domain/migrate.py` (атомы omarchy + `normalise_auto_update_components`
    tray + `migrate_auto_update` — таблица решений §12.1) и
    `core/services/migrate.py` (механизм на примитивах порта Fs:
    `load_json`/`backup_file`/`migrate_json_file` — чтение → трансформация
    → бэкап перед записью → запись только при изменении → отчёт; битый
    файл — копия с дедупликацией + заметка; идемпотентность). Расположения
    (%APPDATA%/XDG) — дело вызывающего (порт Paths), тест
    `test_location_independent`. Внедрение в приложения (omarchy
    `migrate_legacy`, tray `load_config`) — отложено до фазы 5 (внедрение
    по одному модулю; риск сьютов без golden-сверки не оправдан, D-030).
    95 тестов (82 домен с живым сравнением оригиналов + 13 механизм по
    чек-листу §11); ядро 354. Пройдены 5 циклов: находки цикла 1 —
    мёртвый параметр `notes` (удалён), потерянный комментарий (возвращён),
    неточный докстринг (уточнён); мутации 5/5 ловятся (D-030).
23. **Фаза 4, подшаг 4B: routes — слияние маршрутной логики в ядро** —
    метод: tray-база побайтово + атомы omarchy отдельными именами;
    жёсткое унифицирование не делается — стороны расходятся ПОСТРОЕНИЕМ
    (нормализация домена, валидация, хранилища, словари режимов, форма
    Discord — расхождения документированы, D-031). `core/domain/routes.py`
    (348: tray-база `clean_domain`/`normalize_user_domain`/`is_valid_domain`/
    `normalise_routes`/`routes_payload`/`user_routes`/`decide`/`decide_route`/
    `_is_stream_domain`/`SERVICE_DOMAINS`/`DEFAULT_DOMAINS` + атомы omarchy
    `omarchy_norm_domain`/`omarchy_valid_domain`/`parse_route_overrides`/
    `DOMAIN_RE`/`ROUTE_PATHS`) + `core/domain/config.py` (66: режимы и
    Discord tray + атомы omarchy). Хирургия `xraygeneration` (+22/−154):
    копии → импорты, шов 3B №3 закрыт, мёртвый `import urllib.parse`
    удалён. Golden с обеих сторон (паттерн 3C): корпус 145 кейсов
    (96 tray + 49 omarchy) с самосверткой + живое сравнение; 153 теста.
    Ядро 507. Пройдены 5 циклов: находки — парафразированный докстринг
    omarchy-атома (восстановлен дословно), 3 непокрытые ветви корпуса
    (добавлены), бессмысленный кейс конфликта (литерал словаря сворачивался
    — заменён), мёртвый импорт (ruff); 6 мутаций + 148 проб — пробелов нет
    (D-031).
24. **Фаза 4, подшаг 4C: health — чистое ядро вердиктов** — tray-база
    побайтово (`verdict` агрегация с «пустой отчёт → warn», `health_item`/
    `why`, `custom_item_state`, `proxied_groups`, нормализация
    `health_items` — `default_health_items`+`health_*`+`valid_*_target`+
    `normalise_expect`+`normalise_health_items`+константы `HEALTH_*`) +
    атом omarchy `liveness_changed`/`LIVENESS_CHANGED_KEYS` (копия omavpn
    `changed` — сравнение по ключам без времени). Per-service вердикт-
    машины и пробы (HTTP/TCP/YouTube/TLS/`tun.status()`) — фаза 5
    (переплетены с I/O; `_check_zapret` не взят — зовёт `_tun_active` →
    `tun.status()`). Расхождения сторон документированы (D-032: tray —
    дашборд сервисов, omarchy — состояние VPN/zapret). Golden обеих
    сторон: корпус 123 кейса (самосвертка) + живое сравнение; 125 тестов.
    Ядро 632. Проверки: 6 мутаций — все ловятся, пробелов нет.
25. **Фаза 4, подшаг 4D: guard/эскалация + panic — чистая политика** —
    `core/domain/guard.py` (политика эскалации: `VPN_MAX_SERVERS`/
    `VPN_BACKOFFS` 15/30/60/`vpn_backoff`/`overdue` с швом Clock `now`/
    `server_ids`/`broken_services`/`escalation_snapshot` от состояния-
    параметров вместо глобалов tray) + `core/domain/panic.py` (правило
    владения системным прокси: `has_port`/`split_proxy_endpoint`/
    `proxy_server_is_ours`/`proxy_pac_is_ours` + константы). I/O-механизмы
    (heal-перезапуски, `_escalate_override`, `_sync_network`,
    restore_system_proxy/реестр/netsh, omarchy disable_all/systemctl,
    глобалы эскалации, оркестрация panic с дедлайном) — фаза 5.
    kill по точному пути — контракт порта Process (`kill_exact_path`,
    фаза 0), суперсет «по имени». Расхождение сторон документировано
    (D-033: tray panic — прокси/VPN реестр+netsh; omarchy — disable_all
    systemctl). Golden: корпус 76 кейсов (самосвертка; глобалы tray
    устанавливались, `overdue` — с mock времени) + живое сравнение;
    85 тестов. Ядро 717. Проверки: 6 мутаций — все ловятся.
26. **Фаза 4, подшаг 4E: updates — чистое ядро версий/релиза/URL** —
    `core/domain/updates.py`: tray-база (`version_tuple`/`is_newer` —
    версии приложения, ОТДЕЛЬНЫЙ алгоритм от `versions.version_key`;
    `release_from`; `safe_url` — только https + домены GitHub;
    `parse_release` — архив по точному имени, пререлизы/черновики —
    пропуск) + атомы omarchy (`strip_v`/`package_key`/`package_compare`/
    `is_outdated` — пакетное сравнение pacman/AUR; непакетный путь —
    `versions.version_key`, побайтово идентичен omarchy `_version_key`,
    не дублируется). Шов «partial + явная установка по дефолту»: partial —
    I/O-оркестрация (фаза 5), явная установка — прикладная (миграция
    auto_update — 4A). I/O-механизмы и сценарии («частичный сбой GitHub»/
    «отказ UAC»/«прерванная публикация» на фейковых Http/Process/Elevation)
    — фаза 5. Golden: корпус 88 кейсов (самосвертка) + живое сравнение;
    96 тестов (tuple-функции нормализуют кортеж→список для JSON). Ядро
    813. Проверки: 6 мутаций — все ловятся (D-034).
27. **Фаза 4, подшаг 4F: transfer — чистое ядро переноса** — отложение
    D-022/D-023 закрыто в чистом объёме (зависимости config/routes/secrets
    теперь в ядре). `core/domain/transfer.py`: tray-база (`settings_from`
    с швом `known_keys` — ядро не знает схему настроек приложения;
    `routes_payload` через ядерные routes 4B; `routes_for_export`;
    `coerce_setting` — списки СТРОК; `mode_setting` через ядерный config) +
    атомы omarchy (`decode` с лимитом MAX_BYTES; `count_links`; `coerce` —
    списки СЛОВАРЕЙ; `profile_map`; `routing_signature`;
    `enabled_routing_conflicts`; `fail`). Расхождения сторон документированы
    (D-035: разные модели переноса). Отложено (зависимости vpn/profiles):
    `coerce_subscription`/`canonical_subscription`/`coerce_profiles`,
    оркестрация export/import, состояние подписки, сети — фаза 5. Golden:
    корпус 78 кейсов (самосвертка; known_keys в golden; bytes/huge/object()
    — юнит-тесты, вне golden — не JSON) + живое сравнение; 86 тестов.
    Ядро 899. Проверки: 6 мутаций — все ловятся.
28. **Фаза 4, подшаг 4G: пресеты — tray-каталог + matching-семантика** —
    отложение D-022 закрыто: контракты apply/active сторон НЕсовместимы
    (tray: новый словарь + matching-active; omarchy: мутация + snapshot +
    PresetError) — ядро несёт обе семантики: omarchy канонические
    `apply`/`active` (2A) + tray-секция `TRAY_PRESETS` (каталог 4
    сценариев) и `tray_get`/`tray_title`/`tray_apply`/`tray_matches`/
    `tray_active` (шов `defaults`: tray берёт отсутствующие ключи из
    `DEFAULTS` приложения — ядро принимает дефолты параметром;
    `routing_mode` — через ядерный `config.normalise_routing_mode` 4B).
    Сценарии новичков + слияние контрактов — отложение (фаза 5+).
    Golden: корпус 53 кейса (самосвертка; subset-дефолты tray/omarchy в
    golden) + живое сравнение; 60 тестов. Ядро 957. Проверки: 6 мутаций
    — все ловятся (пробел strip-кейса закрыт), пробелов нет (D-036).
29. **Фаза 4, подшаг 4H: wizard — чистый FSM мастера** — канонический
    omarchy-FSM (PLAN §3 «FSM-мастер») в `core/domain/wizard.py`:
    `STEPS`/`SKIPPABLE` (8 шагов онбординга, общий словарь сторон)/
    `blank`/`normalise`/`report`/`status`/`next`/`back`/`skip`/`finish`/
    `later`/`reset`/`configured`/`needs_run` + шов Clock `now` (`_advance`/
    `finish` в оригинале зовут `time.time()`; ядро принимает `now`
    параметром) + tray-хелпер `tray_is_done`. Расхождение сторон
    документировано (D-037: tray — класс `Wizard` с ДРУГОЙ моделью
    состояния schema/results/notes + прикладной needs_run); tray-переходы
    и унификация API — фаза 5+. Golden: корпус 58 кейсов (самосвертка;
    vendored-FSM с мок-временем, core с швом now; ошибки по типу+тексту
    WizardError) + живое сравнение; 71 тест. Ядро 1030. Проверки: 6
    мутаций FSM — все ловятся, пробелов нет.
30. **Фаза 4, подшаг 4I: E5 — аддитивные транспорты омальшн в ядро** —
    отложение D-029 закрыто по решению владельца: ядро (tray) wins при
    конфликте (D-025) + аддитивно транспорты омальшн (httpupgrade/xhttp/
    http/tcp-header + h2→http). Метод — аддитивный хелпер
    `links/parsing._add_monolith_transport` (вызов после существующей
    транспорт-цепочки vless/vmess/trojan; существующие ветки не тронуты —
    tray-эквивалентность фазы 0 сохранена, страховка — существующие goldens
    links, 80 тестов прошли нетронутыми). Известный минорный шов
    (vmess+tcp-header headertype — не в корпусе) задокументирован в D-038.
    Тесты: живое сравнение транспорт-настроек ядра с омальшн
    `_stream_settings` (параметры как у омальшн-парсеров) + замороженные
    утверждения + аддитивность; 24 теста. Ядро 1054. Проверки: 5 мутаций
    хелпера — все ловятся. **ФАЗА 4 ЗАКРЫТА (чистый объём, 4A–4I).**
31. **Фаза 4, подшаг 4J: wizard — tray-переходы (хвост D-037)** — закрыт по
    решению владельца (10.12.2026): tray-переходы чистая логика (модель
    состояния + `failed:<step>` + schema 1→2), не I/O. `core/domain/
    wizard.py`: tray-секция — функциональные `tray_*`-аналоги вендоренного
    класса `Wizard` (нормализация schema 1→2, `failed:<step>`, переходы
    advance/next/back/fail/clear_failure/skip/set_result/note/reset/
    to_state; шов Clock `now`; ошибки — ValueError с теми же сообщениями —
    golden сверяет имя типа). Прикладной `needs_run` (I/O) остаётся в tray.
    Golden: tray-секция корпуса (`TRAY_NORMALISE_CASES` 12 +
    `TRAY_WIZARD_CASES` 37 переходов; прогон вендоренного класса с
    мок-временем против ядра с швом `now`, самосвертка) → 107 кейсов
    (omarchy 52 + tray 55); 130 тестов. Ядро 1113. Проверки (5 циклов):
    побайтовый дифф, дифференциальный фазз (3000 trial — расхождений нет),
    6 мутаций (все ловятся), edge-дифф (19 кейсов — расхождений нет);
    golden детерминирован. **Хвосты фазы 4: 4J готов, 4K (сценарии
    новичков) — следующий шаг.**
32. **Фаза 4, подшаг 4K: presets — сценарии новичков (хвост D-036)** —
    закрыт по решению владельца (10.12.2026): сценарии чистая логика
    (каталог + нормализация значений), I/O на вызывающем.
    `core/domain/presets.py`: каталог `TRAY_SCENARIOS` (just/games/
    streams/max — копия tray `SCENARIOS` побайтово) + `tray_get_scenario`/
    `tray_apply_scenario`/`tray_scenario_state` + `TRAY_ZAPRET_MISSING_WARNING`;
    шов `defaults` — как у `tray_matches`, `zapret_dir` читается из cfg.
    Нормализаторы сценариев — `core/domain/config.py` (telegram/
    youtube_ws/game_filter_mode/game_filter + константы; `routing_mode`
    уже был — 4B). Golden: tray-секция корпуса (get 10 + apply 12 +
    state 8) → 83 кейса golden (tray 73 + omarchy 10); 98 тестов пресетов.
    Ядро 1151. Проверки (5 циклов): исчерпывающий дифф нормализаторов
    (60 значений) + каталог побайтово + 170 комбинаций; фазз 4000 trial
    (get+apply+state — расхождений нет); 6 мутаций (нормализация
    game_filter, snapshot, zapret-предупреждение, manual, strip, пробелы
    фильтра) — все ловятся; edge-дифф (границы game_filter, zapret_dir
    не-строка, cfg не-словарь, scenario_id — расхождений нет); golden
    детерминирован. **Хвосты фазы 4 закрыты: 4J (wizard-переходы) + 4K
    (сценарии).**
33. **Фаза 5 НАЧАТА — подшаг 5A: platforms/common.py, реализации портов**
    (решение владельца 10.12.2026: «добивать фазу 5 полностью»; план
    подшагов 5A–5H озвучен до кода). Место реализаций диктуют правила
    импортов CI (прямой I/O запрещён в core/* и platforms/base.py) —
    кроссплатформенные реализации портов в `platforms/common.py`
    (491 строка): SystemClock, LocalFs, AppPaths (XDG/песочница/APPDATA),
    LockFileLocks, UrllibHttp, SocketNet, SubprocessProcess,
    LoggingNotify, FileSecretsStore. База LocalFs/LockFileLocks/
    UrllibHttp — tray manager.py (шаг A): AST-дифф — идентичность +
    обобщение UA; дедупликация с manager.py — на шагах внедрения 5E/5F.
    Тесты (45): контракт isinstance + реальное POSIX-поведение (tmp,
    сокет, /proc, сигналы) + Windows-ветки мок-тестами. Ядро 1196+67.
    Проверки (5 циклов): AST-дифф; 9 мутаций — все ловятся; edge-ревью
    (ветка «(deleted)» exe, пустой root_env; исправлена автономность
    environ — HOME из параметра, не из процесса); ручной разбор ветвей;
    полная батарея (правила импортов 6 passed, ruff чисто, приложения не
    тронуты). Windows-реальная платформа — CI (прецедент issue #2).
34. **Фаза 5, подшаг 5B: platforms/linux — адаптеры из omarchy**
    (D-042, коммит 99c0600): 8 из 9 протоколов — SystemdServices (копия
    паттерна actions._systemctl: маркеры прав, enable --now, is-active),
    Zapret2DpiBypass (выбор юнита _zapret_unit + стратегия-JSON + честный
    install «shell-часть»), SingBoxTun (pid-файл bin/omavpn +
    идемпотентность), NoopSystemProxy (PLAN §7), PkexecElevation
    (pkexec/sudo -n; политика «pkexec не зовём из автоциклов» — на
    вызывающей стороне), GatewayPollingWatch (опрос шлюза, живучесть
    потока), LinuxProcesses (/proc, урок 4.0.12),
    ManifestComponentInstaller (is_safe_file_name до удаления).
    Shell/Quickshell — отложен до интеграции (маппинг на шину событий
    агента — дело архитектуры приложения, PLAN §8). 43 теста с фейковой
    платформой (швы runner/popen/terminate/environ/reload_fn/gateway_fn);
    ядро 1239+67. Проверки (5 циклов): сверка констант с actions.py
    (юниты/таймаут/маркеры/каталоги — точное совпадение); 10 мутаций —
    все ловятся (первый прогон выявил гонку теста watch — переписан
    детерминированно); edge-ревью (+4 теста); достаточность; полная
    батарея + 3 прогона без флейков. В decisions.md исправлен порядок:
    D-041 переставлен в конец (якорь правки совпал с концом D-039).
35. **Фаза 5, подшаг 5C: platforms/windows — адаптеры из tray**
    (D-043, коммит d897357): WindowsServices (sc.exe: query 4 состояния
    tray service_state, start/stop/restart + швы элевации), WinwsDpiBypass
    (служба «zapret», стратегия швами), Tun2SocksTun (state-файл pid,
    terminate-шов nt: taskkill /f /pid, POSIX: SIGTERM), RegistrySystemProxy
    (достоверное изъятие xray.set_system_proxy: бэкап чужих ОДИН РАЗ,
    «не наш — не трогаем», восстановление, refresh best-effort),
    UacElevation (runas >32, ретрай 3/0.8, batch-.bat + stale-уборка),
    WindowsProcesses (nt-ветка common + kill_pid). _decode OEM —
    AST-идентичен tray actions._decode; константы элевации сверены.
    **Перенос в common**: ОС-независимые адаптеры протоколов
    (GatewayPollingWatch, ManifestComponentInstaller) — из linux в common,
    реэкспорт сохраняет совместимость (урок ruff: re-export без __all__
    снят --fix как F401). 48 тестов (FakeWinreg — реестр на словаре;
    nt-ветки — подмена os.name через monkeypatch). Ядро 1287+67. Проверки (5
    циклов): AST-дифф + константы; 12 мутаций на пять модулей — все
    ловятся; edge-ревью (+6 тестов); достаточность (тавтология
    исправлена; языковой скан: два инцидента чужих слов — CJK-иероглиф
    и испанское слово — пойманы ревью, исправлены; литералы в записи не
    воспроизводятся, чтобы гейт не ложно срабатывал); ruff цель py310
    поймал многострочную f-строку до коммита (матрица CI 3.10-3.13).
    Shell/pystray — отложен до интеграции (обе стороны). Реальные
    windows-механизмы — CI (прецедент issue #2).
36. **Фаза 5, подшаг 5D.1: healthprobe — оркестрация проб поверх портов**
    (D-044, коммит e9dec03): `HealthProbeRunner` — I/O-слой проб поверх
    портов Net/Http/Clock (решения — домен 4C): ветки via
    direct/proxy/auto, expect (any/2xx/число/подстрока), tcp-пробы, швы
    `builtin_probes`/`via_proxy` (встроенные пробы tray health.py,
    1413 строк, переплетены с живыми — цель внедрения на rollout).
    Честность: не подключено — warn не «ok»; мусор от шва (без числового
    status) — честный отказ; не-числовой код порта — отказ; cfg
    не-словарь — как отсутствие health_items. 31 тест с фейковыми
    портами; ядро 1318+67. Проверки (5 циклов): ревью — три нечестные
    ветки исправлены до коммита; 8 мутаций — все ловятся; edge-ревью
    (+3 теста); достаточность; полная батарея + языковой скан чист.
37. **Фаза 5, подшаг 5D.2: guardheal — эскалация VPN-серверов**
    (D-045, коммит 2f63341): `GuardHealPolicy` — машина состояния
    эскалации (бэкоффы 15/30/60, лимит 5 серверов, оверрайд маршрутов
    для сломанных сервисов): решения — доменный guard 4D (импорт, не
    копия), состояние ЯВНОЕ (замена глобалов tray), I/O — швами
    (network_key_fn/switch_server_fn/tun_running_fn/escalate_fn/clock/
    on_event). Тексты действий — дословная копия tray (сверка в
    рантайме; grep-ложняк из-за конкатенации). 21 тест с фейковыми
    швами; ядро 1339+67. Проверки (5 циклов): рантайм-сверка текстов;
    8 мутаций — все ловятся; edge-ревью (+3 теста: не-словарь входы/
    швы; собственный тест переписан после обнаружения бэкофф-логики в
    утверждении); достаточность; полная батарея. Шаги heal остальных
    сервисов (tgws/tun/zapret/routes) — на внедрении с адаптерами 5B/5C.
38. **Фаза 5, подшаг 5D.3: panicrun — движок аварийного выключения**
    (D-046, коммит 6abdf7a): `PanicRunner.disable_all(steps)` — отчёт
    по шагам с изоляцией, честный skipped (нет обработчика/отказ прав/
    дедлайн), пробой в конце (omarchy _probe_step — проба не валит
    отчёт); **дедлайн 200 с** (PLAN §4/§9) — бюджет запуска шагов,
    зависший обработчик вытеснить нельзя (таймауты — дело швов).
    Лексика результата — tray ok/error/skipped (канон); omarchy
    done/failed → ok/error на внедрении; порядок шагов — дело
    вызывающего (стороны различаются). Тексты omarchy — дословно (7 из
    7 сверены). 18 тестов с фейковыми часами/пробой/прогрессом; ядро
    1357+67. Проверки (5 циклов): сверка текстов/решений с обеими
    сторонами; 8 мутаций — все ловятся; edge-ревью (+3 теста: пустой
    план, None id/title, не-булев ответ пробы); достаточность; полная
    батарея + языковой скан чист.
39. **Фаза 5, подшаг 5D.4: subcache + updatescheck — хвост оркестрации
    закрыт** (D-047, коммит 6d7218c): кэш узлов подписки (достоверная
    копия tray vpn_subscription: правило безопасности «ни ссылки, ни
    URL» проверяется прямо в файле кэша; best-effort) + проверка
    обновлений (Http+Fs порты; кэш omarchy 24 ч/PARTIAL_TTL 600 с;
    partial-флаг; kind package/app; «прерванная публикация» и «частичный
    сбой GitHub» — на фейковых портах). 33 теста; ядро 1390+67.
    Проверки (5 циклов): сверка констант/текстов с tray/omarchy; 10
    мутаций — все ловятся; edge-ревью (+5 тестов); достаточность;
    батарея + скан. Отложения задокументированы: установка обновлений
    (D-014 адаптеры), оркестрация transfer (композиция приложения),
    снимки сети (адаптеры). **Итог 5D**: все четыре хвоста фазы 4 в
    части I/O-оркестрации закрыты (healthprobe/guardheal/panicrun/
    subcache+updatescheck); дальше 5E — внедрение миграции.

## Фазы PLAN.md (§9)

| Фаза | Статус | Когда | Комментарий |
|---|---|---|---|
| 0.1 Инвентаризация и факты | ✅ готово | 09.12.2026 | side-effects.md, stats.py, §4 исправлена, JSON-манифест |
| 0 Скелет | ✅ готово | 09.12.2026 | см. реестр ниже; CI зелёный на обеих ОС |
| 1 Манифест и загрузчик | 🟡 в работе | 09.12.2026 | ядро + манифест (0 TODO) готовы; tray: шаги A и B готовы; omarchy: шаг C1 готов (установщики на манифест); **остался C2 — полная бутстрап-цепочка §5.3 после упаковки ядра** |
| 1+ Проверка сборок | ❌ не начата | — | возможна только после внедрения и первой сборки |
| 2 Листовые модули | ✅ готово (в чистом объёме) | 09.12.2026 | перенесены: secrets, версии, blocked, пресеты (механика), шаблоны — 5 модулей; transfer/links-остаток/слияние пресетов отложены: метод «копирование» неприменим, зависимости — фаза 4/5 (D-023) |
| 3 Конфиг Xray | ✅ готово | 09.12.2026 | 3A–3E готовы (трансформация D-024; links D-025; генерация D-026; суперсет-аудит D-027; CI xray -test D-028; переключение приложений D-029); E5 (share-парсеры omavpn) — отложение, слияние в фазе 4 |
| 4 Поведение | ✅ чистый объём готов (4A–4I); хвосты закрыты | 10.12.2026 | 4A–4I готовы (миграция §11 D-030; routes D-031; health D-032; guard/panic D-033; updates D-034; transfer D-035; пресеты D-036; wizard D-037; E5-транспорты D-038). Хвосты закрыты (решение владельца 10.12.2026): tray-Wizard-переходы — 4J (D-039); сценарии новичков — 4K (D-040). Отложено в фазу 5 (I/O-оркестрация через порты): health-пробы, guard-heal, panic-дедлайн, transfer/updates-оркестрация, слияние контрактов пресетов |
| 5 Адаптеры и внедрение | 🟡 в работе | 10.12.2026 | подшаги 5A–5H (план озвучен 10.12.2026, D-041); 5A готов (`platforms/common.py` — реализации портов, 45 тестов); 5B готов (`platforms/linux` — 8 из 9 протоколов, 43 теста, D-042); 5C готов (`platforms/windows` — 6 адаптеров + перенос ОС-независимых в common, 48 тестов, D-043; Shell — до интеграции); 5D.1 готов (healthprobe — оркестрация проб поверх портов, 31 тест, D-044); 5D.2 готов (guardheal — эскалация VPN, 21 тест, D-045); 5D.3 готов (panicrun — движок аварийного выключения с дедлайном 200 с, 18 тестов, D-046); 5D.4 готов (subcache + updatescheck — кэш подписки + проверка обновлений, 33 теста, ядро 1390+67, D-047) — **хвосты фазы 4 в части I/O-оркестрации закрыты**; 5E готов (внедрение миграции 4A.2 — нейтральное делегирование в оба приложения, эквивалентность отчётов 8×2 сценариев, сьюты зелёные, D-048); дальше 5F (переключение 4J/4K) |
| 6 UI-контракт и релизы | ❌ не начата | — | CONTRACT финал, docs/support, подпись |

## Реестр готовых функций

### Ядро — домен (`src/bypass_manager/core/domain/`)

| Функция | Где | Коммит | Тесты |
|---|---|---|---|
| Разбор ссылок vless/vmess/trojan/ss, base64-подписки, JSON-конфиги Xray | `links/parsing.py` | d16faff | test_links_parsing.py; эквивалентность эталону bypass-tray: 0 расхождений |
| Классификация вставки импорта (подписка/ссылки/JSON, лимиты 512 КБ/500) | `links/import_input.py` | d16faff | test_links_input.py (порт набора bypass-tray) |
| Валидация схемы манифеста (формы assets/платформенная/file, pinned, sha256, чек-лист §5.2.1) | `manifest.py::validate` | 7d70520, b68a1d6 | test_manifest.py |
| Определение платформы «os/arch» с честным отказом (§5.5.1) | `manifest.py::detect_platform` | 7e435b1 | test_manifest_domain.py |
| URL загрузки: GitHub-релиз по тегу (`release_tag` или v-нормализация), url_base (§5.5.2, D-015) | `manifest.py::asset_url` | 7e435b1, a34d77e | test_manifest_domain.py |
| Сверка sha256 (§5.5.3) | `manifest.py::verify_sha256` | 7e435b1 | test_manifest_domain.py |
| Маскирование секретов (фаза 2, 2A): ссылки/параметры/структуры + ссылки подписок в тексте — копия omarchy 4.1.2 (суперсет tray) | `secrets.py` | b9784db | test_secrets_tray.py (29, юнион) + test_secrets_omarchy.py (10) |
| Сравнение версий (фаза 2, 2A): `version_key` (алгоритм omarchy — суперсет) + `version_gt` | `versions.py` | b9784db | test_versions.py (15: юнион tray+omarchy кейсов) |
| Валидация geosite Re:filter (фаза 2, 2B): protobuf-разбор GeoSiteList + `is_valid` с явными порогами — копия tray без переписывания | `blocked.py` | 4a744c1 | test_blocked.py (19: синтетика + сценарии smoke); сверка с реальным dat-файлом — идентично |
| Сценарии настроек (фаза 2, 2C): копия omarchy `presets.py` + явный параметр `defaults` (Defaults приложения — на вызывающем); tray-каталог + matching-семантика добавлены в фазе 4 (4G, D-036): `TRAY_PRESETS` + `tray_get`/`tray_title`/`tray_apply`/`tray_matches`/`tray_active` (контракты сторон несовместимы — ядро несёт обе семантики; шов `defaults`) | `presets.py` | 95e882f, a8891c9 | test_presets_core.py (13) + test_presets_tray.py (60: goldens 53 кейса + живое сравнение + юниты D-036) |
| Шаблоны профилей (фаза 2, 2C): побайтовая копия tray `profile_templates.py` (10 шаблонов) | `profile_templates.py` | 95e882f | test_profile_templates_core.py (6; validate/create — приложение, фаза 4/5) |
| Трансформация конфига подписки (фаза 3, 3A): извлечение `build_xray` из монолита — inbounds/telegram-api/bot-api-до-Re:filter/выбор ноды с починкой балансировщика/blackhole fail-closed | `xrayconfig.py` | 8fa841a | test_xrayconfig.py (10: 6 golden + живое сравнение + 3 юнита) |
| Генерация конфига Xray (фаза 3, 3B): `build_config` + замыкание зависимостей из tray (хелперы, константы доменов/DoH, `BuiltConfig`, копии routes/config до слияния фазы 4); 4 шва (D-026) | `xraygeneration.py` | 00075a5 | test_xraygeneration.py (19: корпус 16 живого сравнения + 2 структурных + шов `servers=None`) |
| Замороженные goldens генерации + суперсет-аудит §9 (фаза 3, 3C): захват tray-вывода с самосверткой; единый источник входов теста и захвата; аудит-таблица D-027 | `tools/capture_goldens_xraygeneration.py`, `tests/goldens/xraygeneration_corpus.json`, `tests/xraygen_corpus.py` | 4412f2c | test_xraygeneration.py (35: +16 замороженных goldens) |
| CI `xray -test` на обеих ОС (фаза 3, 3D): install из манифеста механизмами ядра (sha256 до распаковки) + test по 22 golden; фикстуры приведены к реалистичным (encryption/tag/ссылка), golden перезахвачены | `tools/ci_xray_goldens.py`, `.github/workflows/ci.yml` (задача xray-test), `tools/capture_goldens_xrayconfig.py`, `tests/xraygen_corpus.py` | 94a1029 | локально 22/22 на Linux; CI-прогон — windows-подтверждение |
| Golden-механика (фаза 3, 3A): захват из вендоренного монолита через importlib+стабы с самосверкой; фиксированный HOME для детерминированного XRAY_LOG | `tools/capture_goldens_xrayconfig.py`, `tests/goldens/xrayconfig_transform.json` | 8fa841a | самосвертка захвата (6 сценариев монолит==ядро) |
| Links-надмножество (фаза 3, 3A.2): `parse_socks` (эквивалентность монолиту структурная), схемы socks/socks5/shadowsocks, `SHARE_LINK_UNSUPPORTED`, `parse_share_links` с RuntimeError-семантикой | `core/domain/links/parsing.py` | 66a63f6 | test_links_socks.py (19: юниты, конвейер, share_links, эквивалентность socks); эквивалентность с tray перепроверена |
| E5-транспорты омальшн в ядерных парсерах (фаза 4, 4I, D-038): аддитивный хелпер `_add_monolith_transport` (httpupgrade/xhttp/http/tcp-header + h2→http) после существующих цепочек vless/vmess/trojan; ядро wins при конфликте (D-025), tray-эквивалентность сохранена (существующие goldens нетронуты) | `core/domain/links/parsing.py` | 87e1a72 | test_links_monolith_transport.py (24: живое сравнение с омальшн `_stream_settings` + замороженные + аддитивность) |
| Миграция данных — доменные преобразования (фаза 4, 4A): атомы omarchy (`truthy`/`as_int`/`as_float`/`json_norm`/`norm_domain`/`count_entries`/`route_overrides` — отличия документированы, сверка побайтовая) + `normalise_auto_update_components` (копия tray) + `migrate_auto_update` (таблица решений §12.1: true→переключение с заметкой, false/мусор/нет ключа→False, `already_migrated`→выбор пользователя цел) | `migrate.py` | 501b6fc | test_migrate_domain.py (82: корпуса + живое сравнение с вендоренными оригиналами + таблица auto_update) |
| Маршрутная доменная логика (фаза 4, 4B, D-031): tray-база побайтово (`clean_domain`/`normalize_user_domain`/`is_valid_domain`/`normalise_routes`/`routes_payload`/`user_routes`/`decide`/`decide_route`/`_is_stream_domain`/`SERVICE_DOMAINS`/`DEFAULT_DOMAINS`) + атомы omarchy отдельными именами (`omarchy_norm_domain`/`omarchy_valid_domain`/`parse_route_overrides`/`DOMAIN_RE`/`ROUTE_PATHS`); расхождения сторон документированы, не унифицированы | `routes.py` | 0824f50 | test_routes_core.py (153: goldens 145 кейсов обеих сторон + живое сравнение + юниты D-031 + wiring) |
| Нормализация режимов (фаза 4, 4B, D-031): tray-копии `ROUTING_MODES`/`DISCORD_VIA_MODES`/`normalise_routing_mode`/`normalise_discord_via` + атомы omarchy `OMARCHY_ROUTING_MODES`/`omarchy_routing_mode`/`omarchy_discord_via_is_vpn` (словари режимов сторон разные — документировано) | `config.py` | 0824f50 | test_routes_core.py (goldens + юниты расхождений) |
| Чистое ядро health-вердиктов (фаза 4, 4C, D-032): tray-база побайтово (`verdict`/`health_item`/`why`/`custom_item_state`/`proxied_groups`/нормализация `health_items`) + атом omarchy `liveness_changed`; per-service вердикт-машины и пробы — фаза 5 (I/O-переплетение) | `health.py` | 0fe207d | test_health_core.py (125: goldens 123 кейса + живое сравнение + юниты D-032) |
| Чистая политика guard/эскалации (фаза 4, 4D, D-033): `VPN_MAX_SERVERS`/`VPN_BACKOFFS` 15/30/60/`vpn_backoff`/`overdue` (шов Clock `now`)/`server_ids`/`broken_services`/`escalation_snapshot` от состояния-параметров; I/O-механизмы (heal/`_escalate_override`/глобалы) — фаза 5 | `guard.py` | 9632f25 | test_guard_core.py (85: goldens 76 кейсов + живое сравнение + юниты D-033) |
| Чистое правило владения системным прокси panic (фаза 4, 4D, D-033): `has_port`/`split_proxy_endpoint`/`proxy_server_is_ours`/`proxy_pac_is_ours` + константы; kill по точному пути — контракт порта Process (`kill_exact_path`, суперсет «по имени») | `panic.py` | 9632f25 | test_guard_core.py (goldens + живое сравнение + юниты) |
| Чистое ядро updates (фаза 4, 4E, D-034): tray-база (`version_tuple`/`is_newer` — отдельный алгоритм от `versions.version_key`; `release_from`; `safe_url`; `parse_release`) + атомы omarchy (`strip_v`/`package_key`/`package_compare`/`is_outdated`; непакетный путь — `versions.version_key`); I/O и сценарии — фаза 5 | `updates.py` | 53951c0 | test_updates_core.py (96: goldens 88 кейсов + живое сравнение + юниты D-034) |
| Чистое ядро transfer (фаза 4, 4F, D-035): tray-база (`settings_from` шов `known_keys`; `routes_payload` через routes 4B; `routes_for_export`; `coerce_setting` списки-строки; `mode_setting`) + атомы omarchy (`decode`/`count_links`/`coerce` списки-словари/`profile_map`/`routing_signature`/`enabled_routing_conflicts`/`fail`); оркестрация и зависимые (vpn/profiles) — фаза 5 | `transfer.py` | 68755cb | test_transfer_core.py (86: goldens 78 кейсов + живое сравнение + юниты D-035) |
| Мастер настройки — чистый FSM (фаза 4, 4H, D-037): канонический omarchy-FSM (`STEPS`/`SKIPPABLE`/`blank`/`normalise`/`report`/`status`/`next`/`back`/`skip`/`finish`/`later`/`reset`/`configured`/`needs_run`; шов Clock `now`) + tray-хелпер `tray_is_done`; tray-переходы — закрыты в 4J (D-039) | `wizard.py` | 2b5c50f | test_wizard_core.py (71: goldens 58 кейсов + живое сравнение + юниты D-037) |
| Wizard — tray-переходы (фаза 4, 4J, D-039, хвост D-037): функциональные `tray_*`-аналоги вендоренного класса `Wizard` — нормализация schema 1→2, `failed:<step>`, переходы `advance`/`next`/`back`/`fail`/`clear_failure`/`skip`/`set_result`/`note`/`reset`/`to_state`, шов Clock `now`, ошибки — ValueError как в оригинале; прикладной `needs_run` (I/O) остаётся в tray | `core/domain/wizard.py` | ac5ce8d | test_wizard_core.py (130: goldens 107 кейсов + живое сравнение переходов + юниты; фазз 3000 trial, 6 мутаций, edge-дифф) |
| Пресеты — сценарии новичков (фаза 4, 4K, D-040, хвост D-036): каталог `TRAY_SCENARIOS` (just/games/streams/max — копия tray `SCENARIOS` побайтово) + `tray_get_scenario`/`tray_apply_scenario`/`tray_scenario_state` + `TRAY_ZAPRET_MISSING_WARNING`; нормализаторы сценариев в ядерный config (telegram/youtube_ws/game_filter_mode/game_filter); шов `defaults` — как у `tray_matches`; `zapret_dir` читается из cfg; прикладная оркестрация (файлы/перезапуск/TUN) остаётся в tray | `presets.py`, `config.py` | 29f3a8a | test_presets_tray.py (98: goldens 83 кейса — tray 73 + omarchy 10, сценарных 30 + живое сравнение + юниты; фазз 4000 trial, 6 мутаций, edge-дифф) |

### Ядро — сервисы (`src/bypass_manager/core/services/`)

| Функция | Где | Коммит | Тесты |
|---|---|---|---|
| Порты I/O: Clock, Fs, Http, Net, Process, Paths, SecretsStore, Notify | `ports.py` | b1fc58f | test_ports_contract.py (фейки) |
| Расширение Fs: read_bytes/write_bytes/mkdir/rename (атомарная замена, Windows-нюанс в докстринге) | `ports.py` | 7e435b1, 389fcdf | test_ports_contract.py |
| Порт Locks — сериализация обновлений (§5.4.2, D-013) | `ports.py` | 7e435b1 | test_ports_contract.py |
| Загрузчик манифеста через Fs-порт | `manifest/loader.py` | 7e435b1 | test_manifest_installer.py::TestLoader |
| Установщик компонента: загрузка → sha256 ДО публикации → staging → атомарный rename → бэкап (лимит 3) → отказ при занятом файле (§5.4, D-014); `max_bytes=256 МБ` для ассетов | `manifest/installer.py` | 7e435b1, 8997014 | test_manifest_installer.py: хеш/отказы/прерывание/конкурентный запуск/max_bytes |
| healthprobe — оркестрация health-проб поверх портов Net/Http/Clock (5D.1, хвост D-032): `HealthProbeRunner.run(cfg, items)` → `{"items", "verdict", "checked", "problems"}`; ветки via direct/proxy/auto + expect (any/2xx/число/подстрока) + tcp-пробы; швы `builtin_probes`/`via_proxy` (per-service вердикт-машины tray health.py — цель внедрения на rollout); решения — домен 4C (verdict/why/custom_item_state/нормализация); честность: не подключено — warn не «ok», мусор от шва — отказ | `core/services/healthprobe.py` | e9dec03 | test_healthprobe_service.py (31: фейковые порты; 8 мутаций ловятся) |
| guardheal — машина эскалации VPN-серверов (5D.2, хвост D-033): `GuardHealPolicy` (reset/snapshot/sync_network/heal_vpn) — решения доменный guard 4D (бэкоффы 15/30/60, лимит 5, broken_services, escalation_snapshot — импорт), состояние явное (замена глобалов tray), швы network_key_fn/switch_server_fn/tun_running_fn/escalate_fn/clock/on_event; тексты действий — копия tray (сверка в рантайме); TUN-guard, оверрайд маршрутов (сбой не закрепляет, повтор отсекается), exclude host+name | `core/services/guardheal.py` | 2f63341 | test_guardheal_service.py (21: фейковые швы; 8 мутаций ловятся) |
| panicrun — движок аварийного выключения (5D.3, хвост D-033; PLAN §4/§9 «дедлайн 200 с»): `PanicRunner.disable_all(steps)` → отчёт {"ok", "steps", "internet_direct", "internet_note", "deadline", "elapsed"}; дедлайн — бюджет запуска шагов (после исчерпания — честный skipped); изоляция шагов (tray disable_all + omarchy _run_guard/_needs_privileges/_probe_step — тексты дословно); лексика tray ok/error/skipped (omarchy done/failed → ok/error на внедрении); ok-итог: ни одного error + интернет не ответил ошибкой | `core/services/panicrun.py` | 6abdf7a | test_panicrun_service.py (18: фейковые часы/проба/прогресс; 8 мутаций ловятся) |
| subcache — кэш узлов подписки (5D.4): достоверная копия tray vpn_subscription со швами fs/clock/parse_link(домен 3A)/on_warn; **правило безопасности**: в кэше только имя/протокол/адрес/порт — ни ссылки, ни URL (проверяется в файле кэша); битые пропущены, ни одной — empty (подписка пуста); save_failed хранит прежние узлы; запись best-effort | `core/services/subcache.py` | 6d7218c | test_subcache_service.py (15; безопасность — прямо в файле) |
| updatescheck — проверка обновлений (5D.4, хвост D-034): решения домен (updates.py 4E), оркестрация — сервис: Http-шов (GitHub API URL — копия omarchy), Fs-кэш (период 24 ч, PARTIAL_TTL 600 с — omarchy), partial-флаг агрегата; kind=package (epoch/version/pkgrel) / kind=app (tray-кортежи + архив obhody-<version>.zip; «прерванная публикация» — честный outdated=None); сценарий «частичный сбой GitHub» на фейковом Http | `core/services/updatescheck.py` | 6d7218c | test_updatescheck_service.py (18; 10 мутаций на оба сервиса ловятся) |
| Механизм миграции данных на примитивах порта Fs (фаза 4, 4A, §11): `JsonLoad`/`load_json` (битый — копия `*.bak-<stamp>` с дедупликацией по содержимому + заметка; нечитаемый — честная ошибка; исключений наружу нет), `backup_file` (уникальное имя со счётчиком), `migrate_json_file` (чтение → transform → бэкап перед записью → запись только при изменении `json_norm` → отчёт; идемпотентен; ошибки transform не глотает) | `migrate.py` | 501b6fc | test_migrate_service.py (13: чек-лист §11 на фейковом Fs + независимость от расположения) |

### Платформы

| Функция | Где | Коммит | Тесты |
|---|---|---|---|
| Протоколы адаптеров: Services, DpiBypass, Tun, SystemProxy, Elevation, Shell (вместо Tray — D-006), NetworkWatch, Processes, Installer | `platforms/base.py` | b1fc58f | test_ports_contract.py; test_import_rules.py (только сигнатуры) |
| Кроссплатформенные реализации портов (5A): SystemClock/LocalFs (атомарная запись, бэкапы)/AppPaths (XDG+песочница+APPDATA)/LockFileLocks (O_EXCL, stale)/UrllibHttp (UA-параметр, max_bytes)/SocketNet (tcp_probe, gateway ip→route→route print)/SubprocessProcess (kill только по точному пути exe: /proc+«(deleted)»/PowerShell)/LoggingNotify/FileSecretsStore (0600, битый файл — ошибка); база — tray manager.py (AST-дифф) | `platforms/common.py` | b134afc | test_platforms_common.py (45: контракт isinstance + реальное POSIX + Windows-ветки мок-тестами; 9 мутаций ловятся) |
| Адаптеры Linux из omarchy (5B): SystemdServices (systemctl, маркеры прав, enable --now, is-active), Zapret2DpiBypass (выбор юнита, стратегия-JSON, честный install), SingBoxTun (pid-файл, идемпотентность), NoopSystemProxy (PLAN §7), PkexecElevation (pkexec/sudo -n), GatewayPollingWatch (опрос шлюза потоком), LinuxProcesses (/proc, урок 4.0.12), ManifestComponentInstaller (is_safe_file_name до удаления); швы runner/popen/terminate/environ/reload_fn/gateway_fn; Shell/Quickshell — до интеграции (шина событий агента, PLAN §8) | `platforms/linux/` | 99c0600 | test_platforms_linux.py (43: протоколы + конструкции команд + pid-файл с живым процессом + детерминизм watch + инсталлер; 10 мутаций ловятся) |
| Адаптеры Windows из tray (5C): WindowsServices (sc.exe query 4 состояния + start/stop/restart, швы элевации is_admin_fn/elevate_fn), WinwsDpiBypass (служба «zapret», стратегия швами reader/writer), Tun2SocksTun (state-файл pid, taskkill/SIGTERM, nt/POSIX alive), RegistrySystemProxy (HKCU, бэкап чужих ОДИН РАЗ, «не наш — не трогаем», восстановление), UacElevation (runas >32, ретрай 3/0.8, batch-.bat + stale-уборка 120 с), WindowsProcesses (nt-ветка common + kill_pid taskkill /f /pid); _decode OEM AST-идентичен tray; ОС-независимые адаптеры (GatewayPollingWatch/ManifestComponentInstaller) перенесены в common | `platforms/windows/` | d897357 | test_platforms_windows.py (48: FakeWinreg/runner/shell-шов; 12 мутаций ловятся; ruff py310 поймал многострочную f-строку) |
| Реализация Shell/pystray (жизненный цикл UI) | — | — | внедрение (Shell отложен на обеих сторонах: D-042/D-043) |

### Манифест (`manifest/components.json`)

| Функция | Коммит |
|---|---|
| Все ассеты xray (5 архитектур), sing-box (4), tun2socks, wintun, tgws 1.10.4 — sha256 сверены с GitHub; linux-хеши совпали с install.sh omarchy (D-008) | 7d70520 |
| zapret: windows 2.0.0, linux zapret2 v1.0.8 (manual; хеш бинарника сверен с upstream sha256sum.txt); refilter 25112026 (geosite.dat) — **чек-лист §5.2.1: 0 TODO** | a34d77e |
| tgws — точный тег 1.10.4, имена ассетов исправлены (D-007); linux-arm64 → build-from-source fallback | 7d70520 |

### Инструменты и CI

| Функция | Где | Коммит |
|---|---|---|
| Валидатор манифеста (CLI + правила; UTF-8 stdout — Windows cp1252) | `tools/validate_manifest.py` | 7d70520, 05e5c7e |
| Счётчик модулей/строк/тестов обоих проектов | `tools/stats.py` | 77dd4d4 |
| Захват golden routes с обеих сторон (фаза 4, 4B): tray routes + omavpn-атомы, самосвертка vendored==core, заметки omarchy — префикс файла отбрасывается | `tools/capture_goldens_routes.py`, `tests/routes_corpus.py`, `tests/goldens/routes_corpus.json` (145 кейсов) | 0824f50 |
| Захват golden health (фаза 4, 4C): tray health/config + omavpn_core.liveness, самосвертка vendored==core | `tools/capture_goldens_health.py`, `tests/health_corpus.py`, `tests/goldens/health_corpus.json` (123 кейса) | 0fe207d |
| Захват golden guard/panic (фаза 4, 4D): tray guard/panic, самосвертка; глобалы эскалации tray устанавливались на время захвата, `overdue` — с mock `time.time` | `tools/capture_goldens_guard.py`, `tests/guard_corpus.py`, `tests/goldens/guard_corpus.json` (76 кейсов) | 9632f25 |
| Захват golden updates (фаза 4, 4E): tray app_update/updates + omavpn_core.updater, самосвертка vendored==core | `tools/capture_goldens_updates.py`, `tests/updates_corpus.py`, `tests/goldens/updates_corpus.json` (88 кейсов) | 53951c0 |
| Захват golden transfer (фаза 4, 4F): tray transfer + omavpn_core.transfer, самосвертка; `known_keys` в golden; bytes/huge/object() — юнит-тесты (вне golden — не JSON) | `tools/capture_goldens_transfer.py`, `tests/transfer_corpus.py`, `tests/goldens/transfer_corpus.json` (78 кейсов) | 68755cb |
| Захват golden пресетов (фаза 4, 4G): tray presets + omavpn_core.presets, самосвертка; subset-дефолты tray (ключи values) и omarchy (PRESET_KEYS) в golden — тест самодостаточен | `tools/capture_goldens_presets.py`, `tests/presets_corpus.py`, `tests/goldens/presets_corpus.json` (53 кейса) | a8891c9 |
| Захват golden wizard (фаза 4, 4H): omavpn_core.wizard FSM (vendored с мок-временем, core с швом now) + tray is_done, самосвертка; ошибки по типу+тексту WizardError | `tools/capture_goldens_wizard.py`, `tests/wizard_corpus.py`, `tests/goldens/wizard_corpus.json` (58 кейсов) | 2b5c50f |
| CI ядра: pytest-матрица ubuntu+windows × Python 3.10–3.13, ruff, валидатор | `.github/workflows/ci.yml` | 5235d90 |
| CI приложений: apps-tray (windows, unittest -v, timeout 60), apps-omarchy (ubuntu, pytest, timeout 15) | `.github/workflows/ci.yml` | b8a250e, 6c4f94d |

### Монорепо и приложения (D-016)

| Функция | Где | Коммит |
|---|---|---|
| Вендор apps/bypass-tray v2.0.3.1 (def3d8b) — снапшот; исходный репозиторий заморожен | `apps/bypass-tray/` | 1cc4cd2 |
| Вендор apps/bypass-omarchy v4.1.2 (073db4f) — снапшот; исходный репозиторий заморожен | `apps/bypass-omarchy/` | 1cc4cd2 |
| Починен ETXTBSY-тест omarchy: среды без этого поведения ядра скипаются честно (Linux-поведение не изменено) | `apps/bypass-omarchy/tests/test_install_atomic_binaries.py` | 6c4f94d |
| Интеграция tray с ядром (шаг A, D-017): порты (urllib/pathlib/лок-файл), поиск манифеста, `fetch_verified_asset` | `apps/bypass-tray/src/bypass_tray/manager.py` | d3a2926 |
| Путь `xray.ensure_core` на манифест: pinned-тег + sha256 до распаковки; ленивый импорт; контракт `False` сохранён | `apps/bypass-tray/src/bypass_tray/xray.py::_download_core` | d3a2926 |
| 21 офлайн-тест интеграции tray (порты, лок stale-отбор, бэкап-ротация, распаковка/уборка) | `apps/bypass-tray/tests/test_manager.py` | d3a2926 |
| Шаг B: форма `file` в ComponentInstaller; порядок проверок форма→pinned→имя→sha256→URL | `core/services/manifest/installer.py` | 45528b6 |
| Шаг B: сплит zapret (assets, windows/amd64) + zapret2 (file, linux, manual) | `manifest/components.json` | 45528b6 |
| Шаг B: все пути загрузок tray на манифест — install_zapret/install_tgws/update_zapret/_install_xray (часовая автоустановка)/blocked.update; швы `_fetch_verified`/`_pinned_version`; удалены CORE_URL/SOURCE_URL/_download | `apps/bypass-tray/src/bypass_tray/*.py` | dd054d1 |
| Шаг B: перепривязка моков в 4 тест-файлах + новые test_blocked_update (2) и pinned_version (3) | `apps/bypass-tray/tests/` | dd054d1 |
| Шаг C1: хелпер чтения пинов манифеста для установщиков (rc 0/1/2/3; явный --arch не откатывается на uname) | `apps/bypass-omarchy/bin/manifest-read.py` | 2ea3ba3 |
| Шаг C1: install.sh и tgwsproxy/install.sh читают версии/хеши/имена ассетов из манифеста (env > манифест > фолбэк; guard SB_ASSET по совпадению версии; фолбэки + тест дрейфа) | `apps/bypass-omarchy/install.sh`, `apps/bypass-omarchy/tgwsproxy/install.sh` | 2ea3ba3 |
| Шаг C1: 16 тестов хелпера (архитектуры, отказы, env-override, eval под set -eu, дрейф фолбэков) | `apps/bypass-omarchy/tests/test_manifest_read.py` | 2ea3ba3 |
| 3E: tray `build_config`/links/`blocked._parse` на ядро (обёртки-делегаты; швы `servers=None`, `_warn_once` vless-flow сохранены; −1193 строки мёртвого кода; эквивалентность корпусом 33+10) | `apps/bypass-tray/src/bypass_tray/xray.py`, `blocked.py` | 52ab60a |
| 3E: omavpn `build_xray` на ядро (края: граница профиля, `nodes()`→теги, `warn`, `XRAY_LOG`; −194 строки мёртвого кластера; `import copy` удалён) | `apps/bypass-omarchy/bin/omavpn` | 52ab60a |
| 3E: CI apps-omarchy ставит ядро (`pip install -e .` — ленивый импорт в build_xray) | `.github/workflows/ci.yml` | 52ab60a |

### Документация

| Документ | Коммит |
|---|---|
| PLAN.md v2 (issue #1 учтён; §6/§12 — монорепо) | 10a2626, ba1d570 |
| docs/CONTRACT.md — черновик: 71 действие Windows + 82 linux-метода, маппинг групп, схема снимка | 17b8d1e, 9e154cf |
| docs/decisions.md — D-001…D-023 | 17b8d1e, db9df5e, ba1d570, …, d5eb71c |
| docs/inventory/side-effects.md — инвентаризация побочных эффектов (основа портов) | 77dd4d4 |
| CHANGELOG.md, README.md, STATUS.md (этот файл) | db9df5e, ba1d570, … |

### Аудит и исправления (ловили тесты/ревью, не план)

| Находка | Исправление | Коммит |
|---|---|---|
| Валидатор: компонент без pinned проходил молча | ошибка «нет pinned» + тест | b68a1d6 |
| CONTRACT.md: неверные числа действий (74→71, ~78→82) | пересчёт скриптом по исходникам | 9e154cf |
| Windows cp1252: русский stdout ронял инструменты в CI | UTF-8 reconfigure в tools | 05e5c7e |
| Windows WinError 183: rename не заменяет цель | os.replace + докстринг порта Fs.rename | 389fcdf |
| ETXTBSY отсутствует на ubuntu-раннерах | честный скип в вендоренном тесте | 6c4f94d |
| Ревью-проход: поле `file` манифеста не проверялось как имя файла (путь «../» уводил бы запись из целевого каталога) | `is_safe_file_name` в домене; проверка в установщике (до сети и лока) и в валидаторе; +4 теста | ea08afa |
| Ревью-проход: `apps/bypass-tray/packaging/bypass-tray.ico` не попал в git (вендоренный .gitignore игнорирует, а в исходном репозитории файл ТРЕКАБИСЬ) | force-add — верность вендору v2.0.3.1 | 5798ed0 |
| Шаг A: установщик звал `http.get` без `max_bytes` — дефолт порта 512 КБ не годится для архивов (xray ~20 МБ) | `MAX_ASSET_BYTES=256 МБ` + тест | 8997014 |
| Шаг A: удаление `CORE_URL` сломало `components_auto` (второй путь часовой автоустановки) — поймано диффом сьютa с базой | константа восстановлена с честным комментарием; миграция components_auto — шаг B | d3a2926 |
| Шаг B, цикл 1: пустой `file` просачивал голый ValueError из asset_url вместо ManifestError | порядок проверок: URL строится последним; +тест | 45528b6 |
| Шаг B, цикл 3-5: байтовые литералы с кириллицей в новом тесте (тот же урок, что записан в память) и W292 | `.encode("utf-8")`, ruff --fix | dd054d1 |
| CI apps-tray: timeout 60 мин был занижен — сьют tray на windows-latest штатно идёт ~2ч15м (база: шаг «Тесты» оригинального CI 06.12.2026); «зависания» — это нормальная длительность | timeout-minutes: 180 + точный комментарий | 2ea3ba3 |
| CI windows, прогон ee59739: 4 задачи core-матрицы УПАЛИ — тесты, грузящие вендоренный монолит `bin/omavpn` (linux-CLI, `import fcntl` на уровне модуля, строка 18), не импортируются на Windows | честный skip по ImportError в `_load_monolith` (test_xrayconfig.py, test_links_socks.py); правило записано в память | e6361da |
| CI windows, прогон 48356563762: xray-test УПАЛ на install — новый тул `ci_xray_goldens.py` был без `_utf8_stdout()` (урок cp1252 из памяти применён с опозданием); ubuntu-задача прошла (22/22) | `_utf8_stdout()` + UTF-8-декодирование вывода xray в subprocess; проверка `PYTHONIOENCODING=cp1252` — 22/22; подтверждение: прогон 48357103228 xray-test ubuntu+windows — оба 22/22 | bd186fe |
| 3E, цикл 1: проба «discord_via меняет выход» дала FAIL | дефект ПРОБЫ: «proxy» не входит в `DISCORD_VIA_MODES` (zapret/vpn) и нормализуется в «zapret» — выход не менялся бы и у ядра; валидный режим «vpn» — OK. Код не менялся | — |
| 3E, цикл 2: проба «parse_input протоколы» дала FAIL | дефект ПРОБЫ: `vpn_import._protocol` — схема ссылки (`ss`), а не outbound-протокол (`shadowsocks`); ожидание пробы исправлено. Код не менялся | — |
| Ревью 3E, цикл 2: `import fnmatch` в omavpn стал мёртвым (использовался только в удалённом `_selector_matches`) | импорт удалён (pyflakes F401); omarchy 1527 passed | 63c8135 |
| Ревью 3E, цикл 3: мутация «шов `servers=None` убран» НЕ ловилась сьютом — пробел покрытия | 2 теста `ServersSeamTests` (tray `test_routing.py`); повторное наложение мутации — тест падает (пробел закрыт) | 63c8135 |
| Ревью 3E, цикл 5: числа «38 ссылок» (верно 33) и «−665 строк» tray (верно −1193) — ошибки памяти в записях | пересчёт по транскрипту/numstat; исправлено в STATUS (проход 20, реестр), CHANGELOG, D-029, комментарии xray.py | 63c8135 |
| 4A, реализация: кириллица в байтовых литералах тестов (`b"{битый json"`) — повторение урока шага B | поймано SyntaxError на сборке; исправлено `.encode("utf-8")` (2 места + 2 в пробнике цикла 3) | 501b6fc |
| 4A, цикл 1: `count_entries` — мёртвый параметр `notes`; комментарий tray-копии у `normalise_auto_update_components` потерян; докстринг отличий от оригиналов неточен | параметр удалён; комментарий возвращён; докстринг — точный перечень (4 пункта, сверка побайтовая) | 501b6fc |
| 4A, цикл 2: требование §11 «%APPDATA% против XDG» не покрыто тестом явно | добавлен `test_location_independent` (один сценарий в двух стилях корневых каталогов — результат идентичен) | 501b6fc |
| 4A, цикл 3: 9 граничных проб + 5 мутаций механизма | пробелов покрытия нет: все 5 мутаций ловятся сьютом (файл восстановлен побайтово) | — |
| 4B, цикл 1: докстринг `omarchy_valid_domain` парафразирован при заявленном «сохранён оригинал» | восстановлен дословно из omavpn (побайтовая сверка цикла) | 0824f50 |
| 4B, цикл 2: 3 непокрытые ветви корпусов (emoji-домен `normalize_user_domain`, метка с `_` и длина >253 в `is_valid_domain`) | добавлены в корпус; golden перезахвачен (самосвертка прошла) | 0824f50 |
| 4B, цикл 3 (реализация): кейс `conflict_reversed` {"x.com": ..., "x.com": ...} бессмыслен — литерал словаря сворачивался до одного ключа (F601 ruff) | заменён на `conflict_direct_first` (разные литералы одного домена) | 0824f50 |
| 4B, цикл 4: `import urllib.parse` в `xraygeneration` стал мёртвым после удаления копии `clean_domain` (F401 ruff) | импорт удалён | 0824f50 |
| 4B, цикл 3: 148 граничных проб + 6 мутаций routes/config | пробелов покрытия нет: все 6 мутаций ловятся (дефолт `discord_via` — замороженными goldens генерации), файлы восстановлены побайтово | — |

## Тестирование (состояние на 09.12.2026)

- **Ядро:** `.venv/bin/python -m pytest` — 507 passed (офлайн; +54 от 2A, +19 от 2B, +19 от 2C, +10 от 3A, +19 от 3A.2, +19 от 3B, +16 от 3C, +95 от 4A, +153 от 4B); `ruff check src tests tools` — чисто; `tools/validate_manifest.py` — валиден, 0 TODO. 4A/4B — домен+механизм миграции и routes/config (приложения не менялись).
- **Эквивалентность links с эталоном:** скрипт сверки против bypass-tray — 0 расхождений (parse_link/links_from_text/parse_input).
- **omarchy 4.1.2 (Linux):** `pytest tests/` в `apps/bypass-omarchy` — 1527 passed (1511 база + 16 тестов шага C1); на ubuntu-раннере ~86 тестов скипаются (среда), ETXTBSY-тест починен. После 3E: те же 1527 (`build_xray` через обёртку ядра; живое сравнение `test_xrayconfig` проверяет проводку обёртки).
- **tray v2.0.3.1 + интеграция:** 1388 тестов на Linux (1360 базовых + 24 manager + 2 blocked + 2 шов `servers=None` — ревью 3E); 62 платформозависимых падения идентичны базовому дереву (дифф пуст — новых падений от шагов A/B/3E ноль). Штатный прогон — CI windows-latest (исторически медленный runner).
- **CI на GitHub:** ядро 8/8 зелёный во всех прогонах; apps-omarchy зелёный; apps-tray — стоит `concurrency: cancel-in-progress` (7e4bc06): вытесненные прогоны отменяются автоматически (в бою отменено 6, очередь разгружена); актуальный прогон `d5eb71c` — tray-задача в очереди windows-раннеров (норма: сьют ~2.5ч).

## Не сделано (отслеживать отсюда)

- [ ] Дождаться зелёного apps-tray в CI: прогон коммита 3E (запушен
  в этом же пуше; прогон bd186fe 48357103228 вытеснен
  `concurrency: cancel-in-progress` — норма: tray-код между пушами
  обычно не менялся, xray-test 48357103228 уже подтверждён 22/22 на
  обеих ОС). Сьют штатно ~2.5ч.
- [ ] E5 (фаза 3→4): слияние share-парсеров omavpn с ядром — ядро не
  покрывает транспорты монолита (httpupgrade/xhttp/http/tcp-header и
  правила `_stream_settings`, D-025); переключение сейчас потеряло бы
  поддержку этих транспортов. Слияние — по golden-тестам обеих сторон
  (метод «копирование + переименование» неприменим, аналогия
  D-022/D-023). До этого omavpn `parse_share_links`/`_parse_*` живут
  в приложении.
- [ ] **Внедрение загрузчика в приложения (хвост фазы 1):**
  - [x] шаг A: `xray.ensure_core/_download_core` на манифест (D-017);
  - [x] шаг B: install_zapret/install_tgws/update_zapret + часовая
    автоустановка + blocked.update на манифест (D-018) — дыра
    releases/latest через все пути установки закрыта;
  - [x] шаг C1: install.sh и tgwsproxy/install.sh — чтение пинов из
    манифеста (D-019);
  - [ ] шаг C2: полная бутстрап-цепочка §5.3 (sha256 архива ядра →
    распаковка → манифест) — после упаковки/релиза ядра.
- [ ] Известный остаток (сознательный): информационные пути tray
  (`latest_zapret_release`, `_update_zapret_isolated`) остаются на
  `latest_asset` — «latest только как информация» (§5.5.2, D-018).
- [ ] Фаза 1+: smoke-тест готовых Windows/Linux-сборок в чистой среде (нужна первая сборка с ядром).
- [x] Фаза 2 (в чистом объёме): secrets, сравнение версий, blocked-валидация, механика пресетов, шаблоны профилей — 5 модулей, 73 теста (2A-2C, D-020…D-022).
- [ ] Отложения фазы 2 (причины — D-022/D-023, метод «копирование + переименование» неприменим):
  - transfer: зависимости tray (config/routes/networks) и omarchy
    (config/paths/store/secrets) в ядре отсутствуют → **фаза 4** по
    golden-тестам обеих семантик экспорта/импорта (safe/full+бэкап+coerce
    vs subscription-state+canonical+лимиты);
  - слияние семантик пресетов (tray: новый словарь + matching-active;
    omarchy: мутация + scenario_snapshot + changed) → **фаза 4** по
    golden-тестам; каталог tray (4 пресета + сценарии новичков) туда же;
  - links-остаток (`vpn_subscription.py`: кэш-файл через config.
    config_dir/atomic_write + activity.log) — сервисный дизайн портов
    Fs/Paths/Notify → **фаза 4/5**.
- [ ] Фаза 3: выделение parse_share_links/build_xray из `bin/omavpn` + golden-конфиги + `xray -test`:
  - [x] 3A: трансформация `build_xray` → `core/domain/xrayconfig.py` + golden-механика (D-024);
  - [x] 3A.2: links socks/socks5 + явная ошибка неподдерживаемых схем
    (`parse_socks`, `parse_share_links` с RuntimeError-семантикой;
    расхождения монолита задокументированы — D-025);
  - [x] 3B: генерация tray `build_config` + хелперы
    (`core/domain/xraygeneration.py`, живое сравнение с tray на корпусе —
    D-026);
  - [x] 3C: суперсет-аудит §9 (таблица — D-027) + замороженные goldens
    генерации (16 кейсов, самосвертка захвата); sing-box-резолверы —
    linux-TUN по §16 не объединяются (адаптер/фаза 5);
  - [x] 3D: CI `xray -test` на обеих ОС (xray из манифеста; install+test
    фазы, 22 golden; локально 22/22 на Linux — D-028);
  - [x] 3E: переключение приложений на ядро (обёртки-делегаты, сьюты
    зелёные; E5 — share-парсеры omavpn — отложение, см. «Не сделано»).
- [ ] Фаза 4: поведение (health, routes, guard/panic, updates) + миграции данных (§11).
  - [x] 4A: механизм миграции данных в ядро (§11) — доменные преобразования
    + механизм на портах Fs; 95 тестов; внедрение в приложения — отложено
    до фазы 5 (D-030).
  - [x] 4B: routes — слияние маршрутной логики в ядро (tray-база +
    атомы omarchy; шов 3B №3 закрыт; golden 145 кейсов обеих сторон;
    153 теста; D-031).
  - [x] 4C: health — чистое ядро вердиктов (tray-база + атом omarchy
    liveness; golden 123 кейса; 125 тестов; per-service вердикты и пробы —
    фаза 5; D-032).
  - [x] 4D: guard/эскалация + panic — чистая политика (golden 76 кейсов;
    85 тестов; I/O-механизмы и kill по точному пути — порт Process, фаза 5;
    D-033).
  - [x] 4E: updates — чистое ядро версий/релиза/URL (golden 88 кейсов;
    96 тестов; I/O-механизмы и сценарии partial/UAC/публикация — фаза 5;
    D-034).
  - [x] 4F: transfer — чистое ядро переноса (golden 78 кейсов; 86 тестов;
    оркестрация и зависимые vpn/profiles — фаза 5; D-035).
  - [x] 4G: пресеты — tray-каталог + matching-семантика (golden 53 кейса;
    60 тестов; сценарии новичков + слияние контрактов — фаза 5+; D-036).
  - [x] 4H: wizard — чистый FSM мастера (канонический omarchy-FSM + шов
    Clock + tray_is_done; golden 58 кейсов; 71 тест; tray-переходы —
    закрыты в 4J, D-039; D-037).
  - [x] 4I: E5 — аддитивные транспорты омальшн в ядро (httpupgrade/xhttp/
    http/tcp-header + h2→http; ядро wins при конфликте D-025; живое
    сравнение с омальшн `_stream_settings` + замороженные; 24 теста; D-038).
  - [x] 4J: wizard — tray-переходы (хвост D-037): tray_*-аналоги вендоренного
    класса Wizard (нормализация schema 1→2, `failed:<step>`, advance/next/
    back/fail/skip/set_result/note/reset/to_state; шов Clock `now`; ошибки —
    ValueError как в оригинале); golden 107 кейсов (omarchy 52 + tray 55);
    130 тестов; проверки: фазз 3000 trial + 6 мутаций + edge-дифф 19 кейсов;
    приложения на базе (переключение обёрток — фаза 5); D-039.
  - [x] 4K: presets — сценарии новичков (хвост D-036): каталог
    `TRAY_SCENARIOS` (just/games/streams/max) + `tray_get_scenario`/
    `tray_apply_scenario`/`tray_scenario_state`; нормализаторы сценариев
    в ядерный config (telegram/youtube_ws/game_filter_mode/game_filter);
    шов `defaults` — как у `tray_matches`; golden 83 кейса (tray 73 +
    omarchy 10, сценарных 30); 98 тестов пресетов; проверки: дифф
    нормализаторов 60 значений + каталог побайтово + 170 комбинаций +
    фазз 4000 trial + 6 мутаций + edge-дифф; приложения на базе
    (переключение обёрток — фаза 5); D-040.
  - **ФАЗА 4 (чистый объём 4A–4I) ЗАКРЫТА; хвосты закрыты**
    (решение владельца 10.12.2026): tray-переходы — 4J (готово, D-039);
    сценарии новичков — 4K (готово, D-040). Отложено в фазу 5 (I/O-
    оркестрация через порты Net/Http/Process/Elevation): health-пробы,
    guard-heal, panic-дедлайн, transfer/updates-оркестрация, состояние
    подписки, сети; слияние контрактов пресетов (продуктовый выбор).
  - [ ] 4A.2 (фаза 5): внедрение механизма миграции в приложения —
    omarchy `migrate_legacy` и tray `load_config` на ядро (golden-сверка
    с оригиналами, по образцу 3E).
- [ ] Фаза 5: адаптеры и внедрение (план подшагов 5A–5H озвучен 10.12.2026, D-041):
  - [x] 5A: `platforms/common.py` — кроссплатформенные реализации портов
    (SystemClock/LocalFs/AppPaths/LockFileLocks/UrllibHttp/SocketNet/
    SubprocessProcess/LoggingNotify/FileSecretsStore); база — tray
    manager.py (AST-дифф: идентичность + обобщение UA); 45 тестов
    (контракт + реальное POSIX-поведение + Windows-ветки мок-тестами);
    ядро 1196+67; D-041.
  - [x] 5B: `platforms/linux` — 8 из 9 протоколов (D-042):
    SystemdServices (systemctl, маркеры прав, enable --now/--user),
    Zapret2DpiBypass (выбор юнита, стратегия-JSON, честный install),
    SingBoxTun (pid-файл, идемпотентность), NoopSystemProxy,
    PkexecElevation (pkexec/sudo -n), GatewayPollingWatch (опрос шлюза),
    LinuxProcesses (/proc), ManifestComponentInstaller (поверх manifest,
    is_safe_file_name до удаления); 43 теста с фейковой платформой (швы
    runner/popen/terminate/environ/reload_fn/gateway_fn); ядро 1239+67;
    10 мутаций ловятся; гонка теста watch найдена в цикле 2 — тесты
    переписаны детерминированно. Shell/Quickshell — отложен до интеграции
    (маппинг на шину событий агента — дело архитектуры приложения, D-042).
  - [x] 5C: `platforms/windows` — адаптеры из tray (D-043):
    WindowsServices (sc.exe, 4 состояния, швы элевации), WinwsDpiBypass
    (служба «zapret», швы стратегии), Tun2SocksTun (state-файл, taskkill),
    RegistrySystemProxy (HKCU, бэкап чужих один раз, «не наш — не трогаем»),
    UacElevation (runas, ретрай 3/0.8, batch-.bat, stale-уборка 120 с),
    WindowsProcesses (nt-ветка common + kill_pid); ОС-независимые
    адаптеры перенесены в common (GatewayPollingWatch/
    ManifestComponentInstaller, реэкспорт в linux); 48 тестов
    (FakeWinreg/runner/shell-шов); ядро 1287+67; 12 мутаций ловятся;
    ruff цель py310 поймал многострочную f-строку до коммита; Shell/
    pystray — отложен до интеграции; реальные механизмы — CI windows.
  - [ ] 5D: I/O-оркестрация — хвосты фазы 4 (план разбит на 5D.1–5D.4):
    - [x] 5D.1: healthprobe — оркестрация проб поверх портов Net/Http/
      Clock (D-044): `HealthProbeRunner` (ветки via direct/proxy/auto +
      expect + швы builtin_probes/via_proxy; честность: не подключено —
      warn, не «ok»); 31 тест с фейковыми портами; ядро 1318+67.
    - [x] 5D.2: guardheal — машина эскалации VPN (D-045): решения —
      доменный guard (бэкоффы/лимит/exclude), состояние явное (замена
      глобалов tray), швы network_key_fn/switch_server_fn/tun_running_fn/
      escalate_fn/clock/on_event; тексты действий — копия tray (сверка
      в рантайме); 21 тест; ядро 1339+67; 8 мутаций ловятся. Шаги heal
      остальных сервисов — на внедрении с адаптерами 5B/5C.
    - [x] 5D.3: panicrun — движок аварийного выключения (D-046):
      дедлайн 200 с (PLAN §4/§9) — бюджет запуска шагов; изоляция шагов,
      честный skipped (нет обработчика/отказ прав/дедлайн), проба не
      валит отчёт; лексика tray ok/error/skipped (done/failed omarchy →
      ok/error на внедрении); тексты omarchy дословно; 18 тестов;
      ядро 1357+67; 8 мутаций ловятся. Механизмы остановки — адаптеры
      5B/5C + швы; правила владения прокси — домен 4D.
    - [x] 5D.4: subcache + updatescheck (D-047) — кэш узлов подписки
      (достоверная копия tray vpn_subscription: правило безопасности
      «ни ссылки, ни URL» проверяется в файле кэша; best-effort запись)
      + проверка обновлений (Http+Fs порты; кэш omarchy: 24 ч/PARTIAL_TTL
      600 с; partial-флаг; kind package/app; сценарии «частичный сбой
      GitHub»/«прерванная публикация» на фейковых портах); 33 теста;
      ядро 1390+67; 10 мутаций ловятся. Отложения задокументированы:
      установка обновлений (D-014 адаптеры), оркестрация transfer
      (композиция приложения на внедрении), снимки сети (адаптеры).
  - [x] 5E: внедрение миграции (4A.2) — нейтральное делегирование (D-048):
    omarchy `migrate.py` — 7 хелперов на ядерные атомы (ленивый `_core()`,
    паттерн 3E; store load_json/backup_file НЕ делегированы — нужны
    Fs-адаптер с правами 0600 + stamp, предмет 5B-дополнения); tray
    `config.py` — `normalise_auto_update_components` + атомы `_migrate_routes`
    на ядро (routes 4B); новый tray-тест `test_config_migrate_routes.py`
    (4 теста: конфликт direct wins, регистр, пропуск, очистка). Таблица
    §12.1 (migrate_auto_update) — изменение поведения, остаётся ядром-
    механизмом до отдельного шага (вендоренный тест пиннит «нет ключа →
    True»). Эквивалентность: 8 сценариев migrate_legacy × 2 прогона —
    отчёты побайтово идентичны (BEFORE=HEAD-оригинал); сьюты: omarchy
    1527 зелёный, tray 1395 (1391+4, дифф к базе пуст), ядро 1390+67;
    5 мутаций ловятся (детектор усилен перепроверкой + строковые формы
    в фикстуре); ленивость проверена (импорт приложений без ядра).
  - [ ] 5F: переключение 4J/4K: tray wizard-переходы и сценарии на
    ядерные `tray_*` (обёртки-делегаты, сьют зелёный после шага).
  - [ ] 5G: слияние контрактов пресетов — ТРЕБУЕТ продуктавого выбора
    владельца (единый apply/active, D-036).
  - [ ] 5H: удаление старых реализаций модулей в обоих проектах +
    финальный аудит сессии.
  - Распаковка архивов и комплект (§5.4, D-014) — платформенные адаптеры.
- [ ] Фаза 6: CONTRACT.md финал, design-токены, docs/support, подпись/модель доверия (§13).
- [ ] Релиз ядра: тег (v0.2.0 по SemVer) — пока не делали («без релиза»).
- [x] Ответ в issue #1 о внесённых правках PLAN.md — опубликован при
  закрытии issue #1 (10.12.2026, комментарий: все пункты P0/P1/P2 +
  дополнения учтены в PLAN.md v2, фазы 0–4 завершены).

## Правила ведения файла

1. После каждого прохода: строка в «Реестр готовых функций» (функция —
   путь — коммит — тесты) и, если закрыта фаза, отметка в таблице фаз.
2. Выполненный пункт «Не сделано» — переносить в реестр, а не удалять
   молча.
3. Числа (тесты, хеши) не переписывать «по памяти» — пересчитывать
   командами из раздела «Тестирование».
4. Источник правды о решениях — `docs/decisions.md`; о плане — `PLAN.md`.
   Этот файл — только состояние готовности.