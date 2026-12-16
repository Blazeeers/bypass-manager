# R10 · Карта parity и рабочего сеанса (аудит 20474fe)

16.12.2026 · ветка `Go-migration` · источник матрицы — [contracts/parity.tsv](../../contracts/parity.tsv)
(355 строк: TESTED 31, GOLDEN 7, NOT_TESTED 317; проверка согласованности — `go run ./cmd/devcheck parity`).

Правила карты (R10): строки GUI/agent не считаются работой ядра; требуемый системный
эффект не исключается под видом GUI; статусы в матрице не меняются ради счётчика —
пробелы фиксируются здесь. Тестовая HTTP-цепочка (engine) подтверждает только эту
цепочку и не объявляется реализацией всех режимов.

## Роли и исполнение (ядро)

| Категория parity | Строк | Роль | Фактическое исполнение (тесты) | Пробел |
|---|---|---|---|---|
| ipc-method | 29 | ядро (демон) | unit+integration: `internal/daemon` (включая `qr_review_20474fe_test.go`, `updater_kit_coord_test.go`), `tests/integration` (daemon, updater, session) | живой сетевой сеанс — только локальная цепочка engine (см. ниже); W1/W2-эффекты — стенд |
| format | 10 | ядро (domain/transfer) | GOLDEN-форматы протокола (VLESS/VMESS/TROJAN/SS/SOCKS/SUBSCRIPTION/XRAY-CONFIG) — golden-файлы; FMT-TRANSFER-IMPORT/EXPORT — `internal/kernel/transfer/fs` (идемпотентность, битый формат, активация, восстановление) | исполнение форматов на живых серверах — стенд/владелец |
| cli-command | 48 | ядро (CLI) | `tests/system` (TestHosted: lifecycle/recovery/updater/resilience), `ctl_e2e_test.go` (цепочка QR05 через собранный CLI), `cmd/*_test.go` | построчное исполнение команд на стенде обеих ОС |
| setting | 75 | ядро (настройки) | `settings.get/patch` TESTED (ipc); построчные значения — unit `internal/daemon/settings_test.go` | построчное исполнение на стенде |
| event | 4 | ядро (шина) | `events.subscribe` TESTED (ipc); разрыв/догонка/медленный читатель — `tests/integration` (TestDaemonEventResync, TestJobEventsTwoClients, TestSlowReaderDisconnected) | — |
| system-component | 8 | ядро | supervisor/worker/transport/jobs — unit+integration | компоненты на стенде (служба, автозапуск) — W1/W2 |
| background-scenario | 5 | ядро | сценарии worker/jobs — integration | длительные прогоны (8h-соак, 100 циклов) — стенд/окно |
| user-scenario | 7 | ядро | сценарии профиля/переноса — integration+system | полный путь на стенде (см. ниже) |
| gui-action/gui-api/gui-menu/gui-panel/agent-* | 170 | GUI/agent (вне ядра) | не работа ядра; приёмка GUI — отдельное решение владельца | — |

## Рабочий сеанс (цепочка engine)

`tests/integration/executor_chain_test.go::TestExecutorChainQR07` — настоящие процессы:
демон запускает исполнитель (роль `engine` доверенного бинарника), сеанс подтверждается,
контрольный запрос проходит по цепочке клиент → исполнитель → тестовая точка и возвращает
уникальный идентификатор опыта; прямой запрос без исполнителя отклоняется (401/no_marker);
после остановки тестовый путь не работает, исходное состояние сохранено. Маркер цепочки
(`X-Bypass-Engine`) отличает запрос через исполнителя от прямого.

Состояние сеанса после аудита (R04/R05): узел без адреса при подключённом исполнителе —
отказ до эффекта (`TestAuditNoEndpoint`); выход исполнителя виден в health
(`TestAuditEngineExited`); неопределённый итог остановки — маркер сохранён
(`TestAuditStopTimeout`); `Server.Stop` гасит engine (`TestAuditShutdown`).

## Полный путь на синтетическом профиле (составляющие есть, цельного e2e нет)

Цепочка «установка → импорт обезличенного старого формата → выбор A → start →
наблюдение через свою контрольную точку → выбор B → restart → подтверждение нового
поколения → stop → возврат → экспорт и повторный импорт» покрыта по составляющим:

- установка/откат комплекта: `TestAuditRollback`, `TestCoordinator*`, `TestPhaseHInstallRollback` (CLI+IPC);
- импорт/экспорт и легаси-формат: `TestCtlTransferChainQR05`, `internal/migration` (битый/новый формат, конфликты), `transfer/fs` (фазовые отказы, восстановление активации);
- выбор узла/каталог/отложенные узлы: `TestConnectionNodesSelect`, `TestNodeSwitchDeferredWhileRunning`, `TestCatalogRenameNotSwitch`, `TestConnectionSelectStaleRevisionsSeparate`;
- два независимых клиента, разрыв подписки, медленный читатель, восстановление после рестарта демона: `tests/integration` (TestJobEventsTwoClients, TestSlowReaderDisconnected, TestDaemonEventResync), unit `internal/kernel/subscriptions`;
- действия из установленного CLI без ручной правки Store: `ctl_e2e_test.go`, `tests/system`.

**Пробел:** цельный e2e полного пути на стенде обеих ОС (одна сборка, одна команда) —
не собран; составляющие зелёны по отдельности. Отрицательные проверки сохранены
(битый импорт, отмена обновления каталога, исчезновение отложенного узла, прямой
запрос без исполнителя).

## Пробелы уровня выпуска (не закрываются без стенда/владельца)

- W0 длительные прогоны (8h-соак, 100 циклов, 1000 статусов, 20 конкурентных) — окно/стенд.
- W1/W2 на ПК владельца и живой `tun_create` — отдельное согласование (R09).
- Постоянный тестовый диск Omarchy — решение владельца.
- race-тесты — CI (локально CGO_ENABLED=0).
- Приёмка GUI (bypass-tray, bypass-omarchy) и выпускная подпись — вне ядра.