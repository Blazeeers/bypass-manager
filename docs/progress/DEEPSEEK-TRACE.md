# DS0-02 · Трассировка продуктовых путей

База: `1bea9ecbdeea1a54869d7ed04e84f4cea905b160` (Go-migration, поверх проверенной точки `a2c817b`).
Метод: `go list -deps ./cmd/...` по каждому бинарнику, чтение свежих исходников `internal/daemon`, `internal/supervisor`, `internal/worker`, `internal/platform`, `internal/kernel/transfer/{,fs}`, `internal/migration`, `internal/update/{install,verify,policy}`, `cmd/*`, `go run ./cmd/devcheck parity` (355 строк: DONE 28, DIVERGENCE_OK 2, NOT_STARTED 316, IN_PROGRESS 9, GOLDEN 7, TESTED 31), сверка с `docs/progress/READINESS.md` и `contracts/ipc/v1/registry.json`.

## 1. Что реально попадает в бинарники

| Бинарник | Продуктовый граф (кроме stdlib) | Чего в графе НЕТ |
|---|---|---|
| `cmd/bypass-manager` | contracts/ipc/v1, internal/{kernel, kernel/jobs, kernel/operations, rpc, storage, supervisor, update/install, update/policy, update/verify, worker, daemon, protocol, transport, observability, buildinfo} | internal/platform/*, internal/kernel/transfer*, internal/migration, internal/kernel/{leases,reconcile,recovery,subscriptions,registry,capabilities,events,summary}, internal/domain/*, internal/update/{maintenance,recovery}, internal/client/* |
| `cmd/bypass-updater` | тот же набор, что у bypass-manager (включая daemon, worker, update/*) | то же |
| `cmd/bypass-ctl` | internal/client (+protocol, transport, buildinfo) | всё остальное ядро — только через IPC |
| `cmd/devcheck` | internal/depguard | — |

Вывод: `migration`, `transfer/fs`, `subscriptions`, `leases`, `reconcile`, `recovery`, `domain/*`, `platform/{linux,windows}` и реальные `Backend` **не вызываются из установленной программы ниоткуда**. Они существуют только в пакетных тестах (и `tests/system`, `devcheck` для части из них). Демон запрещает импорт `internal/platform` правилом depguard (`daemon не содержит правил конкретной ОС`), поэтому реальные адаптеры должны подключаться через инъекцию из `cmd/bypass-manager` (интерфейс/фабрика в отдельном пакете, который daemon может импортировать), а не импортом platform в daemon.

## 2. Путь каждого действия: клиент → обработчик → исполнитель → эффект → пробел

Все методы проходят: TCP loopback → handshake (`core.hello`/`updater.hello`, токен endpoint) → `rpc.Registry.Dispatch` → `ValidateParams` по `registry.json` → `handlerFor(name)`. Мутации с `operation_id` пишут намерение/итог в `storage.Journal` (`operations.get` читает его); повтор с тем же отпечатком возвращает прежний результат, иной отпечаток — `OPERATION_CONFLICT`, незавершённое намерение — `OUTCOME_UNKNOWN`.

| Действие (метод) | Клиент | Обработчик | Исполнитель | Наблюдаемый эффект СЕЙЧАС | Незакрытая зависимость | Карточка |
|---|---|---|---|---|---|---|
| `core.hello` | bypass-ctl status, SDK, tests | server.go handleHello | реестр возможностей, токен | ответ с версиями и capabilities; `connection.control`/`panic` снимаются, если надзор не Running | capabilities не отражают наличие конфигурации/сеанса | DS4-01 |
| `core.health` | bypass-ctl status | handleHealth | Store.Load + supervisor.State | `readiness.storage/worker` | нет отдельной готовности конфигурации/сеанса; worker Ready ≠ сеанс | DS4-01 |
| `state.get` | SDK/tests | handleStateGet | Store.Load + bus.LatestSeq | снимок data с маскированием | — | — |
| `events.subscribe` | SDK/tests | serveEvents | kernel.Bus | поток событий, RESYNC_REQUIRED на чужой instance/переполнение | — | DS6-02 |
| `jobs.list/get/cancel` | bypass-ctl jobs/job/cancel | handleJobs* | jobs.Queue | очередь/результаты/отмена | — | — |
| `operations.get` | bypass-ctl operation | handleOperationsGet | storage.Journal | запись операции | журнал пополняется только мутациями с operation_id | DS4-05 |
| `checks.run` | bypass-ctl check, SDK | handleChecksRun | jobs.Queue → `worker.Runner` (одноразовый процесс этого же бинарника, роль `worker`) | реальный запуск процесса, probe с лимитом 5 s, job/result/события | проба не выполняет сетевых измерений (обработчик `diagHandler` в cmd/bypass-manager — заглушка-отчёт), долгоживущий supervisor-worker не связан с checks | DS4-01, DS6-03 |
| `settings.get/patch` | SDK/tests (CLI нет) | handleSettingsGet/Patch | Store.Save + журнал | ревизия, данные профиля (mode, api_key, profiles, catalog) | patch принимает только сырые ключи; сборка каталога из подписок не подключена | DS2-01 |
| `profiles.list/apply` | SDK/tests | handleProfilesList/Apply | Store.Save + журнал | меняется `active_profile` | нет проверки кандидата (режим, ссылки/правила, лимиты платформы), нет отложенного применения к сеансу | DS2-02 |
| `connection.nodes` | SDK/tests | handleConnectionNodes | Store.Load | список узлов из state.Data["catalog"] | каталог только из settings.patch, сборщик `subscriptions` не подключён | DS2-01 |
| `connection.select` | SDK/tests | handleConnectionSelect | две ревизии + Store.Save | `active_node`, `selection_mode` | нет фактически применённого узла, нет переключения сеанса, нет двух различимых тестовых целей | DS2-03 |
| `connection.start` | SDK/tests | handleConnectionStart | проверка `supervisor.State()==Running` + Store.Save | `connection.status="running"` — **только JSON**, сетевого/системного эффекта нет | нет валидации профиля/каталога/прав, нет запуска доверенного компонента и независимой проверки контрольного сервиса; пустой профиль при готовом worker получает ложный `running` | DS4-01, DS4-02 |
| `connection.stop` | SDK/tests | handleConnectionStop | Store.Save | `connection.status="stopped"` | не останавливает реальный компонент/ресурсы, не ждёт освобождения | DS4-03 |
| `connection.restart` | SDK/tests | handleConnectionRestart | supervisor.Restart + Store.Save | новый worker-процесс (PID меняется), `running` | не переключает кандидата и не проверяет возврат к предыдущему | DS4-03 |
| `panic.disable_all` | SDK/tests | handlePanicDisableAll | supervisor.Halt + Store.Save | надзор halted, `panic_disabled=true` | не возвращает систему (ресурсы ОС) в исходное; нет списка done/skipped/uncertain/failed | DS4-04 |
| `core.prepare/abort/commit_update` | SDK/tests | transitionUpdate | state.Data["update_transaction"] + history | pending/aborted/committed, блокировка мутаций | транзакция не связана с реальной установкой/сеансом | DS5-04 |
| `updater.hello/status/policy.get/policy.set` | SDK/tests | updater.go | updateJournal, policyStore, Scheduler | отдельный endpoint `<профиль>/updater/endpoint.json`, политика, last_check | планировщик проверяет `Due` по `connection.status=="running"`, т.е. по ложному сеансу | DS5-01, DS5-08 |
| `updater.check` | SDK/tests, планировщик | handleUpdaterCheck | `verify.LocalMetadata` (локальный metadata.json) | отметка last_check / отказ | нет сетевого канала обновлений и подписанного тестового источника | DS5-08 |
| `updater.install` | — | `IsFeatureUnavailable` → FEATURE_UNAVAILABLE | — | отказа нет; CLI `bypass-updater -simulate` гоняет `update/install` только в тестах/симуляции | реальный backend установки, отдельные каталоги версий, проверка байтов, maintenance, A→B→A | DS5-02…DS5-07 |
| `updater.rollback` | — | FEATURE_UNAVAILABLE | — | то же | возврат к проверенному предшественнику | DS5-06 |
| системные ресурсы (прокси, автозапуск, TUN, служба) | — | обработчика нет | `platform/{linux,windows}.Adapter` с инъектируемым `Backend`; продакшн-Backend отсутствует | в бинарниках недостижимо | производные Backend ОС, DI в cmd, контракт Apply/Verify/Cancel/Restore с реальным чтением после записи (сейчас `Restore` прокси возвращает только `Enabled`, автозапуск без проверки чужого владельца, TUN enable — no-op, Service() с пустым именем) | DS3-01…DS3-05 |
| перенос профиля (экспорт/импорт/возврат) | — | обработчика нет | `transfer/fs.Export/Import/Restore` + `transfer.Decode`, `migration.*` | в бинарниках недостижимо; в тестах — резерв, манифест, идемпотентность, защита от подмены | нет методов IPC/схем/анализа/подтверждения, нет CLI/SDK входа | DS1-01…DS1-05 |
| миграция старых ключей | — | — | `migration` (только tests/system) | — | нет вызова из демона при старте/импорте | DS1, DS2 |
| аренда/сверка/восстановление | — | — | `kernel/{leases,reconcile,recovery}` | только пакетные тесты | не подключены к жизненному циклу демона; старт сверяет только `connection.status` → stopped | DS3-01, DS3-05, DS4-05 |
| долгоживущий worker надзора | демон при старте | startSupervisor → worker_spawn | процесс `bypass-manager worker` с ролью `worker.ServeWorker` | PID worker-процесса, Ready-кадр, backoff/деградация, Restart | worker не выполняет никаких продуктовых заданий: `diagHandler` возвращает статический отчёт; состояние надзора не отличает «диагностика готова» от «сеанс работает» | DS4-01, DS4-02 |

## 3. Вызов из теста ≠ вызов из установленной программы

- Через IPC исполняются и подтверждены тестами: hello/health/state/events/jobs/operations/checks/settings/profiles/connection/panic/updater(hello,status,check,policy)/prepare-abort-commit_update.
- `bypass-ctl` покрывает только status, check, jobs/job/cancel, operation, version; остальные методы доступны только через `internal/client` (SDK).
- Только пакетными тестами (или симулятором) проверяются: `transfer/fs`, `migration`, `subscriptions`, `leases`, `reconcile`, `recovery`, `domain/policy`, `platform/*` (на фейковом Backend), `update/install` (и `-simulate`), `update/maintenance`, `update/recovery`. Ни один из этих путей не достижим из установленного бинарника или внешнего клиента.
- `DIVERGENCE_OK` в parity для install/rollback — согласованное расхождение документации, а не реализация: методы возвращают FEATURE_UNAVAILABLE.

## 4. Разбиение обязательных пробелов (связь с исходными ID)

| Пробел | Исходные ID | Подзадачи DS |
|---|---|---|
| Экспорт/импорт/возврат через IPC с схемами, анализом и подтверждением | F2-01…F2-05, F2-07 | DS1-01…DS1-05 |
| Сборка каталога из подписок, применение профиля целиком, переключение узла | F2-05, F2-06, F2-07 | DS2-01…DS2-04 |
| Владение ресурсами ОС, реальные Backend Linux/Windows, откат частичного отказа | F3-01…F3-06 | DS3-01…DS3-05 |
| Разделение готовности, реальный запуск/останов/перезапуск/panic, сверка после краха | F4-01…F4-06 | DS4-01…DS4-05 |
| Единственный владелец обновления, версии/пакеты, проверка байтов, maintenance, install/rollback A→B→A, планировщик | F5-01…F5-08 | DS5-01…DS5-08 |
| VM-сценарии, границы двух клиентских процессов, системные наблюдения, длительная работа, производительность | F6-01…F6-04, F7-* | DS6-01…DS6-05, DS7-* |

## 5. Конечные проверяемые критерии отсутствующих путей

1. Любое действие доступно внешнему клиенту (SDK и/или CLI) через настоящий IPC на обоих endpoint, с ошибкой, повтором, отменой и восстановлением.
2. Системный эффект фиксируется независимым наблюдателем (процесс с новым PID, контрольный локальный сервис, чтение ресурса ОС), а не только JSON-статусом.
3. Пакеты, сегодня достижимые только тестами, имеют продуктовую точку входа либо явно помечены как нереализованные с отказом (FEATURE_UNAVAILABLE) вместо имитации.
4. Каждая строка parity с обязательным поведением имеет доказательство или явный блокер выпуска; счёт критериев не уменьшается.

## 6. Состояние стенда

Гипервизор на основном ПК не обнаружен (нет VBoxManage/vmrun/virsh/vagrant/qemu, модуль Hyper-V отсутствует, WSL не установлен). DS0-03 заблокирована до сообщения владельца: гипервизор, ID разрешённых гостей, имена чистых снимков, каталог результатов. До этого системные действия на основном ПК не выполняются; проверки — изолированные тесты, сборка, контроллер, документация.
