# Модули zapret2 и tg-ws-proxy — журнал выполнения

Ветка: Go-migration. Старт сессии: 10bdb20 (origin/Go-migration).
План: два опциональных модуля (bypass-manager-qwen4-modules-d55b095.md).
Контрольная точка d55b095 появилась в origin во время сессии — интегрирована
merge-коммитом (совместимые изменения: appguard, session intents, WFP, recovery
loop; конфликт modulelimits/limits.go разрешён: JSON-теги + семантика CPU origin).

Формат строк: задача | исходное состояние | изменение | тест/артефакт | Linux | Windows | остаток.

## P0 — границы микроядра

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Пакеты сервисов zapret2/tg-ws-proxy | нет | готово: internal/service + адаптеры (85d00b8, 43fe909, acca96a) | service_test.go, zapret2_test.go, tgwsproxy_test.go | ok | ok | нет |
| Канонические ID и отображение tgwsproxy | health-ключ tgwsproxy | готово: service.CanonicalID, KnownIDs | TestModuleRuntimeAlias | ok | ok | нет |
| Архитектурный тест: статус без модулей без процессов | modules.list есть | готово: TestModuleRuntimeStatusNoModulesNoProcesses | module_runtime_test.go | ok | ok | нет |

## P1 — владелец и жизненный цикл

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Машина состояний runtime модулей | нет | готово: module_runtime.go, таблица переходов (f7d9489) | TestModuleRuntimeLifecycle | ok | ok | нет |
| Lease + owner при запуске | modulestore.Lease есть, в daemon не связан | готово: lease в moduleRuntimeStart, освобождение после Wait | TestModuleRuntimeLeaseBusy, TestModuleRuntimeCrash | ok | ok | нет |
| CLI modules run ↔ демон | owner.go есть | готово: runtime-status/start/stop/restart в bypass-ctl | cmd/bypass-ctl/main.go | ok | ok | нет |

## P2 — договор IPC

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| modules.runtime.* | нет | готово: status/start/stop/restart (f7d9489) | module_runtime_test.go | ok | ok | нет |
| modules.profiles.* | нет | готово: list/validate/select | module_ipc.go | ok | ok | нет |
| modules.settings.* | нет | готово: settings.get/update (ревизия), credentials.get | TestModuleSettingsRevision | ok | ok | нет |

## P3 — zapret2

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Обнаружение external/managed | нет | готово: адаптер, unit/systemctl, winws2/WinDivert (43fe909) | zapret2_test.go | ok | ok | нет |
| Каталог профилей | нет | готово: ParseProfiles + ValidateProfile + recipes profiles.json (2f3ab2a) | zapret2_test.go | ok | ok | нет |
| Адаптер запуска | modulehost есть | готово: PrepareLaunch через modulehost, отказ внешней установке | zapret2_test.go | ok | ok | нет |
| Смена профиля с откатом | нет | готово: перезапуск живого сервиса, откат прежнего профиля (fe06c26) | TestModuleProfilesSelectRollback | ok | ok | нет |
| Аудит zapret в конфигурации | — | готово: значение zapret ≠ согласие на установку zapret2; модули не устанавливаются по конфигу | MODULES-GUIDE.md §5 | ok | ok | нет |

## P4 — tg-ws-proxy

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Headless-пакет Flowseal 22e3bb1 | нет | готово: лаунчер run_proxy.py + рецепты сборки (acca96a, 2f3ab2a) | живой прогон с venv | ok | ok | нет |
| Секрет через приватный канал | storage/secrets.go есть | готово: stdin, suppression логов, тест отсутствия утечки (75da461) | tgwsproxy_test.go, TestModuleSecretNotLeaked | ok | ok | нет |
| Пин upstream-зависимости | нет | готово: UPSTREAM.json + Go-константы + контрактный тест (75da461) | TestUpstreamPin | ok | ok | нет |
| Локальная готовность | нет | готово: readiness-файл + PortConflict | tgwsproxy_test.go | ok | ok | нет |

## P5 — доставка и обновления

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Рецепты сборки пакетов | cmd/pack — только ядро | готово: cmd/pack-module + рецепты tg-ws-proxy/zapret2 + примеры манифестов (2f3ab2a) | pack_module_test.go, TestExampleManifests | ok | ok | бинарники zapret2 собираются из исходников на целевой ОС |
| Цепочка доверия для тестов | PutSigned есть | готово: testkit.ModulePublisher + E2E apply/rollback сервисного модуля (ffb3784) | TestServiceModuleSignedApplyRollback | ok | ok | нет |

## P6 — доказательства

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Сквозной сценарий IPC | нет | готово: установка/запуск/события/второй клиент/остановка/откат через живой RPC (ffb3784) | TestServiceModuleE2E | ok | ok | нет |
| Полный прогон проверок | — | готово (post-merge): vet pass, unit 64 пакета ok, integration ok, devcheck arch/contracts/parity/recovery/smoke/inc A/B/replay pass, finalrun current pass, strict 18 PASS + M16 NA (контрольный базис) | battery-логи .qwen-tmp-* | ok | ok | race недоступен (нет cgo/C-компилятора в среде) |

## P7 — документация и сдача

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| README и руководство | 36 методов (устарело) | готово: README (54 метода, строка modules.*) + MODULES-GUIDE.md (карта возможностей, границы ОС) | — | ok | ok | нет |