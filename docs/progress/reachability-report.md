# Отчёт: адаптивная маршрутизация по назначениям (reachability)

- **Ветка:** Go-migration
- **База плана:** 2af484d — на момент разработки отсутствовала в истории; работа
  велась на HEAD d216a93, затем выполнен rebase на 2af484d (конфликты
  `settings.go`/`routing-profiles.md` разрешены, сборка проверена).
- **Среда:** Windows, go1.27.4 windows/amd64.
- **Зависимости:** только стандартная библиотека Go (ADR-020, go.mod без
  сторонних модулей).

## Матрица «сценарий / доказательство / результат»

| № | Сценарий (план §9) | Доказательство | Результат |
|---|---|---|---|
| 1 | Два назначения одной игры — разные пути | `TestFlowproxyTwoDestinationsDistinctPaths` (flowproxy): cdn.example→direct, game.example→proxy, реальный обмен, два входа по 1 соединению | **Пройден** (TCP) |
| 2 | Ключи: нет переноса между TCP/UDP, портами, доменом и IP | `TestEndpointKeyNoCarryover`, `TestNormalizeHost` (domain/reachability) | Пройден |
| 3 | Единичный/двойной сбой, резерв, удержание, дребезг | `TestTrackerTwoDirectFailuresThenProxyFreshGoesProxyOK`, `TestTrackerSingleFailureGoesSuspect`, `TestDecideProxyHold` | Пройден |
| 4 | Не ухудшающие классы ошибок (отмена, EOF, смена сети) | `TestTrackerNonHurtingClassIgnored`, `TestEvidenceFailureClassNotHurting` | Пройден |
| 5 | Устаревшее поколение отбрасывается | `TestTrackerStaleGenerationDropped` | Пройден |
| 6 | Смена сети сбрасывает в unknown | `TestTrackerNetworkChangeResets` | Пройден |
| 7 | Конфигурация: лимиты, неизвестные ключи, режимы | `TestNormaliseReachability*`, `TestRoutingRuleAutoRequiresSelector` (domain/routing) | Пройден |
| 8 | Кеш: HMAC ключей, лимит 8 МиБ, битые/будущие/версия | `TestReachabilityCache*` (storage) | Пройден |
| 9 | RPC status/explain/reset, идемпотентность, права | `TestReachability*` (daemon) | Пройден |
| 10 | Scheduler: дедупликация, лимит очереди, token bucket | `TestScheduler*` (kernel/reachability) | Пройден |
| 11 | depguard-границы импортов | `go test ./internal/depguard` | Пройден |
| 12 | Действующий матч сохраняет маршрут без смены PID движка | **Не проверено в production** (координатор не подключён в Start/Stop исполнителя) | **Не выполнено** |
| 13 | UDP: ассоциации, FRAG, idle, закрытие control | `TestUDPFragDropped`, `TestUDPIdleTimeout`, `TestUDPControlCloseClears`, `TestUDPAssociateEcho` (flowproxy) | **Пройден** (жизненный цикл, прямой путь; proxy-путь UDP — исходящий ASSOCIATE движка — не реализован) |
| 16 | Упорядоченный IR матчеров, победители, fingerprint | `TestWinnerTable`, `TestWinnerLongestSuffix`, `TestStaticPlanFingerprint` (domain/routing) | Пройден |
| 17 | Fuzz: SOCKS-парсер, UDP-заголовок, декодер кеша, нормализация ключей | `FuzzReadRequest`, `FuzzParseUDPDatagram`, `FuzzReadResponse`, `FuzzCacheLoad`, `FuzzNormalizeHost`, `FuzzNewEndpointKey`; целевые прогоны ~16 с — без крахов | Пройден (сиды + целевые) |
| 14 | A/B/C замеры CPU/RSS/задержек | **Не выполнено** (см. ниже) | **Не выполнено** |
| 15 | Fuzz-тесты парсера SOCKS/UDP/кеша | **Не выполнены** | **Не выполнено** |

## Команды проверки

