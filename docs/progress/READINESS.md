# Матрица готовности ядра (34 метода IPC v1)

База — `8d5e41468161d25775648728820688f1df53995c` (Go-migration), пересчёт 2026-12-15 в цикле [QWEN4-FINISH](QWEN4-FINISH.md). Таблица описывает фактические пути методов: схема (contracts/ipc/v1/registry.json) → реестр (internal/daemon/registry.go) → валидатор схемы → обработчик (internal/daemon) → исполнитель (очередь/журнал/worker/надзор) → наблюдаемый эффект. Перенос рабочих профилей заблокирован до [повторной приёмки](CORE-ACCEPTANCE.md).

> **Обновление аудита 20474fe (16.12.2026, [QWEN-RECOVERY.md](QWEN-RECOVERY.md)):**
> updater.install/rollback — фаза H реализована (kit.Coordinator: единый путь
> IPC+CLI, журнал намерения до эффекта, идемпотентность/конфликт по
> operation_id, резерв проверяется до переключения); connection.start/stop/
> restart и core.health — R04/R05 (отказ без ложного running при узле без
> адреса, видимость выхода исполнителя, типизированный итог остановки,
> гашение engine в Server.Stop). system.elevated (35-й метод, W2) — R07/R08
> (роль helper первой, типизированные фазы, владение wintun); строка в матрицу
> не внесена (матрица 34 методов до W2). Все шесть регрессионных сценариев
> аудита PASS.

Легенда: **Исполняется** — обработчик подключён и протестирован;
**FEATURE_UNAVAILABLE** — метод возвращается отказом до адаптера (фаза H/VM).

## Методы

