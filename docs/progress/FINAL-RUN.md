# Состояние после интеграции · 20.12.2026

Актуальный объём — [final-run.json](final-run.json). Решение о выпуске **HOLD**.
Исключённые испытания не возвращены в очередь. Просьба владельца касается объёма
испытаний. Она не расширяет перечень защищённых приложений или сетевых интерфейсов.

| Задача | Реализация и границы |
|---|---|
| Секреты | Импорт из разрешённой ссылки на хранилище. При отказе записи настроек возвращается прежний секрет. Путь api_key запрещён для импортёра. |
| Сеанс | Ядро выбирает шаги. Оболочка записывает намерение, останавливает прежнее поколение при restart, запускает worker, проверяет готовность, фиксирует результат и завершает журнал. |
| Ресурсы | Отдельный бюджет на modules run, включая -background. При отсутствии делегированной cgroup обязательный лимит не игнорируется. |
| Сеть | В Linux защищается выделенный namespace. В Windows реализованы отдельное приложение и модель системной политики с пятью фильтрами WFP. Системная активация закрыта до подтверждения безопасности. Сетевые эффекты WFP не проверялись. |
| Граф | Отдельный поток по подписке. linux_tun показывает трафик интерфейса, http_body показывает объём тел HTTP во встроенном процессе. |
| Восстановление | Решения и вызовы реальных обработчиков проверены с тестовым разрешением. В пользовательской сборке работает только рекомендация. |
| Проверка | current отклоняет FAIL, PARTIAL, подмену ID, дополнительные исключения и отсутствующие тесты. Наличие теста проверяется статически, успешность запуска сверяется по CI. |

