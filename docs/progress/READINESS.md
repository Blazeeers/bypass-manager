# Матрица готовности ядра (29 методов IPC v1)

После аудита 8f90865. Таблица описывает обработчики. Перенос рабочих профилей заблокирован до [повторной приёмки](CORE-ACCEPTANCE.md).

Легенда: **Исполняется** — обработчик подключён и протестирован;
**FEATURE_UNAVAILABLE** — метод возвращается отказом до адаптера (фаза H/VM).

| Метод | Статус | Тесты | ОС |
|---|---|---|---|
| core.hello | Исполняется | TestDaemonEndToEnd; TestHandleHelloToken; TestHandleHelloApiIncompatible; TestHelloCapabilitiesReadiness | linux;windows (CI) |
| core.health | Исполняется | TestDaemonEndToEnd; TestHandleHealthAndState | linux;windows (CI) |
| state.get | Исполняется | TestDaemonEndToEnd; TestDaemonStorageComposition; TestResumeFromSnapshot | linux;windows (CI) |
| jobs.list | Исполняется | TestDaemonEndToEnd; TestExecutionMapGap | linux;windows (CI) |
| jobs.get | Исполняется | TestChecksRunSeparateClientProcess; TestJobSurvivesClientClose | linux;windows (CI) |
| jobs.cancel | Исполняется | TestCancelOperationReplay; TestIncompleteCancellationDoesNotRepeat | linux;windows (CI) |
| operations.get | Исполняется | TestCancelOperationReplay; TestDaemonEndToEnd | linux;windows (CI) |
| events.subscribe | Исполняется | TestDaemonEventChannel; TestDaemonEventResync; TestJobEventsTwoClients; TestSlowReaderDisconnected | linux;windows (CI) |
| checks.run | Исполняется | TestChecksRunEndToEnd; TestChecksRunReplay; TestChecksRunConcurrentSameKey; TestChecksRunEvents; TestChecksRunSeparateClientProcess | linux;windows (CI) |
| settings.get | Исполняется | TestSettingsGetPatch; TestSettingsGetKeys | linux;windows (CI) |
| settings.patch | Исполняется | TestSettingsGetPatch | linux;windows (CI) |
| profiles.list | Исполняется | TestProfilesListApply | linux;windows (CI) |
| profiles.apply | Исполняется | TestProfilesListApply | linux;windows (CI) |
| connection.nodes | Исполняется | TestConnectionNodesSelect | linux;windows (CI) |
| connection.select | Исполняется | TestConnectionNodesSelect | linux;windows (CI) |
| connection.start | Исполняется | TestConnectionLifecycle; TestConnectionStartExecutorNotReady | linux;windows (CI) |
| connection.stop | Исполняется | TestConnectionLifecycle | linux;windows (CI) |
| connection.restart | Исполняется | TestConnectionLifecycle | linux;windows (CI) |
| panic.disable_all | Исполняется | TestPanicDisableAll | linux;windows (CI) |
| updater.hello | Исполняется | TestUpdaterHandshake, TestUpdaterAPI | linux;windows (CI) |
| updater.status | Исполняется | TestUpdaterAPI | linux;windows (CI) |
| updater.check | Локальные метаданные | TestLocalUpdateCheck | linux;windows (CI) |
| updater.policy.get | Исполняется | TestUpdaterAPI | linux;windows (CI) |
| updater.policy.set | Исполняется | TestUpdaterAPI | linux;windows (CI) |
| core.prepare_update | Исполняется | TestUpdateTransaction | linux;windows (CI) |
| core.abort_update | Исполняется | TestUpdateTransaction | linux;windows (CI) |
| core.commit_update | Исполняется | TestUpdateTransaction | linux;windows (CI) |
| updater.install | FEATURE_UNAVAILABLE | симуляция: TestUpdaterInstallAndReplay; реальная подмена — адаптер фазы H и VM | BLOCKED (нет VM) |
| updater.rollback | FEATURE_UNAVAILABLE | симуляция: TestUpdaterRollback; реальная подмена — адаптер фазы H и VM | BLOCKED (нет VM) |

Платформенные адаптеры (H02/H03) и системный набор (H06): BLOCKED — нет VM;
контракт с симулятором проверен (internal/platform/contract_test.go).