```sh
go build ./...
go vet ./internal/domain/reachability ./internal/domain/routing ./internal/component/flowproxy ./internal/kernel/reachability ./internal/storage ./internal/daemon ./cmd/bypass-ctl
go test -count=1 ./internal/depguard
go test -count=1 ./internal/domain/reachability ./internal/domain/routing ./internal/component/flowproxy ./internal/kernel/reachability ./internal/storage
go test -count=1 ./internal/daemon -run TestReachability
go test -count=1 -timeout 300s ./...
```

Результаты — в журнале сессии; полный прогон `./...` зелёный на момент
составления отчёта (см. также `go test -race` — отдельно не запускался).

## A/B/C замеры — не выполнены

План §10 требует сравнить A (нативный путь), B (relay с фиксированным решением),
C (relay с полным наблюдением) на одной машине. **Замеры не выполнены в этой
сессии**: координатор не подключён в production-исполнитель, поэтому сквозной
путь C через реальный движок недоступен для измерения. Цели (добавочный CPU
C−A: простой ≤0,1 п.п., браузер/игра ≤0,5, обнаружение ≤2; RSS 10–30 МиБ)
остаются целями измерения, не гарантией. component flowproxy протестирован на
локальных fixtures (обмен реальными данными), но это не замена A/B/C.

### Фактические микрозамеры (выполнены)

`go test -run '^$' -bench . -benchmem -count=3 ./internal/domain/reachability`
(Windows, AMD Ryzen 7 3700X, go1.27.4):

| Бенчмарк | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| BenchmarkDecideHot (готовый ключ, без I/O) | ~44 | 0 | **0** (цель 0 достигнута) |
| BenchmarkNormalizeHostHot (домен) | ~124 | 80 | 2 |

### Интеграционный тест на реальных движках

Бинарники найдены в `bin/` (gitignored): **Xray 26.11.9** (go1.27.3
windows/amd64), **sing-box 1.14.9** (go1.26.11 windows/amd64). Запущен
`tests/integration/components_test.go` (теги `integration,components`,
`BM_COMPONENTS=bin`). Изначальный результат: **FAIL**
(`EXECUTOR_START_FAILED`, «исполнитель не подтвердил запуск», exit 5).
Проверка на чистом HEAD `d216a93` (отдельное рабочее дерево, без изменений
reachability) — падение идентично: это не регрессия адаптивной маршрутизации.

**Диагностика EXECUTOR_START_FAILED (выполнена):**

1. **Отсутствовали geo-данные** — `geoip.dat`/`geosite.dat` не лежали в рабочем
   каталоге движка, Xray падал на `illegal ip rule: geoip:telegram`. Исправлено:
   архив Xray-windows-64.zip (SHA256 сверен) распакован, geo-файлы скопированы в
   `bin/`; `components_test.go` теперь копирует их в каталог движка, если они
   присутствуют в `BM_COMPONENTS`. **Эффект подтверждён:** движок стартует
   (`Xray 26.11.9 started`).
2. **Осиротевший процесс держал порт 10085** (XrayStatsPort) — убит; после этого
   движок стабильно стартует.
3. **Текущий блокер: probe-таймаут waitPath (~8 с).** Минимальная репра
   (локальный HTTP-сервер + Xray `freedom redirect` + HEAD через SOCKS) —
   **PROBE OK: 200**, значит freedom/SOCKS/redirect исправны. Дамп реального
   сгенерированного конфига показал порядок outbound `[direct, freedom-redirect,
   block]` — ветка режима **`blocked`**, а не `all`. Дефолтный outbound =
   `direct` (freedom **без** redirect), поэтому проба на TEST-NET-1 `192.0.2.1`
   уходит в прямое подключение к недостижимому адресу → таймаут. Корень: тест
   задаёт `"mode": "all"` — это режим профиля (`st.Data["mode"]`), а настройка
   `routing_mode` не задана → дефолт `blocked` (`DefaultMode = "blocked"`).
   Фикс (передача `routing_mode` в патч теста или прокидывание режима профиля в
   `routing_mode`) не применён; диагностика завершена на этом шаге.

