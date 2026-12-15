# Решение о передаче ядра (K04)

15 декабря 2026 · Go-migration · повторная проверка после 8f90865 · цикл Qwen4-Finish завершён на `ac7637c`

**Передачу на рабочие профили Omarchy и Tray отложить.** Клиентские прототипы можно проверять на временных данных. Число подключённых обработчиков не подтверждает готовность системных функций.

## Три решения (F8-02)

1. **Прототипы клиентов — ДОПУСКАЮТСЯ.** Публичный API v1 (29 методов) задокументирован в [api.md](../api.md) с таблицей GUI-путей; два внешних потребителя проверены через SDK без внутренних пакетов демона (F7-01). Несовместимость версий видна управляемой ошибкой (API_INCOMPATIBLE). Прототипы Stray/Omarchy можно строить на временных данных.
2. **Интеграция с рабочего API — НЕ ГОТОВА.** Блокируют: платформенные адаптеры ОС и реальные сеансы (F3-04/F3-05, F4-05 — BLOCKED, нет VM), сквозная миграция/откат профиля и установка/rollback в VM (F2-полный, F5-05/06/07 — BLOCKED). Офлайн-часть (контракт, journal, recovery, verify, policy, transfer/fs) протестирована.
3. **Публичный выпуск — НЕ ГОТОВ.** Требует обоих реальных GUI (вне текущего цикла) и согласования владельца; кроме того — измерения IPC/ресурсов на выделенном стенде (F6-03/F6-04 — BLOCKED) и подтверждённая установка из пакета (F5-02 — BLOCKED).

## Перед повторной приёмкой

1. Проверить на целевых ОС переходы реального сеанса, отказ при запуске, остановку и восстановление ресурсов после частичного отказа.
2. Выполнить сквозную миграцию и откат старого профиля, проверить подписки, экспорт, выбор узла и применение конфигурации.
3. Проверить установку и откат в одноразовых VM, включая повторную транзакцию и восстановление после сбоя.
4. Приложить результаты CI конкретного SHA, измерения IPC и ресурсов, идентификаторы сборок и отчёты по обеим ОС.

## Состояние цикла Qwen4-Finish (ac7637c)

- CI: Go CI и Process tests — success на `ac7637c` (и на всей цепочке с `98b084d`); Resilience-сценарий прошёл на Ubuntu и Windows.
- Чистый клон `ac7637c`: gofmt/vet/devcheck(arch,contracts,parity,smoke)/build/test/integration — зелёные; индекс без секретов, бинарников, endpoint.json, архивов и сырых журналов (248 файлов).
- BLOCKED (11 карточек) объединены одним условием: изолированные VM/стенд со снимками. Готовые офлайн-доказательства и команды воспроизведения — в [QWEN4-FINISH.md](QWEN4-FINISH.md) и [tasks.tsv](tasks.tsv).

См. [матрицу обработчиков](READINESS.md), [очередь](NEXT.md) и [границы API](../api.md).

## Обновление DeepSeek (15 декабря 2026)

Стенд: `D:/bypass-vm-stand` (вне Git) — QEMU 11.2.0-rc4 в программной эмуляции TCG + Alpine Linux 3.25.0 (Go 1.27.5), чистый возврат через overlay подтверждён. В госте на `83a6b5c` зелёные `go test ./...`, `go test -tags integration ./tests/integration ./internal/...` и `TestHosted` (Lifecycle/Recovery/Updater/Load/Resilience). Причина ограничений: SVM/VT-x в прошивке выключен, Hyper-V в редакции Home отсутствует, процесс без прав администратора — Windows-гость и реальная сессия Omarchy недоступны. Подробности — [DEEPSEEK-STAND.md](DEEPSEEK-STAND.md), текущие статусы — [tasks.tsv](tasks.tsv).

| Решение | Windows (bypass-tray) | Linux / Omarchy (bypass-omarchy) |
|---|---|---|
| Прототип на временных данных | ДОПУСКАЕТСЯ: публичный API v1 (29 методов), SDK/CLI, readiness/session-контракт DS4-01, отложенные профиль/узел DS2-02/03 | ДОПУСКАЕТСЯ: то же; Linux unit/integration/Process tests зелёные локально и в Alpine-госте |
| Рабочая интеграция | НЕ ГОТОВА: реальный внешний исполнитель сеанса и ОС-адаптеры (proxy/PAC/autostart/TUN) не подключены, Windows-гость не проверен | НЕ ГОТОВА: то же; реальная сессия Omarchy (Hyprland/systemd --user/D-Bus/gsettings) не проверена |
| Публичный выпуск | НЕ ГОТОВ: нет обоих GUI, установки/отката A→B→A на VM и измерений | НЕ ГОТОВ: то же |

- **Доступно клиентам через IPC:** 29 методов (`contracts/ipc/v1/registry.json`, `api_version=1`, `data_schema=2`, `snapshot_schema=1`); изменения DS4-01/DS4-04/DS2-02/DS2-03 в [api.md](../api.md): `core.health` разделяет `readiness.{api,storage,worker,diagnostics_worker,config,session}` и `session.{state,generation,observation}`; пустой профиль → `connection.start` BUSY+`missing`; `panic.disable_all` возвращает `completed/skipped/uncertain/failed`; `profiles.apply` проверяет кандидата и откладывает выбор при активном сеансе; `connection.select` различает `active_node/applied_node/pending_node`. Ограничения и лимиты сообщений — там же и в реестре; `updater.install`/`rollback` — `FEATURE_UNAVAILABLE`.
- **Команды повтора:** `go test -count=1 ./...`; `go test -tags integration -count=1 ./tests/integration`; `go test -tags system -count=1 -run '^TestHosted$' ./tests/system`; `go run ./cmd/devcheck arch|contracts|parity|smoke`; в Alpine-госте — `D:\bypass-vm-stand\venv\Scripts\python.exe D:\bypass-vm-stand\scripts\vm.py exec clean "<команда>"`.
- **Восстановление:** transfer/fs (резерв+манифест+Restore, откат новой ревизией); core.prepare/abort/commit_update (одна активная транзакция, история 128); сверка при старте (`running→stopped`, `starting/stopping→recovery`), сбой сверки останавливает запуск до публикации IPC; `panic.disable_all` при зависшем worker даёт `OUTCOME_UNKNOWN` без ложного `stopped`, повтор новым ID дочищает остаток.
- **Владение:** один `Store` на профиль под `ProfileLock` (второй демон отклоняется); единственный писатель состояния — daemon; updater — отдельный процесс/endpoint и своя политика; платформенные Backend и внешний исполнитель сеанса отсутствуют.
- **Риски и снятие:** Windows-гость/реальная Omarchy-сессия — включить SVM/VT-x в BIOS или предоставить образы; реальный исполнитель сеанса и ОС-адаптеры — DS3-02…DS3-05; установка/откат A→B→A — DS5-05…DS5-07; 8-часовой прогон и замеры производительности — DS6-04/06-05; публичный IPC импорта/экспорта — DS1-01…DS1-05. Открытые пункты и конкретные препятствия — в [tasks.tsv](tasks.tsv).
