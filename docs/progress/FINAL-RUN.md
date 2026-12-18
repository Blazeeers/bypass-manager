# FINAL-RUN · журнал полного цикла M00–M18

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

## M02 · Общая логика сеанса — PARTIAL

- Готово в базе: чистый переход `session.DecideStart` (снимок+команда/наблюдение → состояние,
  намерения, код ответа); демон делегирует коды причин (`sessionFailureCode`); сценарии S01–S10
  (`session_start_scenarios_test.go`, двойной прогон модель+демон); 24 пары контракта
  (`TestSessionBehavior`); ADR-022 (точка принятия Stop, отмена/фиксация под `sessionMu`).
- Сделано в этом прогоне: depguard-правило `internal/kernel/session` — запрет net/os/syscall
  (StdlibForbidden) и адаптеров (storage/component/engine/helper/observability); рёбра stdlib
  в графе depguard; отрицательный контроль (`TestCheckEdges_SessionStdlibForbidden`); devcheck
  arch считает только рёбра проекта (119 рёбер, 0 нарушений). Коммит `73d3df2`.
- Осталось: миграция рабочих веток Restart/Stop/panic/recovery демона на чистые переходы
  (сейчас логика в `connection.go`/`server.go` по ADR-022; модель покрывает Start). Требует
  сравнения решений на 24 парах без вторых системных эффектов — многодневная задача, в этом
  прогоне не выполнялась. Полного копирования логики в симулятор не допускаем: демон — источник истины.

## M03 · Журнал, события и восстановление — PARTIAL (покрытие подтверждено)

- Готово в базе: J02 (O(1)-разделитель, склейка/карантин, `TestRecheckNoLF*`); судьба цепочки
  по operation_id (`TestAuditJournalChainFate`); сбой замены/синхронизации Compact и повтор
  (`TestAuditJournalCompactFailure`); оборванный хвост/середина (`TestAuditJournalTruncatedTail`,
  `TestJournalBrokenLine`); E01–E04 события (PR 08, `events_test.go`, crash-кейс с настоящим
  дочерним процессом); panic-итог (`TestPanicUncertainThenRepeatNewID`).
- Сделано в этом прогоне: граница срока хранения ±1 с (`TestJournalCompactRetentionBoundary`).
- Осталось: J01 — управляемые отказы на каждой точке записи (намерение/состояние/итог/Sync/Close/
  замена) с перезапуском на том же каталоге: частично покрыто panic-аудитами; полный matrix
  отказов по точкам — отдельная задача. J03 — переход форматов и повтор после отката на копии:
  копия каталога проверяется в `TestAuditJournalCompactFailure`; полный matrix — задача.

## M04–M08, M10–M15 · Аудит базы (без новых правок в этом прогоне)

- M04/M05/M06 (контракт модулей, изоляция, API modules.*): в базе нет `contracts/modules/v1` и
  реестра устанавливаемых модулей — отдельная крупная работа, в этом прогоне не выполнялась.
  Текущий реестр возможностей — `internal/kernel/{registry,capabilities}.go`, 36 методов API.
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
  desktop-windows/expanded/headless — в базе не найдены, отдельная работа.

## M16 · Аварийные испытания на стендах — BLOCKED (сценарии подготовлены)

Нет целевых ВМ (Linux amd64 с постоянным диском, Windows amd64 с интерактивным UAC, Omarchy)
и бинарников движков. Готовые сценарии и команды:

- Wintun live (Windows ВМ): `pwsh -File tools/lab/live-wintun.ps1` (workflow wintun-live.yml).
- Omarchy: `bash tools/lab/omarchy.sh selftest` (стенд владельца).
- Windows selftest: `pwsh -File tools/lab/windows.ps1 selftest`.
- Живой движок (SOCKS-путь): `go test -count=1 -v -tags system -run '^TestTwoTargetProbeTransportLive' ./internal/component`
  (после установки бинарников xray/sing-box через `tools/lab/get-components.ps1`).
- Матрица отказов M16.3 (обрыв процесса/демона/ВМ, UAC, заблокированный файл) — сценарии в
  `tests/system` (тег system) и `internal/daemon` аудит-тесты; запуск на ВМ со снимком.
- Предварительная диагностика перед прогоном: `go version`, `go env GOOS GOARCH`,
  `git rev-parse HEAD`, `go test -count=1 ./...`, `go run ./cmd/devcheck arch`.

## M17 · Производительность и экономия ресурсов R01 — PARTIAL (краткий прогон на хосте)

Условия: Windows/amd64, go1.27.4, 16 CPU, SHA 73d3df2, без race, рабочий хост (сетевые
изменения не вносились).

- Простой (сокращённый прогон: 120 с × 1 вместо 10 мин × 3 — отклонение зафиксировано):
  CPU ~0.03 с за 120 с (простой), рабочая память 52.4 MB стабильна (роста нет), потоки 8–9,
  дескрипторы 140 — фоновых обращений и утечек не обнаружено.
- Циклы Start/Stop ×20 через реальный демон+IPC (тег perf): start p50=44.9 мс p95=47.9 мс;
  stop p50=16.6 мс p95=18.0 мс. Совпадает с базой предыдущего цикла (44.9/17.0) — регрессии
  от изменений M01/M02 нет. 100 циклов — не выполнялось (время прогона); команда:
  `go test -tags perf -count=1 -run '^TestPerfStartStopLatency$' ./tests/system`.
- Активное соединение, зависание/деградация с живым движком, 2-часовой soak — BLOCKED
  (нет движка/стенда): `BYPASS_SOAK_DURATION=2h go test -tags soak -count=1 -timeout 150m -run '^TestSoakQR15$' ./tests/system`.
- Сравнение с базой 62df085 (одинаковые условия) — не выполнялось: замеры только текущего SHA.

## M18 · Итоговая проверка — PASS (документация)

- `docs/progress/FINAL-ACCEPTANCE.md`: итог по этапам, маппинг INV-001…INV-022 на тесты,
  решение о выпуске по уровням, остаточные ограничения, откат.
- README/api.md обновлены в M01 (свежесть пути, doctor network); матрицы CAPABILITIES/READINESS/
  NEXT не переписывались (содержание предыдущих циклов сохранено; новый прогон — в FINAL-RUN).
- Финальная проверка прогона: unit ./... ok, integration ok, devcheck arch/parity/inc A/B —
  см. вывод в журнале прогона (коммит FINAL-ACCEPTANCE).

## Следующее действие

- Осталось для полного закрытия: M04–M06 (модульный контракт/реестр/API), миграция Stop/panic/
  recovery на чистые переходы (M02), живые стенды (M16), полные R01 (M17), манифесты комплектов
  (M15). Последний коммит: см. final-run.json. Незакоммиченных файлов нет.