| Метод | Статус | ОС | Зависимости | Тесты | Наблюдение | Ограничение | ID работы |
|---|---|---|---|---|---|---|---|
| core.hello | Исполняется | linux;windows (CI) | токен TCP, реестр методов | TestDaemonEndToEnd; TestHandleHelloToken; TestHandleHelloApiIncompatible; TestHelloCapabilitiesReadiness | ответ hello: версии, capabilities, instance_id | capabilities connection.control/panic снимаются при готовности надзора | F1-05 |
| core.health | Исполняется | linux;windows (CI) | storage.Store, supervisor, workerGen | TestDaemonEndToEnd; TestHandleHealthAndState; TestEmptyProfileHasNoFalseSession; TestHealthShowsDegradedSessionWhenWorkerDown; TestReadinessKindsAndValidProfileStart; TestAuditEngineExited | readiness.api/storage/worker/diagnostics_worker/config/session; session {state,generation,observation,reason?}; config_missing; сеанс running при мёртвом исполнителе показывается degraded с причиной (R04) | readiness.worker не доказывает сетевой сеанс; running без живого worker показывается degraded | DS4-01, R04 |
| state.get | Исполняется | linux;windows (CI) | bus.LatestSeq до store.Load | TestDaemonEndToEnd; TestDaemonStorageComposition; TestResumeFromSnapshot | снимок: revision, data (маскирование), event_seq | повторная доставка события возможна при совпадении чтения и изменения | F1-05 |
| jobs.list | Исполняется | linux;windows (CI) | jobs.Queue (лимит 32, класс checks 8) | TestDaemonEndToEnd; TestExecutionMapGap | список заданий с фильтрами state/limit | история терминальных заданий 128 | F1-03 |
| jobs.get | Исполняется | linux;windows (CI) | jobs.Queue.Get | TestChecksRunSeparateClientProcess; TestJobSurvivesClientClose | состояние и результат задания | job_id привязан к instance_id | F1-03 |
| jobs.cancel | Исполняется | linux;windows (CI) | журнал намерения → Queue.Cancel | TestCancelOperationReplay; TestIncompleteCancellationDoesNotRepeat | журнал: pending → completed/conflict | намерение без итога → OUTCOME_UNKNOWN при повторе | F1-03 |
| operations.get | Исполняется | linux;windows (CI) | storage.Journal.FindOperation | TestCancelOperationReplay; TestDaemonEndToEnd | status/result/method по operation_id | журнал пополняется отменами и запусками checks.run | F1-02 |
| events.subscribe | Исполняется | linux;windows (CI) | kernel.Bus, канал events | TestDaemonEventChannel; TestDaemonEventResync; TestJobEventsTwoClients; TestSlowReaderDisconnected | accepted → догонка → стрим | переполнение очереди 256 → разрыв; чужой instance_id → RESYNC_REQUIRED | F1-05 |
| checks.run | Исполняется | linux;windows (CI) | SubmitPrepared → worker.Runner (одноразовый процесс) | TestChecksRunEndToEnd; TestChecksRunReplay; TestChecksRunConcurrentSameKey; TestChecksRunEvents; TestChecksRunSeparateClientProcess | job_id в очереди; probe с лимитом 5 s на цель | исполнитель — одноразовый Runner (ADR-017), не долгоживущий worker | F4-01 |
| settings.get | Исполняется | linux;windows (CI) | store.Load, маскирование | TestSettingsGetPatch; TestSettingsGetKeys; TestAuditPublicData | ключи mode/api_key/profiles/catalog | служебные поля не отдаются | F1-04 |
| settings.patch | Исполняется | linux;windows (CI) | ревизия + журнал + Store.Save | TestSettingsGetPatch; TestAuditPolicy; TestAuditBusy | новая ревизия, идемпотентность по operation_id | patch не логируется; блокируется при активной транзакции обновления | F1-01 |
| profiles.list | Исполняется | linux;windows (CI) | store.Load | TestProfilesListApply | профили + config_rev + active_profile | маскирование DTO | F2-05 |
| profiles.apply | Исполняется | linux;windows (CI) | профиль в списке + validateProfileCandidate + Store.Save + журнал + pending_profile | TestProfilesListApply; TestProfilesApplyValidationRefusesInvalidCandidate; TestProfilesApplyMissingCatalog; TestProfilesApplyDeferredWhileRunning | выбор сохранён только после проверки (mode/catalog/active_node); при активном сеансе deferred=true, pending_profile виден в state.get, применяется при старте/перезапуске | проверка ограничена полями состояния ядра (mode, каталог, узлы); ссылки/правила/формат domain/config ещё не связаны с состоянием | DS2-02 |
| connection.nodes | Исполняется | linux;windows (CI) | store.Load (catalog) | TestConnectionNodesSelect | узлы + catalog_rev + config_rev | каталог задаётся патчем настроек, сборщик не подключён | F2-06 |
| connection.select | Исполняется | linux;windows (CI) | две ревизии + журнал + Store.Save + applied/pending node | TestConnectionNodesSelect; TestConnectionSelectStaleRevisionsSeparate; TestCatalogRenameNotSwitch; TestNodeSwitchDeferredWhileRunning; TestNodeSwitchPendingGoneBeforeRestart | active_node (выбор), applied_node (применён), pending_node (отложен при активном сеансе); deferred в ответе | реальная замена сетевого исполнителя/контрольный сервис не подключены (DS4-03); auto/manual группы N09 не входят в выбор узла | DS2-03 |
| connection.start | Исполняется | linux;windows (CI) | supervisorReady + валидный профиль + workerGen + журнал + Store.Save | TestConnectionLifecycle; TestConnectionStartExecutorNotReady; TestEmptyProfileHasNoFalseSession; TestConnectionStartRequiresCompleteConfig; TestReadinessKindsAndValidProfileStart; TestAuditNoEndpoint; TestAuditEndpointMissingThenFixed | starting(generation+1) → running(observation=supervisor_worker); пустой профиль → BUSY + missing без изменения ревизии; degraded при неподтверждённой готовности; узел без адреса при подключённом исполнителе → отказ до эффекта (R04) | запись состояния и подтверждение worker; реального сетевого подключения нет (DS4-02) | DS4-01, R04 |
| connection.stop | Исполняется | linux;windows (CI) | журнал + Store.Save | TestConnectionLifecycle; TestReadinessKindsAndValidProfileStart; TestAuditStopTimeout | stopping → stopped; generation сохраняется; observation=client_stop; неопределённый итог исполнителя → stopping→degraded + OUTCOME_UNKNOWN, маркер владельца сохранён (R05) | повтор безопасен (already); останавливает сеанс, не надзор | DS4-01, R05 |
| connection.restart | Исполняется | linux;windows (CI) | валидный профиль + supervisor.Restart + новое поколение workerGen + Store.Save | TestConnectionLifecycle; TestReadinessKindsAndValidProfileStart; TestExecutorStopWaitsAndRestartSingleGenerationQR07 | новый worker (наблюдённый Ready нового поколения) + running, generation растёт; при неподтверждённом выходе прежнего поколения новое не запускается (R05) | готовность исполнителя — надзор running и наблюдённый Ready | DS4-01, R05 |
| panic.disable_all | Исполняется | linux;windows (CI) | supervisor.Halt + jobs.Queue.Cancel + Store.Save + журнал | TestPanicDisableAll; TestPanicListsAndPreservesForeignState; TestPanicFromTransitionalState; TestPanicUncertainThenRepeatNewID | supervisor=halted, session=stopped, panic_disabled=true, completed/skipped/uncertain/failed | доступна в переходах и обслуживании; чужие поля состояния не меняются; неопределённый итог worker → OUTCOME_UNKNOWN | DS4-04 |
| transfer.analyze | Исполняется | linux;windows (CI) | transfer.Decode + PublicSetting | TestTransferIPCRoundTrip | format/settings_keys/routes/bytes/sha256; состояние и файл не меняются | только чтение локального файла; секреты в маршрутах отклоняются | DS1-02 |
| transfer.export | Исполняется | linux;windows (CI) | fs.Export (atomicWrite) + журнал | TestTransferIPCRoundTrip | атомарный файл переноса; api_key/секреты не попадают в безопасный экспорт | секреты маршрутов только include_secrets=true | DS1-01 |
| transfer.import | Исполняется | linux;windows (CI) | fs.Import (Store.Update под operationMu) + журнал | TestTransferIPCRoundTrip; fs: TestReview, TestImportIntegrity, TestImportTwoWriters | backup+manifest до активации; STALE_REVISION/VERIFY_FAILED до записи; повтор того же ID — исторический ответ | повторный импорт тем же файлом под новым ID создаёт новую ревизию (идемпотентность по operation_id) | DS1-03 |
| transfer.restore | Исполняется | linux;windows (CI) | fs.Restore + журнал | TestTransferIPCRoundTrip | возврат к резерву новой ревизией; конфликт изменённых данных — отказ | чужие файлы вне каталога операции не читаются | DS1-05 |
| catalog.update | Исполняется | linux;windows (CI) | jobs.Queue + строгий разбор источника + Store.Update | TestCatalogUpdateSuccessAndPersistence; TestCatalogUpdateValidationKeepsOld; TestCatalogUpdateStaleAndConcurrency; TestCatalogUpdateClearsRemovedActiveNode; TestCatalogUpdateCancelAndTimeout | job_id, результат задания catalog_rev/config_rev/nodes_count/active_node_cleared; прежний каталог сохраняется при ошибке/отмене/тайм-ауте | отдельного subcommand в bypass-ctl нет (через SDK/общий вызов); источник — локальный файл; чувствительные адреса в тексте ошибок не отражаются | DS2-01 |
| updater.hello | Исполняется | linux;windows (CI) | токен, CapabilitiesFor(updater) | TestUpdaterHandshake; TestUpdaterAPI | версии и возможности обновлятора | отдельный endpoint <профиль>/updater/endpoint.json | F5-01 |
| updater.status | Исполняется | linux;windows (CI) | install.Journal + scheduler | TestUpdaterAPI | phase/install_id/version, last_check | статусы относятся к текущему процессу | F5-01 |
| updater.check | Локальные метаданные | linux;windows (CI) | verify.LocalMetadata (updates/metadata.json, root.json) | TestLocalUpdateCheck | checked + version либо перенос без фиксации времени | источник только локальный; сетевой адаптер — фаза H | F5-08 |
| updater.policy.get | Исполняется | linux;windows (CI) | updater/policy/state.json | TestUpdaterAPI | mode/interval_hours/active_session_only | повреждённая политика → InternalError | F5-08 |
| updater.policy.set | Исполняется | linux;windows (CI) | policyStore.Save | TestUpdaterAPI | новая политика + scheduler | mode manual/auto, интервал целые часы | F5-08 |
| core.prepare_update | Исполняется | linux;windows (CI) | update_transaction в state.Data | TestUpdateTransaction | status=pending блокирует мутации | сеанс не прерывается без allow_interrupt-согласования | F5-04 |
| core.abort_update | Исполняется | linux;windows (CI) | update_transaction | TestUpdateTransaction | status=aborted, транзакция снята | повтор завершившейся → already | F5-04 |
| core.commit_update | Исполняется | linux;windows (CI) | update_transaction → update_history (128) | TestUpdateTransaction | status=committed | чужая транзакция → UPDATE_IN_PROGRESS | F5-04 |
| updater.install | Исполняется | linux;windows | kit.Coordinator (journal→backup→switch→verify→commit) | TestAuditRollback/repeat+partial; TestCoordinator*; TestUpdaterInstallIntentConflictIPC; TestPhaseHInstallRollback (CLI) | журнал намерения до эффекта; повтор — сохранённый результат; конфликт намерения — OPERATION_CONFLICT | quiesce: демон/обновлятор остановлены до вызова; реальный A→B→A на стенде — R09 | R02/R03 |
| updater.rollback | Исполняется | linux;windows | kit.Coordinator.Rollback (проверка резерва до переключения) | TestAuditRollback/partial+permissions; TestCoordinatorRollbackRefusesIncompleteBackup | отказ при неполном резерве до замены; копирование с сохранением прав | восстановление настоящей установки на стенде — R09 | R02/R03 |