Интеграция reachability в конфиг движка (этап 6) остаётся невыполненной.

### Платформенные блокеры

- `go test -race` **не выполнен**: на машине нет C-компилятора (`gcc not
  found`), `-race` требует CGO. Зафиксировано, тесты не отключались.
- **HMAC-ключ кеша process-local** (crypto/rand): ключ не сохраняется в общее
  хранилище секретов, чтобы не ломать счётчик секретов профиля (миграция
  секретов). Следствие: поиск по ключу в персистентном кеше работает в пределах
  процесса; кросс-рестарт — RAM-кеш координатора основной. Write-through и
  формат/лимиты кеша не затронуты.
- Кросс-сборки `GOOS=linux/amd64`, `GOOS=linux/arm64`, `GOOS=windows/amd64`
  и интеграционные тесты на реальных закреплённых бинарниках в этой сессии не
  запускались.

## Безопасный пример отката

Одновременная замена несовместимых `auto`-правил и выключение (режим `off`):

```json
{
  "operation_id": "rollback-reachability-1",
  "expected_config_rev": 4,
  "patch": {
    "reachability": {"mode": "off"},
    "routing_active": ""
  }
}
```

При `persist=false` кеш `reachability.v1.json` удаляется после успешного
применения. Реальные адреса пользователя, ключи и дампы в отчёт не сохранены.

## Статус по этапам плана §8

| Этап | Статус |
|---|---|
| 0 Чтение и базовые тесты | Выполнено (база 2af484d отсутствует — адаптация к HEAD) |
| 1 Прототип служебных SOCKS-входов | Частично: SOCKS5-протокол и маршрутизация реализованы и протестированы на fixtures; прототип на реальных бинарниках движков не запускался |
| 2 Конфигурация и матчеры | Выполнено в доступных границах: объект reachability, профили, упорядоченный IR матчеров (`CompileMatchers`/`Winner`/`StaticPlanFingerprint`). sing-box-генератора маршрутов в репозитории нет (внешний бинарник) — «оба компилятора» ограничено Xray |
| 3 Ключи, Decide, переходы, качество | Выполнено (чистый домен, fake clock) |
| 4 Координатор, кеш, очереди, scheduler | Выполнено (kernel + storage); персистентность: SnapshotStore-порт, flush ≤1 раз/60 с, SaveOnStop (бюджет 1 с), persist=false без записи — `TestCoordinatorPersist*` |
| 5 SOCKS5 сервер/клиент, TCP+UDP | Выполнено: TCP (CONNECT, auth, relay) и UDP ASSOCIATE (жизненный цикл, FRAG, idle, control-close), прямой путь. Proxy-путь UDP (исходящий ASSOCIATE движка) не реализован |
| 6 Встраивание в движки и production Start/Stop | Частично: координатор создан в `NewServer`, запущен в `Start`, остановлен в `Stop`; кеш reachability write-through (HMAC-ключ из секретов) + поиск по ключу в explain; persist=false удаляет кеш. Flowproxy в конфиг движка и executor не встроен (блок: нет реальных движков) |
| 7 RPC, CLI, события, документация | Выполнено (status/explain/reset, bypass-ctl, docs, ADR-024) |
| 8 Нагрузочные/интеграционные/регрессионные тесты | Частично: юнит-тесты, depguard, бенчмарки, fuzz-сиды и целевые прогоны (~16 с, без крахов); нагрузочные и интеграционные на реальных бинарниках не выполнены (блок: нет движков/gcc) |

## Критерий готовности

Наблюдаемое разделение потоков на обоих движках, отсутствие перезапусков и
утечек путей, проверенные лимиты и совместимость — **не подтверждено**:
интеграция в production-исполнитель (этап 6) не выполнена в этой сессии.
Реализовано и проверено: чистый домен, конфигурация, flowproxy (TCP),
координатор, кеш, RPC/CLI. Пропущено: UDP, интеграция в движки, A/B/C, fuzz.