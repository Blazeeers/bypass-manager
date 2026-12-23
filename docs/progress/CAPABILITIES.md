# Матрица возможностей: ОС × архитектура × режим

Документ описывает, что реально проверено и чем подтверждено. Дата локальной
проверки — 18.12.2026, ветка `Go-migration`. Ссылки на workflow (`Go CI`,
`Process tests`, `wintun-live`) означают настроенные задания CI; прогоны на
конкретном новом SHA в этом документе не выдумываются и не прикладываются.
Дополнено 23.12.2026: UDP через TUN и Engine Capabilities — см. раздел
«UDP через TUN и Engine Capabilities» ниже.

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
| Windows amd64 | Внешние Xray/sing-box, SOCKS5 и TUN | проверено CI (workflow); UAC/перезагрузка — стенд | job `driver` workflow `wintun-live.yml`: `live-wintun.ps1`, `TestExternalComponents` с `BM_LIVE_TUN=1`, проверка маршрута по умолчанию и удаления тестовых маршрутов; opt-in job `split` (run 51254307372, 23.12.2026, head `4291a99`): `TestWindowsSplitLab` PASS 343.33s — xray 26.11.9 с адаптером совместимости UDP (`listen=127.0.0.1:53763`, `udp_adapter_port:53764`, `udp_transport:tun_split`), UDP TUN IPv4/IPv6 VPN/block; sing-box 1.14.9 без адаптера (`udp_transport:tun_split`) — также PASS, 20 циклов start/stop | интерактивный UAC, перезагрузка и реальные VPN/подписки не покрыты CI; workflow запускается на push `Go-migration` и вручную; UDP через TUN проверен в opt-in split-стенде с управляемыми ответчиками (loopback), не в реальном интернете |
| Windows amd64 | System proxy / autostart (W1) | не проверено/стенд | код `internal/platform/windows` и live-тег `w1live` (`go test -tags w1live ./internal/platform/windows`), в обычный CI не входит | требует ручного/стендового прогона на Windows |
| Windows amd64 | Elevated helper / `system.elevated` (W2) | офлайн/симуляция | `TestSystemElevatedTrigger`, `TestLaunchHelperElevatedParams`, `TestHelperParamsQuoting`, `TestLaunchHelperElevatedDenied`, `TestDelegateElevatedOp`, `TestHelperBackendTUNDelegates` | реальное `tun_create` через UAC и служба `bypass-manager` на стенде не подтверждены |
| Windows arm64 | Любой режим | не поддерживается/не проверено | сборка/рантайм не заявлены; `component.Start` отклоняет не-amd64 | явной поддержки нет |

## Режимы и функции

| Режим | Статус | Доказательство | Ограничение |
|---|---|---|---|
| Проверки/диагностика (`checks.run`, `core.health`, `state.get`) | проверено локально + CI-конфигурация (linux/windows) | unit/integration тесты; `TestHosted`; readiness-тесты | `readiness.worker` не доказывает сетевой сеанс |
| Внешний Xray/sing-box (`external:`), SOCKS5 | проверено CI (workflow) на Linux; Windows — workflow `wintun-live` | `TestExternalComponents` (`-tags "integration components"`) | amd64-бинарники с закреплёнными SHA-256; живой прогон на новом SHA отдельно не приложен |
| Windows TUN (Wintun) | проверено CI (workflow); ручные сценарии — стенд | `wintun-live.yml` (`live-wintun.ps1`, `TestExternalComponents` с `BM_LIVE_TUN=1`); opt-in `split` job (run 51254307372, head `4291a99`) — `TestWindowsSplitLab` PASS: IPv4/IPv6 UDP TUN VPN/block для sing-box и xray (xray — через адаптер совместимости UDP), см. раздел ниже | интерактивный UAC, реальные VPN, перезагрузка, DNS — вне CI; UDP через TUN подтверждён opt-in split-стендом с управляемыми ответчиками |
| System proxy / autostart (W1) | не проверено/стенд | `internal/platform/windows`, тег `w1live` | не входит в обычный CI |
| Service / elevated helper (W2, `system.elevated`) | офлайн/симуляция; живой UAC — стенд | `TestSystemElevatedTrigger`, helper/UAC/delegate-тесты; на Linux — `FEATURE_UNAVAILABLE` | живой UAC/TUN и установленная служба не подтверждены |
| Kit update / rollback (`updater.install`/`rollback`, `bypass-updater`) | офлайн/симуляция | `TestAuditRollback`, `TestCoordinator*`, CLI/phase-H тесты; `docs/INSTALL.md` | реальная замена комплекта A→B→A на стенде — R09 |
| Transfer (`transfer.analyze/export/import/restore`) | проверено локально + CI-конфигурация | `TestTransferIPCRoundTrip`, `TestTransferAnalyzeWarningsQR05`, `TestTransferImportFingerprintBindingQR05`; integration/CLI-цепочка `TestCtlTransferChainQR05` | только локальный файл; секреты маршрутов — только явным `include_secrets` |
| Panic / resume (`panic.disable_all`, `panic.resume`) | проверено локально + CI-конфигурация | `TestPanicDisableAll`, `TestPanicListsAndPreservesForeignState`, `TestPanicFromTransitionalState`, `TestPanicUncertainThenRepeatNewID`, `TestPanicPersistsAcrossRestartAndResume`, `TestPanicResumeWhenNotDisabled`, `TestPanicResumeAfterPanicSameProcess`, `TestPanicResumeFromJournalReplay`, `TestPanicDisableAllAfterRestartPanicDisabled`; `TestPanicDisableAllOverIPC` | `panic_disabled` сохраняется после рестарта; выход из него — явный `panic.resume`; чужие ресурсы ОС не восстанавливаются |
| Catalog update (`catalog.update`, CLI `catalog`) | проверено локально + CI-конфигурация | `TestCatalogUpdateSuccessAndPersistence`, `TestCatalogUpdateValidationKeepsOld`, `TestCatalogUpdateStaleAndConcurrency`, `TestCatalogUpdateClearsRemovedActiveNode`, `TestCatalogUpdateCancelAndTimeout` | источник — локальный JSON-файл, сборщик внешнего каталога не подключён |
| Сборка linux/arm64 | проверено локально + CI-конфигурация | `GOOS=linux GOARCH=arm64 go build ./...` | только компиляция, runtime движков не поддерживается |

