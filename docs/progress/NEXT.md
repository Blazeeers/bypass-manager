# Очередь работ для Go-migration

[План по фазам](../GO-PLAN.md) · [Контракт API](../api.md) · [Матрица сценариев](../../contracts/parity.tsv) · [Журнал Qwen4](QWEN4-PLAN.md) · [Журнал Qwen4-Finish](QWEN4-FINISH.md) · [Задачи](tasks.tsv) · [План DeepSeek](DEEPSEEK-PLAN.md)

## Журнал DeepSeek (рабочее состояние)

- База цикла — `a2c817ba89d6f4991f2aa4d1d27b675ba5bf13a9` (origin/Go-migration, совпадает с GitHub). План — [DEEPSEEK-PLAN.md](DEEPSEEK-PLAN.md), карточки DS0-01…DS7-02 добавлены в [tasks.tsv](tasks.tsv) после журнала Qwen без изменения прежних строк.
- Чистый клон: `C:\Users\Egor Egorov\bypass-manager-deepseek` (прежний каталог с чужими неотслеживаемыми файлами не тронут).
- Стенд: на хосте нет доступного гипервизора (ни Hyper-V/VirtualBox/VMware, ни WSL), запрос Hyper-V требует повышения прав. Гостевые проверки заблокированы; DS0-03 и зависящие от VM карточки сохраняют отдельные отметки Windows/Linux.
- Контур A на a2c817b (Windows, Go 1.27.4, CGO выключен): vet, build, devcheck arch/contracts/parity/smoke, unit-тесты (включая TestReview/TestImport/TestReconcileFailure ×3) и integration-тесты — успешно. `gofmt -l .` помечает все 177 файлов только из-за CRLF рабочего дерева (autocrlf=true); формат проверяется Linux CI.
- Коммит DS0-01 `1bea9ecbdeea1a54869d7ed04e84f4cea905b160`: CI Go CI https://github.com/Blazeeers/bypass-manager/actions/runs/49578369039 и Process tests https://github.com/Blazeeers/bypass-manager/actions/runs/49578369070 — success.
- DS0-02 — [DEEPSEEK-TRACE.md](DEEPSEEK-TRACE.md): продакшн-граф бинарников, путь каждого IPC-метода (клиент → обработчик → исполнитель → эффект → пробел), список пакетов, достижимых только тестами, разбиение пробелов по исходным ID и конечные критерии. Вывод: migration, transfer/fs, subscriptions, leases, reconcile, recovery, domain/* и platform/* не вызываются из установленной программы; connection.start/stop/restart/panic меняют только JSON-состояние; updater.install/rollback — FEATURE_UNAVAILABLE. Следующая карточка — DS4-01 (разделение готовности и запрет ложного сеанса на пустом профиле), затем DS1/DS2.
- DS4-01 (IMPLEMENTED, Windows): [readiness.go](../../internal/daemon/readiness.go) разделяет readiness.api/storage/worker/diagnostics_worker/config/session и вводит состояния stopped/starting/running/stopping/degraded/recovery с таблицей переходов, generation и observation. `connection.start` на пустом/неполном профиле отказывает BUSY + missing до записи (ревизия не меняется, ложного running нет); диагностика остаётся доступной (health status=ok, checks.run). Положительный старт требует валидного профиля (mode, активный профиль, каталог, узел), подтверждает наблюдённый Ready worker (тайм-аут 5 s, отмена остановкой) и пишет starting→running; restart ждёт новое поколение worker; незавершённый переход при перезапуске демона даёт recovery; сохранённый running без worker показывается degraded. Тесты: TestEmptyProfileHasNoFalseSession, TestConnectionStartRequiresCompleteConfig, TestSessionTransitionTable, TestCrashResidueEntersRecovery, TestHealthShowsDegradedSessionWhenWorkerDown, TestConnectionLifecycle, TestPanicDisableAll, integration TestReadinessKindsAndValidProfileStart (реальный IPC-клиент). `go test ./...` ok, integration ok, devcheck arch/contracts/parity/smoke pass; system-tag lifecycle обновлён под валидный профиль, на VM не запускался. Реальный внешний исполнитель сеанса — DS4-02.
- CI для b8393e3 (DS0-02): Go CI https://github.com/Blazeeers/bypass-manager/actions/runs/49578899050 и Process tests https://github.com/Blazeeers/bypass-manager/actions/runs/49578899031 — success.
- DS4-01 → VERIFIED на `340268850189559eff7cafbdf10a9f7e1be871ae` (95c2df0 + исправление 3402688): CI Go CI https://github.com/Blazeeers/bypass-manager/actions/runs/49612142974 success, Process tests https://github.com/Blazeeers/bypass-manager/actions/runs/49612142989 success (Windows и Linux; TestHosted Lifecycle/Recovery/Updater/Load/Resilience PASS). Первый прогон 95c2df0 уронил Process tests на TestHosted/Lifecycle: `connection.restart` из running не имел перехода running→starting; исправлено отдельным коммитом, TestConnectionLifecycle покрывает restart из running (поколение 2) и из stopped (поколение 3). Локально Windows: unit ok, integration ok, devcheck arch/contracts/parity/smoke pass. Проверено на уровне процесса с IPC (тестовый supervisor handle и реальный worker-процесс в Process tests); реальный внешний исполнитель сеанса, сеть и ресурсы ОС не проверялись — это DS4-02/DS3 и они упираются в отсутствующий VM-стенд (DS0-03 BLOCKED, ждём от владельца гипервизор, ID разрешённых гостей, имена чистых снимков и папку результатов). 
- Стенд VM (DS0-03, частично): в `D:/bypass-vm-stand` (вне Git) развёрнут QEMU 11.2.0-rc4 в программной эмуляции TCG (SVM в прошивке выключен, Hyper-V в Home нет, прав администратора нет) с гостем Alpine Linux 3.25.0 (Go 1.27.5). QEMU-установщик распакован 7-Zip без установки в систему; база — qcow2-образ с чистым снимком через overlay. Подробности — [DEEPSEEK-STAND.md](DEEPSEEK-STAND.md). В госте на 83a6b5c: `go build`, `go vet`, `go test ./...` (2m36s), `go test -tags integration ./tests/integration ./internal/...` — успешно; `TestHosted` (system) PASS 14.6s (Lifecycle worker 9922→9941→stopped, Recovery, Updater, Load, Resilience); чистый возврат подтверждён: маркер в госте исчез после rollback overlay, результаты выгружены на хост. Ограничения: Windows-гость и реальная сессия Omarchy недоступны; DS0-03 остаётся BLOCKED до Windows/Omarchy гостя (владельцу: включить SVM в BIOS или предоставить образы).Точка возобновления: следующая карточка DS4-02 (start с реальным исполнителем; офлайн-часть — проверки до первого эффекта, резервирование, intent, подтверждение поколения) либо независимые от VM DS1/DS2 (публичный IPC импорта/экспорта, валидация профиля в profiles.apply).
- DS4-04 (IMPLEMENTED, Windows локально): `panic.disable_all` доступна в переходах и обслуживании, останавливает только собственные объекты (надзор без автоперезапуска, активные задания очереди, сеанс), возвращает списки completed/skipped/uncertain/failed, сохраняет чужие поля состояния; неопределённый итог worker → OUTCOME_UNKNOWN без ложного stopped, повтор новым ID обрабатывает остаток. Тесты: TestPanicListsAndPreservesForeignState, TestPanicFromTransitionalState, TestPanicUncertainThenRepeatNewID (+ TestPanicDisableAll). Локально: unit ok, integration ok, devcheck contracts pass.
- DS4-04 исправление после CI: Process tests 49626469378 упали на TestHosted/Lifecycle с PARSE_ERROR «дублирующий ключ: session». Причина — баг internal/protocol/framing.go: строки внутри массива считались ключами объемлющего объекта, и элемент "session" в completed конфликтовал с полем session. Исправлен стек контейнеров (объект/массив); регрессия TestScanDuplicateKeysArraysOfStrings + IPC-тест TestPanicDisableAllOverIPC. Локально TestHosted/Lifecycle PASS, unit/integration ok. Изменение в отдельном коммите.

## После проверки d90c254

Оценки F отражают прежний прогон. Для рабочей интеграции остаются открыты сквозной импорт и применение профиля, владение ресурсами и проверка сеанса на целевых ОС, единственный владелец обновления, реальная установка и возврат, длительные испытания. См. [решение о передаче](CORE-ACCEPTANCE.md).

Проверки исправлений — TestReview, TestImportIntegrity, TestImportTwoWriters и TestReconcileFailureStopsStartup. При невозможности согласовать сохранённое состояние ядро прерывает запуск до публикации IPC. Сначала сохраните копию исходного профиля и установите причину отказа.

Для пакета transfer/fs используйте один Store на профиль под блокировкой владельца и приватный каталог переноса для каждой независимой операции. Откат создаёт новую ревизию. При конфликте, порче резерва или старом манифесте без контрольных сумм автоматическое восстановление запрещено. Сохраните такие файлы для отдельного разбора. Резерв содержит исходные данные и не предназначен для публикации.

## Журнал Qwen4-Finish (завершён 2026-12-15)

- База цикла — `8d5e41468161d25775648728820688f1df53995c` (origin/Go-migration). План — [QWEN4-FINISH.md](QWEN4-FINISH.md), карточки F0-01…F8-02 в [tasks.tsv](tasks.tsv). Финальный SHA цикла — `ac7637c` (CI: Go CI и Process tests — success; Resilience прошёл на Ubuntu и Windows).
- Итог: 34 карточки VERIFIED (офлайн-доказательства), 11 BLOCKED (требуют изолированных VM/стенда: F3-01/04/05, F4-05, F5-02/05/06/07, F6-02/03/04), F8-01 VERIFIED (чистый клон + индекс без артефактов), F8-02 — это решение.
- Исправлены две гонки тестов (supervisor Halt-бюджет, jobs cancel-select) — дефекты тестов, не продукта; продукт-изменений не потребовалось. Добавлен сброс устаревшего `connection.status=running` при старте демона (F4-06, ложный running).
- Прежние отметки Q4-* сохранены как история; конфликтующие с аудитом перепроверяются карточками F без изменения смысла Q4-ID.
- Следующий шаг для BLOCKED-карточек: поднять изолированные VM (Linux/Omarchy и Windows) со снимками; команды воспроизведения — в карточках QWEN4-FINISH.md.

## Журнал Qwen4 (рабочее состояние)

- После аудита 8f90865 открыта повторная приёмка. Критерии перечислены в [CORE-ACCEPTANCE.md](CORE-ACCEPTANCE.md). Ранее выставленные Qwen отметки отражают состояние его прогона.
- Блокеры H02/H03/H06, U05–U07, T05 и K02 требуют платформенных адаптеров и изолированных испытаний. Для H04/H05 требуется проверка реального сеанса и восстановления ресурсов.
- Локальные регрессии для исправлений — `go test -race -count=3 ./internal/daemon -run 'TestAudit|TestLocalUpdateCheck|TestConnectionLifecycle'`. Затем запустить полный набор и проверить CI.

Ядро собирается из корня. Демон, CLI, локальное хранение состояния и подписки доступны для разработки. Текущая версия не готова к развёртыванию на рабочих профилях.

| Приоритет | Этап | Условие завершения |
|---|---|---|
| 1 | D, G · задания и восстановление | Асинхронная операция проходит от клиента до исполнителя и обратно. После перезапуска можно проверить итог по ID. Есть ограничение истории и обработка незавершённых операций. |
| 2 | E, F · данные | Проверены перенос настроек, повторная миграция и возврат. У сценариев в матрице есть тест либо объяснённое расхождение. |
| 3 | G, H · API и ОС | Подключены настройки, профили и платформенные адаптеры. Доступность объявляется по реальным возможностям. Восстановление состояния проверено на Linux и Windows. |
| 4 | I · независимые обновления | Установщик проверяет пакет и фактическую версию процесса. Переход A → B → A с неизменными клиентами проходит на двух ОС, включая прерывание и повтор запроса. |
| 5 | J · клиенты | Omarchy и Tray используют только публичный API. У данных профиля один владелец записи. |
| 6 | K · выпуск | Запуск из установленного пакета, проверка подписей, удаление и аварийное восстановление подтверждены для одного SHA. |

## Ближайшая проверка

Из корня запустите `go test -tags integration -count=1 ./...`. Для нового сценария отмены проверьте повтор идентичного запроса, повтор ключа с другими параметрами, сбой после записи намерения и повтор после смены экземпляра демона. Системные действия оставьте для VM.

[Решение об отмене и событиях](../adr/ADR-019-operation-replay.md) · [Ограничения updater](../adr/ADR-018-updater-simulation.md)
