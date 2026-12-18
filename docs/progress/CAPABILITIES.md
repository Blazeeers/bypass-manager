# Матрица возможностей: ОС × архитектура × режим

Документ описывает, что реально проверено и чем подтверждено. Дата локальной
проверки — 18.12.2026, ветка `Go-migration`. Ссылки на workflow (`Go CI`,
`Process tests`, `wintun-live`) означают настроенные задания CI; прогоны на
конкретном новом SHA в этом документе не выдумываются и не прикладываются.

Легенда статусов:

- **проверено CI** — шаг/тест входит в workflow или группу devcheck; при
  наличии CI-артефакта конкретного SHA указывайте его отдельно;
- **проверено локально** — локальный прогон 18.12.2026 в ветке `Go-migration`;
- **офлайн/симуляция** — unit/integration с внедрёнными зависимостями, без
  реального ОС-эффекта;
- **не проверено/стенд** — требует отдельной VM/стенда, UAC или ручного
  подтверждения владельца;
- **не поддерживается** — явный отказ или отсутствие сборки/рантайма.

Проверка структуры `devcheck parity` не равна прохождению сценариев: она
контролирует формат и согласованность матрицы `contracts/parity.tsv`.

## ОС и архитектура

| ОС / архитектура | Режим | Статус | Доказательство | Ограничения |
|---|---|---|---|---|
| Linux amd64 | Демон, CLI, IPC API | проверено локально + CI-конфигурация | локально 18.12.2026: `go test ./...`, `go test -race -tags integration ./...`, `go test -tags integration ./tests/integration`; Go CI (`ubuntu-latest`), Process tests (`ubuntu-latest`, `TestHosted` Lifecycle/Recovery/Updater/Load/Resilience) | внешний сетевой компонент и реальные системные изменения проверяются отдельно (см. строки ниже) |
| Linux amd64 | Diagnostics / `checks.run` | проверено локально + CI-конфигурация | unit/integration тесты `checks.run`, Process tests `TestHosted` | исполнитель — одноразовый worker-процесс; не долгоживущий демон |
| Linux amd64 | Внешние Xray/sing-box, локальный SOCKS5 | проверено CI (workflow; новый SHA отдельно не приложен) | `tests/integration/TestExternalComponents` с тегами `integration components` в job `linux` workflow `wintun-live.yml` | нужны скачанные amd64-бинарники и проверка SHA-256; workflow запускается на push `Go-migration` и вручную |
| Linux amd64 | Системные изменения через API | офлайн/симуляция | Linux-адаптер читает состояние в `core.health` (system_proxy/autostart/tun/service); `system.elevated` → `FEATURE_UNAVAILABLE` | реальные изменения выполняются через контроллер QR02/стенд (`tools/lab/`), не демоном напрямую |
| Linux amd64 | Windows TUN | не поддерживается | Windows-only Wintun/helper | на Linux `system.elevated` отклоняется `FEATURE_UNAVAILABLE`, TUN недоступен |
| Linux arm64 | Сборка | проверено локально + CI-конфигурация | `GOOS=linux GOARCH=arm64 go build ./...` в шаге «Кросс-сборка linux/arm64» `go-ci.yml`; локально 18.12.2026 | только сборка |
| Linux arm64 | Рантайм движков/SOCKS5/TUN | не поддерживается | `internal/component.startForArch` отклоняет `goarch != "amd64"`; тесты `TestRejectUnknownBinary` и `TestRejectUnsupportedArch` детерминированы на любой архитектуре хоста | runtime-прогонов на arm64 нет |
| Windows amd64 | Демон, CLI, IPC API | CI-конфигурация (Go CI + Process tests) | Go CI `windows-latest`; Process tests `windows-latest`, `TestHosted` (Lifecycle/Recovery/Updater/Load/Resilience) | реальный UAC и системные адаптеры — отдельный стенд |
| Windows amd64 | Внешние Xray/sing-box, SOCKS5 и TUN | проверено CI (workflow); UAC/перезагрузка — стенд | job `driver` workflow `wintun-live.yml`: `live-wintun.ps1`, `TestExternalComponents` с `BM_LIVE_TUN=1`, проверка маршрута по умолчанию и удаления тестовых маршрутов | интерактивный UAC, перезагрузка и реальные VPN/подписки не покрыты CI; workflow запускается на push `Go-migration` и вручную |
| Windows amd64 | System proxy / autostart (W1) | не проверено/стенд | код `internal/platform/windows` и live-тег `w1live` (`go test -tags w1live ./internal/platform/windows`), в обычный CI не входит | требует ручного/стендового прогона на Windows |
| Windows amd64 | Elevated helper / `system.elevated` (W2) | офлайн/симуляция | `TestSystemElevatedTrigger`, `TestLaunchHelperElevatedParams`, `TestHelperParamsQuoting`, `TestLaunchHelperElevatedDenied`, `TestDelegateElevatedOp`, `TestHelperBackendTUNDelegates` | реальное `tun_create` через UAC и служба `bypass-manager` на стенде не подтверждены |
| Windows arm64 | Любой режим | не поддерживается/не проверено | сборка/рантайм не заявлены; `component.Start` отклоняет не-amd64 | явной поддержки нет |