## UDP через TUN и Engine Capabilities (23.12.2026)

- **Xray 26.11.9 и IPv6 UDP через TUN.** Сам Xray 26.11.9 socks-inbound не
  релеит UDP ASSOCIATE с адресом назначения (для IPv6 — ATYP=4): отвечает
  `rep=0`, но датаграммы не идут. Это ограничение движка обойдено в продукте
  прозрачным loopback-адаптером совместимости
  (`internal/component/flowproxy/adapter.go`): TUN-мост sing-box → SOCKS5-адаптер
  без аутентификации в процессе демона → socks-inbound Xray; адаптер сам
  открывает ассоциацию к Xray с DST `0.0.0.0:0` и передаёт датаграммы дословно,
  сохраняя настоящий IPv6-адрес назначения (ATYP 1/3/4; маршрутизирует Xray).
  Поэтому IPv6 UDP через Windows TUN для xray теперь поддерживается (через
  адаптер), а не является открытым ограничением продукта.
- **Engine Capabilities** (`internal/component/capabilities.go`): состояние
  возможности (`supported`/`compatibility`/`unsupported`/`unknown`) привязано к
  версии движка, ОС и транспорту (`socks`/`tun_host`/`tun_split`/`tun_full`).
  Встроенная таблица: xray 26.11.9 (windows/linux), `tun_host`/`tun_split`/`tun_full`
  + `tun_udp_v6_bridge` = `compatibility`; sing-box 1.14.9 = `supported`;
  socks-возможности (`tcp_v4`, `udp_v4`, `socks_udp_v6`) обоих движков =
  `supported`; остальное — `unknown`. `supported` → адаптер не нужен,
  `compatibility`/`unknown` → адаптер включается, `unsupported` → адаптер не
  поможет. Overrides — `<data-dir>/engine-capabilities.json`, учитываются
  только записи `source=selfcheck` с совпадением всех ключей (самый свежий
  `checked_at`); перепроверка — selfcheck/overrides. `health.executor` отдаёт
  `engine_version`, `udp_transport`, `udp_adapter_port` (у sing-box без
  адаптера порта нет).
- **Подтверждение (23.12.2026).** Opt-in CI run 51254307372 (head `4291a99`,
  workflow Windows Wintun live): jobs `linux`/`driver`/`split` — `success`;
  `TestWindowsSplitLab` PASS 343.33s: xray `engine_version:26.11.9`,
  `listen=127.0.0.1:53763`, `udp_adapter_port:53764`, `udp_transport:tun_split`,
  UDP TUN IPv4/IPv6 VPN/block PASS; sing-box `engine_version:1.14.9`,
  `udp_transport:tun_split`, без `udp_adapter_port`, UDP TUN IPv4/IPv6
  VPN/block PASS; 20 циклов start/stop на движок. Изолированный IPv6-direct
  стенд `TestUDP6DirectLab` (`BM_UDP6_LAB=1`, реальный Xray 26.11.9, loopback,
  без TUN): PASS 1.64s — `[::1]` direct echo 1 запись, block `2001:db8::22`
  тишина, IPv4 direct ok.
- **Замеры адаптера (loopback, Windows, 23.12.2026).**
  `BenchmarkAdapterUDP` — 71 470–87 319 ns/op, 156 B/op, 6 allocs/op против
  `BenchmarkDirectSocksUDP` — 23 847–26 257 ns/op, 52 B/op, 2 allocs/op;
  `TestAdapterLoad`: 64 ассоциации × 2000 датаграмм = 128 000, `lost=0`,
  `bad=0`, p50 ≈ 999 µs, p99 ≈ 2.00 ms, max ≈ 17 ms (1.36–1.44 с). Это
  loopback-замеры на этой машине; `-race` локально недоступен (нет gcc/cgo).
  Подробности — [tun-readiness.md](tun-readiness.md), §7.

## Что остаётся стендом

- Живой интерактивный UAC и реальный `tun_create`/`tun_remove` на Windows.
- Установка службы и `service_start`/`service_stop`.
- Реальная замена комплекта A→B→A и откат после сбоя на одноразовой VM.
- W1 system proxy/autostart с тегом `w1live`.
- Длительные/нагрузочные прогоны и повторная приёмка на рабочем профиле:
  см. [CORE-ACCEPTANCE.md](CORE-ACCEPTANCE.md).
