# Модули zapret2 и tg-ws-proxy — журнал выполнения

Ветка: Go-migration. Старт сессии: 10bdb20 (origin/Go-migration).
План: два опциональных модуля (bypass-manager-qwen4-modules-d55b095.md).
Контрольная точка d55b095 в локальной истории отсутствует — работа с актуальной вершиной.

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
| Каталог профилей | нет | частично: ParseProfiles + ValidateProfile готовы | zapret2_test.go | ok | ok | рецепт каталога с чексуммами из сборки пакета |
| Адаптер запуска | modulehost есть | готово: PrepareLaunch через modulehost, отказ внешней установке | zapret2_test.go | ok | ok | аудит session_plan (запрет молчаливой установки) |

## P4 — tg-ws-proxy

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Headless-пакет Flowseal 22e3bb1 | нет | частично: лаунчер run_proxy.py проверен против снапшота (acca96a) | живой прогон с venv | ok | ok | рецепты сборки пакетов |
| Секрет через приватный канал | storage/secrets.go есть | готово: stdin, suppression логов | tgwsproxy_test.go | ok | ok | нет |
| Локальная готовность | нет | готово: readiness-файл + PortConflict | tgwsproxy_test.go | ok | ok | нет |

## P5 — доставка и обновления

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Рецепты сборки пакетов | cmd/pack — только ядро | в работе | | | | |
| Цепочка доверия для тестов | PutSigned есть | в работе | | | | |

## P6 — доказательства

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| Сквозной сценарий IPC | нет | в работе | | | | |
| Полный прогон проверок | — | в работе | | | | |

## P7 — документация и сдача

| Задача | Исходное состояние | Изменение | Тест/артефакт | Linux | Windows | Остаток |
|---|---|---|---|---|---|---|
| README и руководство | — | в работе | | | | |