## Режимы и функции

| Режим | Статус | Доказательство | Ограничение |
|---|---|---|---|
| Проверки/диагностика (`checks.run`, `core.health`, `state.get`) | проверено локально + CI-конфигурация (linux/windows) | unit/integration тесты; `TestHosted`; readiness-тесты | `readiness.worker` не доказывает сетевой сеанс |
| Внешний Xray/sing-box (`external:`), SOCKS5 | проверено CI (workflow) на Linux; Windows — workflow `wintun-live` | `TestExternalComponents` (`-tags "integration components"`) | amd64-бинарники с закреплёнными SHA-256; живой прогон на новом SHA отдельно не приложен |
| Windows TUN (Wintun) | проверено CI (workflow); ручные сценарии — стенд | `wintun-live.yml` (`live-wintun.ps1`, `TestExternalComponents` с `BM_LIVE_TUN=1`) | интерактивный UAC, реальные VPN, перезагрузка, DNS/UDP — вне CI |
| System proxy / autostart (W1) | не проверено/стенд | `internal/platform/windows`, тег `w1live` | не входит в обычный CI |
| Service / elevated helper (W2, `system.elevated`) | офлайн/симуляция; живой UAC — стенд | `TestSystemElevatedTrigger`, helper/UAC/delegate-тесты; на Linux — `FEATURE_UNAVAILABLE` | живой UAC/TUN и установленная служба не подтверждены |
| Kit update / rollback (`updater.install`/`rollback`, `bypass-updater`) | офлайн/симуляция | `TestAuditRollback`, `TestCoordinator*`, CLI/phase-H тесты; `docs/INSTALL.md` | реальная замена комплекта A→B→A на стенде — R09 |
| Transfer (`transfer.analyze/export/import/restore`) | проверено локально + CI-конфигурация | `TestTransferIPCRoundTrip`, `TestTransferAnalyzeWarningsQR05`, `TestTransferImportFingerprintBindingQR05`; integration/CLI-цепочка `TestCtlTransferChainQR05` | только локальный файл; секреты маршрутов — только явным `include_secrets` |
| Panic / resume (`panic.disable_all`, `panic.resume`) | проверено локально + CI-конфигурация | `TestPanicDisableAll`, `TestPanicListsAndPreservesForeignState`, `TestPanicFromTransitionalState`, `TestPanicUncertainThenRepeatNewID`, `TestPanicPersistsAcrossRestartAndResume`, `TestPanicResumeWhenNotDisabled`, `TestPanicResumeAfterPanicSameProcess`, `TestPanicResumeFromJournalReplay`, `TestPanicDisableAllAfterRestartPanicDisabled`; `TestPanicDisableAllOverIPC` | `panic_disabled` сохраняется после рестарта; выход из него — явный `panic.resume`; чужие ресурсы ОС не восстанавливаются |
| Catalog update (`catalog.update`, CLI `catalog`) | проверено локально + CI-конфигурация | `TestCatalogUpdateSuccessAndPersistence`, `TestCatalogUpdateValidationKeepsOld`, `TestCatalogUpdateStaleAndConcurrency`, `TestCatalogUpdateClearsRemovedActiveNode`, `TestCatalogUpdateCancelAndTimeout` | источник — локальный JSON-файл, сборщик внешнего каталога не подключён |
| Сборка linux/arm64 | проверено локально + CI-конфигурация | `GOOS=linux GOARCH=arm64 go build ./...` | только компиляция, runtime движков не поддерживается |

## Что остаётся стендом

- Живой интерактивный UAC и реальный `tun_create`/`tun_remove` на Windows.
- Установка службы и `service_start`/`service_stop`.
- Реальная замена комплекта A→B→A и откат после сбоя на одноразовой VM.
- W1 system proxy/autostart с тегом `w1live`.
- Длительные/нагрузочные прогоны и повторная приёмка на рабочем профиле:
  см. [CORE-ACCEPTANCE.md](CORE-ACCEPTANCE.md).