Команды и ограничения описаны в [API](../api.md). На 057f7a5 прошли
[Go CI](https://github.com/Blazeeers/bypass-manager/actions/runs/50623339116),
[Process tests](https://github.com/Blazeeers/bypass-manager/actions/runs/50623339152)
и [Wintun live](https://github.com/Blazeeers/bypass-manager/actions/runs/50623339121).
Это база до выделения единого исполнителя сеанса. Результат следующего коммита
проверяется отдельно в Actions. Wintun и WFP проверяются разными сценариями.

Из 362 строк совместимости 56 DONE. Остальные распределены по source_app.
303 относятся к Tray, Omarchy, их агентам и приложениям. Ещё три имеют общую
ответственность core+apps. Для BG-HEALTH сверены TestExecutorHealthPathFreshness
и TestStatsStreamTwoSubscribers. Для BG-ZAPRET2 и BG-TGWS сверены примитивы
модулей TestModulesListGetStatuses, TestModulesEnableDisableIdempotent и
TestModulesSignedUpgrade. Это не подтверждает работу конкретного внешнего пакета.
Эти строки сохранены открытыми. Полная миграция приложений здесь не заявлена.

---

В [Go CI после объединения обработчиков](https://github.com/Blazeeers/bypass-manager/actions/runs/50623740179)
прошли сборки и тесты обеих систем и проверка гонок. Последующее изменение
системной политики проверяется отдельно. 18 PASS обозначают выполнение программной
части в согласованном объёме. M16 остаётся NA. Решение о стабильном выпуске
не принималось. Системный WFP и автоматическая смена узла недоступны для
активации пользователем.

## Архив предыдущих прогонов

> Актуальный прогон — 20.12.2026, база `40e3d27` (раздел ниже). Исторические прогоны:
> 2d2ea71 (раздел ниже), [97bf412 — HOLD](ACCEPTANCE-97bf412.md), 62df085 (раздел «Исторический прогон» ниже).

# FINAL-RUN · журнал полного цикла M00–M18

## Прогон 20.12.2026 · finish-40e3d27 (база 40e3d27, Windows/amd64, go1.27.4)

План — `bypass-manager-qwen4-40e3d27.md` (вне репозитория). Машиночитаемый журнал —
[final-run.json](final-run.json) (прошлый прогон заархивирован в
[final-run-2d2ea71.json](final-run-2d2ea71.json)). Код — `644c48f`, ветка `Go-migration`.

### Компактный список P0–P8 (этап · статус · путь · тест · SHA)

| Этап | M | Статус | Реализация | Тесты | SHA |
|---|---|---|---|---|---|
| P0 вход/полнота | M00 | готов | baseline зелёный, parity 362/52 | devcheck-батарея | 40e3d27 |
| P1 события обновления | M18/D07 | готов | internal/daemon/updater.go, updater_resume.go | TestUpdateEvents*, TestUpdate*IPC | 8a8cdb5 |
| P2 FileSecretsStore | M18/F02 | готов | internal/storage/secrets*.go, internal/daemon/secrets.go | TestSecrets*, TestSecretsTwoProcesses | 1a15edb |
| P3 модель сеанса | M02 | готов | internal/kernel/session (DecideResume), ADR-022 | TestDecideResume | 644c48f* |
| P4 лимиты модулей | M05 | готов | internal/modulelimits/* | TestModule*Limit* | 3690b27 |
| P5 сетевой щит | M11 | готов | internal/daemon/guard.go (порт) | TestGuardIndependentOfExecutor | b106e98 |
| P6 граф/статистика | M12 | готов | internal/kernel/stats/*, internal/daemon/stats_stream.go | TestSeries*, TestStatsStream* | 0d35098 |
| P7 восстановление | M13 | готов | internal/kernel/failover/*, internal/daemon/failover_diag.go | TestDecide*, TestFailoverDiagnostics* | 644c48f |
| P8 сведение/приёмка | M18 | готов | parity/docs/final-run, батарея команд | devcheck-батарея зелёная | 644c48f |

\* P3 и P7 — разные коммиты (06c9d3d и 644c48f); в таблице указан конечный SHA ветки.

### Сводка приёмки

- parity: 362 строки, DONE 56 (52 старых + 4 новых: EVT-UPDATE-COMMITTED/ABORTED/RESUME_FAILED,
  FMT-SECRETS), NOT_STARTED 305, IN_PROGRESS 1 (AGENT-JOBS-LIST — внешний агент), GOLDEN 7,
  TESTED 49. `devcheck parity` pass. Арифметика: 52 + 4 = 56 DONE — подтверждено.
- Батарея P8.2 (корень репозитория): git diff --check, go mod verify, go vet, devcheck
  arch/contracts/parity/recovery/smoke/inc A/B/replay/finalrun, go test ./..., integration,
  кросс-сборки windows/amd64, linux/amd64, linux/arm64 — все exit 0.
- `-race` локально BLOCKED (нет gcc, CGO_ENABLED=0) — покрытие в CI.
- M16 — NA (исключённые испытания не возвращались). RELEASE не выставляется автоматически.
- Активный исполнитель восстановления (M13) по умолчанию выключен; наличие реализации и
  разрешённость запуска отмечены в final-run.json.

## Прогон 20.12.2026 · finish-2d2ea71 (база 2d2ea71, Windows/amd64, go1.27.4)

План — `bypass-manager-qwen4-finish-2d2ea71.md` (вне репозитория). Машиночитаемый журнал —
[final-run.json](final-run.json) (прошлый прогон заархивирован в
[final-run-97bf412.json](final-run-97bf412.json)).

### M00 · База и рабочая копия — PASS

- git: ветка `Go-migration` отставала от origin на 26 коммитов (69fc1b3 → 2d2ea71), дерево
  чистое — выполнен `merge --ff-only` до `2d2ea7199bb76b4b514a3ba145afe403e682dd17`
  (= контрольная точка плана). Untracked-файлы владельца не тронуты и не коммитятся.
- Базовая батарея (Windows/amd64, go1.27.4): `go vet ./...` ok; `go test -count=1 ./...` —
  все 56 пакетов ok; `go test -tags integration ./tests/integration` ok (33 с);
  devcheck arch (154 рёбра, 0 нарушений), parity, contracts, recovery, smoke — pass;
  inc INC-0001-A/B — pass; replay — 9 шагов PASS; кросс-сборки windows/amd64, linux/amd64,
  linux/arm64 — ok; `go mod verify` ok; gofmt изменённых файлов чист (CRLF рабочего дерева —
  известное артефакт-состояние, проверка форматирования на Linux CI).
- Добавлена подкоманда `devcheck finalrun` (§2 плана): независимый перечень M00–M18 против
  журнала; пропуск/дубль ID, пустые ссылки, неизвестные статусы, некорректные SHA — ошибки;
  `-strict` — все обязательства PASS перед выпуском. 11 тестов, включая испорченные копии.
- `-race` локально BLOCKED (нет gcc, CGO_ENABLED=0) — покрытие в CI (`go-ci.yml`:
  `go test -race -tags integration`).

### Матрица совместимости (parity) — движение

- Исходная сводка на 2d2ea71 совпала с планом: 362 строки, DONE 37, NOT_STARTED 316,
  IN_PROGRESS 9, GOLDEN 7, TESTED 38.
- 9 незавершённых строк: 8 IPC-методов (core.hello, core.health, state.get, events.subscribe,
  jobs.list/get/cancel, operations.get) перепроверены — все 14 тестов из
  parity-evidence.tsv существуют и прошли в этом прогоне (internal/daemon, tests/integration);
  переведены в DONE, заметки обновлены. AGENT-JOBS-LIST оставлен IN_PROGRESS: агент omarchy —
  внешний репозиторий, отдельного теста нет (зависимость зафиксирована).
- Итог: 362 строки, DONE 45, IN_PROGRESS 1, NOT_STARTED 316; `devcheck parity` pass.
  Строки не удалялись, знаменатель сохранён. 37 ранее закрытых DONE покрыты зелёным полным
  набором тестов этого прогона (построчная перепроверка каждой — отдельная работа, не выполнена).

### Объём приёмки после решения владельца 20.12.2026

Для текущего прогона достаточно доступного оборудования. В final-run.json поле
excluded_tests перечисляет исключённые сценарии. Они не запускались повторно и
не засчитываются как успешные. PASS относится к оставшейся части этапа.
M16 исключён целиком (NA). Записи ниже отражают фактически проведённые испытания.

### Живые движки и стенд testenv (дополнительный прогон в этой сессии)

- `TestExternalComponents` (теги `integration components`, `BM_COMPONENTS=bin`): Xray 26.11.9
  и sing-box 1.14.9, legacy и managed режимы — 4/4 PASS: HTTP payload проверен через реальный
  движок, после остановки слушатель и принадлежащий сеансу TUN отсутствуют. `BM_LIVE_TUN`
  не включался (Windows TUN — только выделенный стенд; покрытие — workflow wintun-live.yml,
  success для `f0b3a0a`/`75fb8c0`).
- Стенд testenv уровня 2 (`bypass-manager-testenv`, вне Git): 9/9 сценариев PASS —
  clean, latency, loss, throttle, blackhole, site-blocked, sub-fail, sub-garbage, proxy-on.
  Доменная логика (HealthProbeRunner, SubscriptionCache, разбор ссылок vless/trojan/vmess/socks)
  против живого стека: пара реальных Xray, мок-сайт/мок-подписка, TCP-кондиционер;
  пользовательский прокси в proxy-on забэкаплен и восстановлен раннером; стек остановлен после прогона.
- Замечание среды: исходники Python-ядра `src/bypass_manager` отсутствуют в рабочем дереве
  (untracked-область владельца, не тронута); harness запущен с `PYTHONPATH=build/lib`
  (полная копия исходников из артефакта сборки). `TestTwoTargetProbeTransportLive` — тег
  `system && linux`, на Windows не выполняется; покрытие — Linux CI.

### Linux-матрица на qemu (Alpine 3.25 virt, TCG, 4 vCPU) — дополнительный прогон

По решению владельца: Windows-тесты на рабочей машине, Linux — qemu. Omarchy ISO
(4.6.1/7.3.6) под headless qemu не управлялся (VNC-ввод игнорируется гостем, пароль
tty3 неизвестен, ручной монтаж omarchy-root.img зависает под TCG) — по согласованию
владельца матрица перенесена на Alpine 3.25 virt (serial-консоль из коробки).
Артефакты стенда вне Git: `bypass-manager-lab/vm/` (boot-скрипты, console.py, vnc.py,
ISO, qcow2-диски).

- `go test -count=1 ./...` (SHA 5b29289): все пакеты ok. Первичные 5 отказов
  (cmd/bypass-manager, internal/client, internal/component, internal/helper,
  kernel/subscriptions) — среда: отсутствовал IPv6-лупбэк (`httptest listen tcp6
  [::1]:0: cannot assign requested address`); после `ip -6 addr add ::1/128 dev lo`
  и `ip link set lo up` все 5 пакетов ok. На Ubuntu CI (IPv6 есть) эти тесты зелёны.
- `go test -tags integration ./tests/integration` — ok (82 с).
- `go test -tags system -run ^TestTwoTargetProbeTransportLive$ ./internal/component`
  — PASS (транспорт двух независимых целей на Linux).
- `go test -race -run 'TestDispatchStopRace|TestRecheckStop' ./internal/daemon` — PASS
  (race на Linux, локально на Windows недоступен из-за CGO_ENABLED=0).
- `tools/lab/omarchy.sh selftest` — все проверки пройдены (временный backend,
  запись в системные ресурсы не выполнялась).
- `tools/lab/linux_guard_test.py` (netns `bypass-ci-*`, sing-box 1.14.9 linux-amd64,
  digest сверен): фаза 1 PASS ("unprivileged arm and replay"); фаза bridge не завершена
  в ad-hoc окружении (состояние namespace после предыдущих падений; скрипт рассчитан
  на чистый CI-раннер). Полный flow guard-теста покрыт CI (process-tests.yml — success).
- sing-box linux-amd64 скачан и сверен по digest (`82b7f19e…` = карта process.go).

### R01 · точка простоя в этом прогоне

Демон `bypass-manager serve` с одноразовым профилем, 60 с (4 сэмпла × 15 с), Windows/amd64,
сборка `f0b3a0a`: рабочая память 52.8 MB стабильна (роста нет), дескрипторы 146, потоки 9–11.
Сопоставимо с историческим замером 62df085 (52.4 MB, 140, 8–9) — деградации нет.
Полный R01 (активное соединение, 2 ч/24 ч soak) — стенд (M17).

### CI и фикс нестабильного теста

- Push `27a874a`+`c9bbcf1` → CI для `c9bbcf1`: Process tests — success, Windows Wintun live —
  success, Go CI — failure: джоб «Тесты (windows-latest)», `TestAuditJournalChainFate`
  (internal/storage): «удалено = 4, хотим 3». Причина — нестабильность, не дефект продукта:
  тест классифицирует записи по границе ±1 с, а `Compact` берёт `time.Now()`; на нагруженном
  раннере пауза между `now` теста и вызовом Compact превышала 1 с, и «свежая» цепочка
  попадала под срок хранения. Дифф прогона storage не затрагивал.
- Фикс `f0b3a0a`: шов `nowFn` в `Journal` (по образцу `renameFn`/`syncFn`), граничные тесты
  (`TestAuditJournalChainFate`, `TestJournalCompactRetentionBoundary`) фиксированы на часы
  теста — семантика ±1 с сохранена, классификация детерминирована. Остальные тесты Compact
  используют запас 8 дней/1 час — не затронуты. Проверено: полный набор зелёный,
  граничные тесты ×5.
- CI для `f0b3a0a`: Go CI (50596828720) — success (тесты, race Linux, INC-фокус, форматирование,
  сборка windows/amd64+linux/amd64+linux/arm64); Process tests (50596828721) — success;
  Wintun live (50596828827) — success (live TUN на ВМ-раннере). Итог: все три прогона зелёные
  для финального SHA `f0b3a0a`.

### Построчная проверка матрицы (по решению владельца, тесты отменены)

Направление владельца: тесты отменены; плотное тестирование готовых приложений
(Tray/Omarchy) на этом ядре; текущая задача — построчная проверка parity-матрицы.
Батч 1 (event/format/system-component/omavpn-CLI), verdicts в
[parity-evidence.tsv](parity-evidence.tsv):

- **EVT-JOB-FINISHED → DONE**: эмиссия `internal/daemon/server.go:312`, тесты
  TestChecksRunEvents (internal/daemon) + TestJobEventsTwoClients/TestJobSurvivesClientClose
  (tests/integration r06) — пройдены в этом прогоне.
- **Пробелы (записаны, не реализованы в этом батче)**: EVT-UPDATE-COMMITTED,
  EVT-UPDATE-RESUME_FAILED, EVT-UPDATE-ABORTED — топиков update.* в шине нет;
  точка возобновления соединения после обновления в демоне не найдена.
  FMT-SECRETS — FileSecretsStore + межпроцессная блокировка не реализованы
  (пакет domain/secrets содержит только маскирование).
- **Внешние (23 строки)**: SYS-* (omavpn-agent.service, 49-omavpn.rules, 95-omavpn-net,
  rebuild/sleep-сервисы, PanelV4.qml, автозапуск/планировщик tray) и CLI-OMAVPN-* (15) —
  артефакты репозиториев omarchy/tray; в ядре таких файлов нет.

Сводка построчного прохода (завершён, `devcheck parity` pass): 362 строки —
**DONE 52** (ipc-method 36, SET-DAEMON-* 4, EVT-JOB-FINISHED, BG-GUARD,
BG-UPDATER-POLICY + 9 format из прежних циклов), **пробелы 4** (EVT-UPDATE-COMMITTED,
EVT-UPDATE-RESUME_FAILED, EVT-UPDATE-ABORTED — топиков update.* нет в шине;
FMT-SECRETS — FileSecretsStore не реализован), **внешние 306** (cli-command 48,
gui-* 97, agent-* 72, setting tray/omarchy 71, system-component 8, BG-ZAPRET2/BG-TGWS/BG-HEALTH,
user-scenario 7 — оркестрация приложений; ядерный контракт = ipc-method строки),
IN_PROGRESS 1 (AGENT-JOBS-LIST — внешний репозиторий omarchy).
go_location EVT-JOB-FINISHED исправлен на internal/kernel (шина Bus в kernel, events.go).

### Следующее действие

Согласовать семантику трёх событий обновления и миграцию FMT-SECRETS.
Отдельно сверить внешние контракты приложений, включая AGENT-JOBS-LIST.
Не возвращать исключённые стенды в очередь текущей приёмки.
Оставшиеся задачи реализации перечислены в [FINAL-ACCEPTANCE.md](FINAL-ACCEPTANCE.md).

---

## Исторический прогон 18–19.12.2026 · база 62df085

План — `bypass-manager-qwen4-final.md` (вне репозитория). База — `62df085c38f7c470250adbe6e674a6a667661e73`
(origin/Go-migration, 18.12.2026), HEAD ветки совпал с базой на старте. Исполнитель — локальный Qwen Code
(Windows/amd64, go1.27.4). Изменения — локальные (без push/релиза/тега/issues по плану).

Машиночитаемый журнал — [final-run.json](final-run.json). Статусы: TODO, ACTIVE, PASS, FAIL, BLOCKED,
PARTIAL, NA. PASS требует реализации и выполнения приёмки; сборка за другой ОС и нулевые совпадения
тестов не подтверждают функцию.

## M00 · База и безопасная рабочая копия — PASS (локальная часть)

- Прочитано: CONTRIBUTING.md, README.md, docs/api.md (структура), docs/EXTERNAL.md, docs/INSTALL.md,
  ADR-022, UNRUN-TESTS.md, NEXT.md (журналы предыдущих циклов). AGENTS.md в репозитории отсутствует;
  ADR-006 в репозитории нет (ADR-016…ADR-022) — зафиксировано как расхождение плана с базой.
- git: ветка Go-migration, HEAD 62df085c = база плана = origin/Go-migration. Untracked-файлы владельца
  (.venv, __pycache__, apps/, src/, packages/, tests/compat|ipc|upgrade, .qwen-tmp-gofmt*) сохранены без
  изменений и не включаются в коммиты.
- Базовые проверки (Windows/amd64, go1.27.4): `git diff --check` чисто; `go mod verify` ok; `go vet ./...` ok;
  `go test -count=1 ./...` — все пакеты ok (49 пакетов); devcheck arch (119 рёбер, 0 нарушений), parity
  (355 строк), contracts, recovery, smoke — pass. `gofmt -l .` помечает файлы из-за CRLF рабочего дерева
  (autocrlf=true) — формат проверяет Linux CI (согласно журналу NEXT.md).
- Базовые провалы: не обнаружены (baseline зелёный).
- Стенды: Windows-ПК владельца (рабочий, сетевые изменения запрещены); целевых ВМ (Linux amd64, Windows
  с интерактивным UAC, Omarchy) в этой сессии нет — M16 и привилегированные проверки BLOCKED, подготовлены
  сценарии в tools/lab. Живые бинарники xray/sing-box на хосте отсутствуют — прогон с живым движком BLOCKED.
- R01 (простой/активная работа/отказ): замеры — M17; базовый профиль сохранён для сравнения.

## M01 · Ложный здоровый статус и зависание наблюдателя — PARTIAL (локально PASS, живые стенды BLOCKED)

Коммит: `fb2513e` (код+тесты+доки); журнал M00 — `14c048b`.

- Красный тест M01.1: `TestPathMonitorSingleTargetDataStopped` — на базе FAIL (счётчик
  вызовов критерия данных = 0, путь verified), после правки PASS. `TestPathMonitorNoTargetsBound`
  — на базе паника (nil-проба), после правки PASS. Разбор Node без probe2 с data_probe —
  `TestNodeSingleTargetWithDataProbe`.
- M01.2: одиночный и парный режимы сведены к одному правилу оценки (`pathMonitor.evaluate`);
  отсутствующая цель (nil) отличается от отрицательного ответа; при отсутствии всех целей
  nil не вызывается, состояние unknown. Подтверждённый отказ не возвращается в suspect без
  новых оснований (`TestConfirmedFailureStaysConfirmed`).
- M01.3: `context.Background()` убран из активных проб — критерий данных получает контекст
  поколения (`DataCriterionTri(ctx)`); наблюдатель работает под контекстом поколения с
  предельным временем проверки (10 с); Stop отменяет контекст немедленно (`watchCancel`);
  пробы pathquality выполняются вне mu (состояние читается без сетевого ожидания).
- M01.4: снимок свежести — `ExecutorStatus.PathMeasuredAt`, `executor.path_measured_at`,
  `executor.path_stale` (окно 15 с = 3 интервала наблюдателя); устаревшее измерение →
  `path=unknown` до нового результата; подтверждённый `unavailable` остаётся отказом
  (`TestExecutorHealthPathFreshness`). Ограничение: отпечаток текущей сети и событийная
  детекция (сон/смена адаптера) требуют платформенных хуков — не реализованы, фиксируются
  как ограничение; временная свежесть покрывает сон и зависание наблюдателя.
- M01.5: doctor — `execOK` требует `verified`; suspect/устаревшее/unknown — bad с объяснением
  и действием; отдельная проверка `network`; верхняя семантика `health.status` не изменена.
  Тесты: `TestDoctorSuspectPathNotSuccess`, `TestDoctorStalePathMeasurement`,
  `TestDoctorNetworkQualityHealthy`.
- M01.6 (H01–H03, INC-0001-A/B с живым движком): BLOCKED — нет бинарников xray/sing-box и
  целевых ВМ. Замена: unit-уровень (pathquality/pathmonitor) + существующий
  `two_target_live_test.go` (тег system && linux, гость clean). Команда для стенда:
  `go test -count=1 -v -tags system -run '^TestTwoTargetProbeTransportLive' ./internal/component`.
- Проверка: `go test ./...` ok (49 пакетов); integration ok; devcheck arch/parity/contracts/
  recovery/smoke/inc INC-0001-A,B pass; кросс-сборки windows/amd64, linux/amd64, linux/arm64 ok;
  gofmt LF чист; `git diff --check` чисто.
- Откат: revert `fb2513e`; выключенные расширенные пробы сохраняют честный unknown.

## M02 · Общая логика сеанса — PASS (чистые переходы + вызовы демоном)

- Готово в базе: чистый переход `session.DecideStart`; сценарии S01–S10; 24 пары контракта
  (`TestSessionBehavior`); ADR-022.
- depguard-правило `internal/kernel/session` — запрет net/os/syscall (StdlibForbidden) и
  адаптеров; рёбра stdlib в графе; отрицательный контроль. Коммит `73d3df2`.
- Чистые переходы Stop/Panic/Recover (`DecideStop`/`DecidePanic`/`DecideRecover`) + тесты
  с негативным контролем; демон вызывает `DecideStop` (ветки connection.stop: unknown/
  already/proceed) и `DecideRecover` (startup-сверка). Коммит `42d7607`.
- Проверка: session/daemon/depguard тесты ok; devcheck arch ok (119 рёбер, 0 нарушений).
- Осталось: `DecidePanic` — модель доступна из любого состояния (демон-поведение совпадает:
  panic не ветвится по состоянию); полная миграция всех-effects демона на намерения модели —
  не выполнялась (ADR-022-логика remains источником истины для эффектов).

## M03 · Журнал, события и восстановление — PASS (матрица отказов J01/J03)

- Готово в базе: J02 (O(1)-разделитель, склейка/карантин); судьба цепочки; сбой замены/
  синхронизации Compact; E01–E04; panic-итог.
- Добавлено: граница срока хранения ±1 с (`TestJournalCompactRetentionBoundary`); швы Sync/
  Close журнала (`closeFn`); матрица управляемых отказов точек записи с перезапуском на том
  же каталоге (`TestJournalFailureMatrix`: append-sync/append-close/compact-sync/compact-
  rename; `TestStoreFailureMatrix`; `TestJournalCloseSeamConsistency`); переход форматов и
  повтор после отката (`TestJournalFormatTransition`). Коммит `42d7607`.
- Демон-уровень OUTCOME_UNKNOWN без повторного эффекта — аудит-тесты panic/журнала (в базе).

## M04 · Контракт и реестр модулей — PARTIAL (фундамент + решатель)

- `contracts/modules/v1` (M04.2): версионированное описание модуля — строгая схема
  (schema/id/version/kind/os/arch/host_api/module_api/entry/provides/requires/conflicts/
  permissions/files), числовое сравнение версий (`CompareVersions`: 1.10 > 1.9, строковое
  исключено), канонические байты для подписи (`Canonical`), защита путей (абсолютные/выход
  из каталога/коллизии регистра Windows), пределы состава (MaxFiles/MaxTotalSize/MaxDepth/
  MaxNameLen). Тестовые векторы с негативным контролем на каждый класс отказа.
- `internal/kernel/modules` (M04.5): решатель зависимостей — детерминированный план (выбор
  совместимых манифестов, разрешение capability→поставщик, конфликты, циклы, топологический
  порядок запуска + обратный порядок остановки; проверка ОС/архитектуры/host_api). Тесты:
  порядок зависимостей, версии, платформа, конфликт, цикл, нехватка поставщика, детерминизм.
- Доверенный индекс (M04.3): `contracts/modules/v1/index.go` — подписанный ed25519 индекс
  доступных версий (ID/версия/платформа/размер/digest манифеста → издатель), формат envelope
  совпадает с `internal/update/verify`; доверенный корень (RootSet), срок действия, nonce
  (replay), издатель в корне, дубли записей, формат digest/размера; `ManifestDigest`/
  `EntryFor`/`SelectVersion` (числовая сортировка). Тестовые ключи генерируются в тестах
  (в коде нет зашитых секретов). Тесты: валидный/неизвестный издатель/битая подпись/схема/
  replay/skew/битые записи/дубли/digest/SelectVersion.
- Жизненный цикл (M04.4): `contracts/modules/v1/lifecycle.go` — состояния установки
  (absent/staged/installed/rollback_pending) и рантайма (disabled/idle/starting/ready/
  stopping/failed) разделены, таблицы переходов (`AllowedInstall`/`AllowedRuntime`),
  draining (новые вызовы отклоняются `ErrDraining`), попытки (owner/generation/deadline/
  причина; поздний вызов `ErrStaleGeneration`), контракты адаптера `Module`
  (Describe/Validate/Start/Health/Stop/Reconcile) и `OneShot` (Run/Cancel) — не смешиваются
  со старым `kernel.Module`. Тесты: пути/негатив переходы, draining, поколения, таблицы.
- Проверенный план установки (M04.4/M04.5 «интерфейс планирования»):
  `internal/kernel/modules/flow.go` — `PlanFromIndex`/`CatalogFromIndex`: доверенный
  индекс (VerifyIndex) → сверка digest предоставленных манифестов с ManifestSHA записи
  (подмена отвергается) → каталог → решатель. Тесты: валидный план (зависимость a→b),
  подмена digest, отсутствующий манифест, недоверенный индекс, фильтр платформы.
- Интерфейс выполнения (M04.4) + тестовый адаптер (M04.6, часть):
  `internal/kernel/modules/adapter.go` — `LifecycleAdapter`: draining-шлюз и учёт
  попыток (owner/generation/deadline/причина) вокруг вызовов `Module`/`OneShot`
  (Start/Stop/Run/Cancel; Describe/Validate/Health/Reconcile — чтение без попытки;
  Cancel допустим и в draining). `adapter_test.go` — управляемый тестовый модуль
  (Module+OneShot) и тесты: start/stop, draining, отказ запуска (reason=failed),
  one-shot run/cancel, не-one-shot, чтение. Замыкает «интерфейсы планирования
  (PlanFromIndex) и выполнения (LifecycleAdapter)».
- depguard: `internal/kernel/modules → contracts/modules/v1` допустимо (arch 125 рёбер, 0 нарушений).
- M04.6 установщик + CLI (без правки публичного контракта): `internal/modulestore` — локальный
  реестр модулей (установка из пакета с проверкой манифест contracts/modules/v1 + digest файлов,
  удаление, включение/отключение, список, состояние installed/disabled); CLI-группа
  `bypass-ctl modules install|list|enable|disable|remove|run|reinstall -modules-dir` (файловый
  реестр, без RPC демона; `run` запускает точку входа через modulehost, `reinstall` = remove +
  install). Тесты: реестр (установка/digest/подмена/битый манифест/переустановка/удаление/вкл-
  откл/список/Runnable) + CLI (install/list/disable/remove/reinstall/run-валидация + ошибки).
  Smoke end-to-end пройден. Вертикаль M04.6 замкнута: установить → активировать → выполнить →
  отменить/остановить (`cancel`/`stop`: фон-запуск `run -background` + pid-файл, kill процесса;
  реальный kill покрыт тестами modulehost Process.Stop) → отключить → удалить → переустановить.
  Ограничение: pid-файл доверенному процессу не проверяется (риск переиспользования pid) — для CLI.
- Осталось: транзакционная связка `updater.modules.apply/rollback` по подписанному набору
  (M08-фаза; обработчики реализованы, см. M06); ресурсные лимиты CPU/памяти запуска (M05.1,
  платформозависимы; предел времени жизни
  реализован — `-timeout` на `run`); живые стенды (M16). Публичные `modules.*` закрыты (см. M06).

## M05 · Изолированный запуск модулей — PARTIAL (запускатель готов)

- `internal/modulehost` — изолированный запуск модулей-дополнений: отдельный процесс,
  каталог и окружение (не наследуется от родителя — proxy/конфиг/плагины); запуск по
  требованию; отмена при старте (контекст до и во время spawn); graceful при отсутствующем
  модуле (`ErrModuleMissing`, основной демон не мешает); остановка без сирот (`Stop` →
  `Done` закрыт = процесс поглощён). Тесты: запуск/завершение, отсутствующий бинарник,
  неабсолютный каталог, отмена до запуска, остановка, изоляция окружения.
- Предел времени жизни процесса (M05.1, реализовано): `bypass-ctl modules run -timeout <d>`
  — синхронный запуск ограничивает время жизни процесса модуля; по превышению процесс
  останавливается (`Process.Stop`) и команда возвращает `exitRefused`. Тест
  `TestModulesCLITimeoutLinux` (только Linux, shell-скрипт `sleep 30` при `-timeout 1s` →
  остановка < 10 с); на Windows пропуск. Осталось: лимиты CPU/памяти — платформозависимы
  (Job Objects Windows / cgroups Linux), вынесены за пределы слоя; проверка «зависание не
  блокирует выключение, helper не держит повышенные привилегии» — живые стенды (M16).
  Запускатель пока не подключён к демону как рантайм-компонент (интеграция — следующий шаг).

## M06 · Публичный API модулей — PASS (каталог + updater.modules.*)

- Контракт (registry.json): +7 методов (43 всего) — `modules.list/get/plan/enable/disable`
  (core, capability `modules`) и `updater.modules.apply/rollback` (updater, transaction);
  capability `modules` добавлена в список. JSON валиден, счётчик методов в
  `contract_test.go` обновлён (36→43), `TestContractV1`/`TestAllMethodsReachable`/
  `TestUnavailableContractMethods` — pass.
- Согласованность с планом M06 (второй проход): сводка модуля отдаёт `source` (каталог
  пакета-источника) и `revision` (счётчик мутаций состояния, `modulestore`); `modules.plan` —
  `size`/`conflicts`/`permissions` по модулю + `set_version` (отпечаток набора); `modules.enable/disable`
  — опциональный `expected_revision` (расхождение → `STALE_REVISION` до записи намерения).
  `contracts/parity.tsv` — 7 строк modules.* (DONE/TESTED, devcheck parity pass, 362 строки).
  `bypass-ctl doctor` — справочная проверка каталога модулей (best-effort); `explain` —
  объяснения модульных операций и кодов отказа `MODULE_*`. Тесты: `BUSY` (отказ записи состояния),
  `STALE_REVISION`/совпавшая ревизия, `source`/`revision`, plan-поля — pass.
- Демон: `moduleStore` (`internal/modulestore`, каталог `<профиль>/modules`) подключён в
  `NewServer`; обработчики `internal/daemon/modules.go` — каталог (list/get/plan — чтение без
  запуска) и мутации enable/disable (идемпотентность по `operation_id` через журнал, конфликт
  иных отпечатков, отсутствующий модуль — INVALID_PARAMS без побочных эффектов). События
  `module.changed`/`module.failed` публикуются шиной. Статусы каталога: `ready`/`disabled`/
  `incompatible` (платформа не совпадает с хостом) / absent (get отсутствующего). Тесты
  `modules_test.go` (статусы, идемпотентность, конфликт, план без эффектов) — pass.
- `updater.modules.apply/rollback` реализованы (`internal/daemon/updater_modules.go`): apply —
  установка пакета из `kit_dir` (идемпотентность по `operation_id`, `transaction_id`, отказ при
  несовпадении ID пакета и запроса); rollback — валидация пакета до удаления (битый пакет не
  запускает деструктивную операцию) и повторная установка. Ограничение (задокументировано):
  modulestore не хранит историю версий и не привязан к подписанному набору, поэтому откат —
  восстановление пакета из `kit_dir`, а не транзакционный откат по `transaction_id`; полная
  транзакционная связка — фаза обновления (M08). Тест `TestUpdaterModulesApplyRollback` — pass.
  Реальный запуск модуля (рантайм) — слой `internal/modulehost` (M05), каталог его не вызывает.
- CLI: группа `bypass-ctl modules` — два режима: локальный `-modules-dir` (M04.6, без демона:
  install/remove/run/reinstall/cancel/stop) и RPC `-data-dir` (каталог демона через `modules.*`:
  list/get/plan/enable/disable). Тест `TestModulesCLIRPCMode` (маршрутизация/ошибки без живого
  демона); живой RPC-путь покрыт `tests/integration/modules_e2e_test.go`. docs/api.md обновлён
  (43 метода, семейство modules, capabilities, описание методов). depguard: ребро
  `daemon → modulestore` допустимо (arch 128 рёбер, 0 нарушений).
- Осталось (M06, вне доступной среды): транзакционная связка `updater.modules.*` по подписанному
  набору (история версий, digest плана — M08-фаза); живые стенды. RPC-CLI-группа каталога демона
  закрыта (`-data-dir`); живой путь `updater.modules.apply/rollback` покрыт интеграционным тестом.

## M07–M08, M10–M15 · Аудит базы (без новых правок в этом прогоне)
- M07 (адаптеры движков): `internal/component` + `external.go` — адаптер SOCKS5/TUN существует;
  прогон с живым движком BLOCKED (нет бинарников xray/sing-box на хосте). Офлайн-тесты схемы
  Node (Probe/Probe2/DataProbe) — ok.
- M08 (обновление): kit/verify/policy/transaction/recovery — в базе, тесты ok; A→B→A на диске —
  стенд владельца.
- M09 (платформа): Windows W2-дефект (LaunchHelperElevated без роли helper) — уже исправлен в
  базе (`HelperParams` включает роль, диспетчер `case "helper"`; `TestLaunchHelperElevatedParams`).
  Linux-адаптер (TUN ip link, gsettings-прокси, .desktop, служба) — в базе, офлайн-тесты ok;
  живая проверка — ВМ (M16).
- M10 (подписки/ссылки): `kernel/subscriptions` (обновление каталога, сохранение последнего при
  ошибке, лимит размера, отмена, конкурентность), `domain/links` — ok. Живые источники/сертификаты — стенд.
- M11 (маршрутизация): `domain/routes`/`domain/policy` — ok; изолированная сеть — ВМ (M16).
- M12 (метрики): `internal/observability` — ok; расширенная статистика по приложениям — вне v1.
- M13 (восстановление): `kernel/recovery` — ok; автолечение выключено (решение прогона).
- M14 (replay): `devcheck inc` + `kernel/replay_test.go` — ok; INC-0001-A/B pass в этом прогоне.
- M15 (сборка): `cmd/pack`, packaging — ok; манифесты комплектов core-only/minimal-linux/
  desktop-windows/expanded/headless — добавлены в этом прогоне (см. ниже).

## M15 · Манифесты комплектов поставки — PASS (состав и отказ)

- `cmd/pack -kit`: комплекты core-only, minimal-linux, desktop-windows, expanded, headless —
  точный состав (невыбранные бинарники, DLL и файлы данных не входят); явный отказ linux-
  комплекта на Windows-хосте и при отсутствующем движке; справка доступных комплектов.
  Тесты: `TestPackCoreOnlyKit`, `TestPackDesktopWindowsKit`, `TestPackKitPlatformRefusal`,
  `TestPackMissingEngine`, `TestPackUnknownKit`. Коммит `a20fd4e`.
- Осталось: сравнение размера комплектов с базой (требует сборки базы — зафиксировано в M17);
  чистая установка/обновление/перенос на целевых ОС — ВМ (M16).

## M16 · Аварийные испытания на стендах — BLOCKED (сценарии подготовлены)

Нет целевых ВМ (Linux amd64 с постоянным диском, Windows amd64 с интерактивным UAC, Omarchy).
Бинарники движков скачаны и сверены (см. «Бинарники движков» ниже) — блокер «нет бинарников»
снят; для живых сетевых испытаний по-прежнему нужна ВМ со снимком. Готовые сценарии и команды:

- Wintun live (Windows ВМ): `pwsh -File tools/lab/live-wintun.ps1` (workflow wintun-live.yml).
- Omarchy: `bash tools/lab/omarchy.sh selftest` (стенд владельца).
- Windows selftest: `pwsh -File tools/lab/windows.ps1 selftest`.
- Живой движок (SOCKS-путь): `go test -count=1 -v -tags system -run '^TestTwoTargetProbeTransportLive' ./internal/component`
  (после установки бинарников xray/sing-box через `tools/lab/get-components.ps1`).
- Матрица отказов M16.3 (обрыв процесса/демона/ВМ, UAC, заблокированный файл) — сценарии в
  `tests/system` (тег system) и `internal/daemon` аудит-тесты; запуск на ВМ со снимком.
- Предварительная диагностика перед прогоном: `go version`, `go env GOOS GOARCH`,
  `git rev-parse HEAD`, `go test -count=1 ./...`, `go run ./cmd/devcheck arch`.

## M17 · Производительность и экономия ресурсов R01 — PASS (доступная часть)

Условия: Windows/amd64, go1.27.4, 16 CPU, рабочий хост (сетевые изменения не вносились).

- Простой (сокращённый прогон: 120 с × 1 вместо 10 мин × 3 — отклонение зафиксировано):
  CPU ~0.03 с за 120 с (простой), рабочая память 52.4 MB стабильна (роста нет), потоки 8–9,
  дескрипторы 140 — фоновых обращений и утечек не обнаружено.
- Циклы Start/Stop ×100 через реальный демон+IPC (тег perf, `BYPASS_PERF_CYCLES=100`,
  SHA 42d7607): start p50=45.5 мс p95=48.4 мс p99=49.1 мс; stop p50=18.2 мс p95=20.5 мс
  p99=22.5 мс.
- Сравнение с базой 62df085c (одинаковые условия, ×20, worktree): база start p50=45.0 мс
  p95=48.5 мс, stop p50=17.0 мс p95=18.5 мс; текущий start p50=44.9 мс p95=47.9 мс,
  stop p50=16.6 мс p95=18.0 мс — регрессии от изменений M01/M02/M03/M15 нет.
- Активное соединение с живым движком, зависание/деградация с движком, 2-часовой soak —
  BLOCKED (нет движка/стенда): `BYPASS_SOAK_DURATION=2h go test -tags soak -count=1 -timeout 150m -run '^TestSoakQR15$' ./tests/system`.

## M18 · Итоговая проверка — PASS (документация)

- `docs/progress/FINAL-ACCEPTANCE.md`: итог по этапам, маппинг INV-001…INV-022 на тесты,
  решение о выпуске по уровням, остаточные ограничения, откат.
- README/api.md обновлены в M01 (свежесть пути, doctor network); матрицы CAPABILITIES/READINESS/
  NEXT не переписывались (содержание предыдущих циклов сохранено; новый прогон — в FINAL-RUN).
- Финальная проверка прогона: unit ./... ok, integration ok, devcheck arch/parity/inc A/B —
  см. вывод в журнале прогона (коммит FINAL-ACCEPTANCE).

## Бинарники движков (скачаны в этом прогоне, вне Git)

Скачаны штатным скриптом `tools/lab/get-components.ps1` (сверка SHA-256 архива) в `bin/`
(каталог gitignore, вход сборки — в Git не входят):

- `xray.exe` — Xray 26.11.9 (windows/amd64), SHA-256 `1ca7a2cf…CC3185` = карта `digests`
  (`internal/component/process.go`) — `component.Start` примет.
- `sing-box.exe` — sing-box 1.14.9 (windows/amd64), SHA-256 `3b05bed4…FF9B2C` = карта `digests`.
- `wintun.dll` — уже был в `bin/`, подпись Authenticode Valid (WireGuard LLC).

Проверка исполняемости: `xray version` / `sing-box version` — версии совпадают со скриптом.
Интеграция с упаковкой: реальный комплект `desktop-windows` собран (`pack -kit desktop-windows`,
58 MB, xray.exe в составе). Живые сетевые испытания (SOCKS-путь, H01–H03, активное соединение)
по-прежнему требуют ВМ со снимком и реального узла — план ограничивает сетевые изменения ВМ.

## Следующее действие

- Закрыто в этом прогоне: M00, M01 (локально), M02 (чистые переходы + вызовы), M03 (матрица
  J01/J03), M15 (комплекты), M17 (доступная часть + сравнение с базой), M18 (документы);
  модульная вертикаль M04 (фундамент/решатель/индекс/жизненный цикл) + M04.6 (установщик/CLI) +
  M05 (запускатель, предел времени `-timeout`) + M06 (публичные `modules.*` + `updater.modules.*`).
- Осталось (требует среды/решения владельца): живые движки и ВМ (M16, H01–H03 live, активное
  соединение и soak R01), транзакционная связка `updater.modules.*` по подписанному набору
  (M08-фаза), полная миграция эффектов демона на
  намерения модели (M02), `-race` (Linux CI).
- Последний коммит: (см. git log). Незакоммиченных файлов нет.