Платформенные адаптеры (F3-02…F3-06): BLOCKED — нет VM; контракт с симулятором проверен (internal/platform/contract_test.go).

## Функции, доступные только пакетным тестам (нет входа из CLI/API)

| Пакет | Что делает | Почему не видно снаружи | ID работы |
|---|---|---|---|
| internal/kernel/transfer | экспорт/импорт настроек, мастер переноса | импортируется только своими тестами | F2-03, F2-05 |
| internal/kernel/subscriptions | разбор ссылок подписок, сборка каталога | импортируется только своими тестами | F2-06 |
| internal/migration | преобразование старых ключей | вход только в tests/system (TestHosted/Recovery, синтетические ключи в памяти) | F2-01…F2-04 |
| internal/domain/policy | правила health/panic/updates/versions | импортируется только своими тестами | F4-05 |
| internal/kernel/leases | lease владения ресурсом | импортируется только своими тестами | F3-06 |
| internal/kernel/reconcile | согласование фактического состояния | импортируется только своими тестами | F3-06, F4-04 |
| internal/kernel/recovery | план восстановления после перезапуска | вход только в tests/integration и devcheck; демон при старте не использует | F1-02, F4-06 |
| internal/platform/{linux,windows} | порты ОС через инъектируемый Backend | демон не импортирует (depguard); продакшн-бэкенды ОС не подключены | F3-04, F3-05 |
| internal/update/install | фазы установки, журнал, блокировка | CLI только -simulate; реальные действия — адаптеры фазы H | F5-05 |

## Точки входа CLI (cmd/bypass-ctl)

Покрыты: `status` (core.hello+core.health), `check` (checks.run), `jobs`/`job`/`cancel` (jobs.*), `operation` (operations.get), `version`. Без CLI-входа (доступны через SDK/internal/client и будущие GUI): state.get, events.subscribe, settings.*, profiles.*, connection.*, panic.disable_all, updater.*, core.prepare/abort/commit_update. Это согласовано с контрактом: GUI-клиенты работают через публичный API, а не через CLI.

## Расхождения с матрицей parity (зафиксированы, пересборка — F2-07)

- 21 строка ipc-method со статусом NOT_STARTED/NOT_TESTED (settings, profiles, connection, checks, panic, updater, транзакции) против фактической реализации и тестов из таблицы выше. Матрица отражает состояние на момент Q4-G01 и не пересобиралась после 2de4190.
- devcheck parity на базе 8d5e414: 355 строк — DONE 9, IN_PROGRESS 9, NOT_STARTED 337. Совпадение структуры таблицы не подтверждает совместимость.
- Прежние отметки Q4-* в tasks.tsv сохранены как история; перепроверка идёт карточками F без изменения смысла Q4-ID.