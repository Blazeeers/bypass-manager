# final-four-recheck — журнал контрольной ревизии b09f795

База: `b09f7950452b0590c90793b2b59a0d7eabfc1d4f` (HEAD == origin/Go-migration на старте).
Окружение: Windows 11, PowerShell 7, Go 1.27.4 windows/amd64; нет gcc (race локально недоступен),
нет Linux/VM и реальных VPN; привилегированные операции на основной машине не выполняются.

Формат: критерий — симптом → тест → исправление → команда → наблюдение → SHA → остаток.
Статусы: PASS (локально доказано), FAIL, BLOCKED (нет среды), NOT_RUN.

## Исходные проверки (до правок)

- `go test -count=1 -timeout 300s ./...` (лог `bm-recheck/baseline-unit.txt`): FAIL —
  `internal/supervisor TestSupervisor_RealWorkerGracefulStopNoProcessAfter`
  («штатная остановка вернула supervisor: лимит перезапусков исчерпан»); все прочие пакеты ok.
  Это исходный сбой окружения/таймингов supervisor, к правкам отношения не имеет.
- `go vet -tags 'integration components' ./...`: PASS (exit 0).
- Воспроизведение T1: `go test -count=1 -run '^TestReviewSplit$' ./internal/daemon` до правок →
  `tun_split accepted but adaptive session is nil` (FAIL).

## P0 · tun_split до исполнителя (T1–T4)

Симптом: settings.patch принимает `capture_mode=tun_split`, `buildRoutingInput` даёт
`TunSplit=true, TunEnabled=false, AdaptiveAll=true`, но `newAdaptive` возвращал nil из-за
`cfg.TunEnabled`; `confirmSessionExecutor` передавал `FullTunnel = settings.TunEnabled`
(т.е. split становился полным туннелем).

Исправление:
- `internal/domain/config/config.go`: `Input.CaptureMode()` (tun_split→tun_full→existing_proxy) и
  `Input.FullTunnel()` = `TunEnabled && !TunSplit` (только строгий режим).
- `internal/domain/routing/settings.go`: `Settings.Capture()`, `ValidateCapturePatch` —
  конфликтующие явные `tun_enabled`+`capture_mode` в одном патче отклоняются.
- `internal/daemon/settings.go`: проверка конфликта в `handleSettingsPatch`.
- `internal/daemon/adaptive.go`: `newAdaptive` не блокирует split; full/all по-прежнему без сессии;
  split с ручной политикой (reachability off) не становится `all_captured`.
- `internal/daemon/executor.go`: `ExecutorCandidate.CaptureMode`; `FullTunnel` только из
  `routingInput.FullTunnel()`; ошибка `capability_missing` от платформы → `reason_code=capability_missing`.
- `cmd/bypass-manager/executor.go`, `external.go`: режим захвата передаётся явно; `tun_full`
  без adaptive; `tun_split` с собственным TUN узла отклоняется до изменений системы;
  `tun_split` идёт в `openSplitTunnel`; ошибка режима — до загрузки узла.
- `cmd/bypass-manager/capture.go`, `tunnel_windows.go`, `tunnel_other.go`: `openSplitTunnel`
  возвращает `capability_missing` на Windows и не-Windows, пока нет привязки исходящих сокетов
  движка к физическому выходу (защита от рекурсивного захвата direct). Маршруты не трогаются.

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| T1 TestReviewSplit | PASS | `go test -count=1 -run '^TestReviewSplit$' ./internal/daemon` до: FAIL («session is nil»), после: ok | — |
| T2 исполнитель получает split+adaptive, full строгий | PASS (daemon-кандидат), PASS (cmd-валидация) | `TestReviewSplitCandidateAndFullStrict`, `TestReviewCaptureModeConflict`, `TestReviewSplitPlatformRefusal`, `TestReviewUnknownCaptureRejected` | платформенный запуск split = capability_missing (см. T3) |
| T3 приложение без прокси → две цели через разные выходы (TCP+UDP, по журналам получателей) | BLOCKED (Windows и Linux) | `openSplitTunnel` отказывает `capability_missing` до системных изменений; реальные получатели в разных выходах не запускались | нужна VM/привилегии + привязка сокетов движка к физическому интерфейсу |
| T4 DNS/IPv6, отказ, повторная остановка, без утечек и чужих изменений | BLOCKED (Windows и Linux) | защитный отказ до изменений; реальный TUN не поднимался | нужна изолированная VM; сценарий — `tools/lab`/CI wintun-live |


## P0 · UDP под непрерывной нагрузкой (U1–U6)

Симптом: оценка молчания жила в ветке ошибки `ReadFrom` (таймаут 250 мс); при
непрерывном трафике к соседней цели ветка не выполнялась. `rec.FlowID` был один на
ассоциацию; доменные цели отвергались (`parseUDPDatagram`); `EventActionRequired` не
доходил до шины демона; отказ выхода не исключался из нового решения политики.

Исправление (`internal/component/flowproxy/udp.go`, `server.go`, `socks.go`):
- чтение клиентских датаграмм вынесено в горутину→канал; главный цикл владеет таблицей
  и по таймеру (ближайший срок окна, ≤250 мс) выполняет общий проход оценки независимо
  от чтения;
- ключ привязки — `udpDest{host, port}` (домен или IP), у каждой привязки свой
  generation, lease-FlowID (первая привязка сохраняет FlowID ассоциации для старых
  наблюдателей), события open/first_reply/close по привязке;
- окна: clamp(4×SRTT, 2с, 10с), неизвестный RTT → 0 → 2с; считаются дельты
  sentWin/replyWin; три пустых окна с новым спросом → suspect; пауза (sentWin=0)
  сбрасывает серию; однонаправленный неизвестный протокол не становится suspect;
- suspect не закрывает привязку; при следующей попытке приложения она переоткрывается
  через Decide с `Request.Avoid` (исключение отказавшего тега на cooldown 60с), старые
  ответы отсекаются `closed`/поколением; пользовательские датаграммы не переигрываются;
- транспортная ошибка записи → failed + close + avoid; строгий запрет (`RouteDecision.Strict`
  или reason=blocked) не предлагает allow_once; target/rule/ttl/revision в событии;
- домен передаётся по пути как ATYP=DOMAIN (remote DNS), ответ с IP-заголовком
  принимается по порту; проверка длины/формата имени.
- `Request.Avoid`, `RouteDecision.Strict` добавлены; cmd/adaptive фильтрует Avoid из
  решения PlanFlow и передаёт EventActionRequired в `AdaptiveSession.PublishActionRequired`
  (дедупликация, ревизия, инвалидация при смене профиля в `invalidateActions`).

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| U1 непрерывный трафик, suspect, сохранение первой цели | PASS | `TestU1ContinuousTrafficSuspectAndRecovery` (10 с, 20 мс, реальные UDP-получатели через SOCKS-релей) | — |
| U2 пауза/однонаправленный поток без ложной смены | PASS | `TestU2PauseAndUnidirectionalNoFalseSwitch` | редкие ответы (5 с) отдельным тестом не выделены — поведение то же окно/healthy |
| U3 DOMAIN/IPv4/IPv6, FRAG, чужой источник | PASS (DOMAIN, FRAG, чужой источник — существующие+новый), IPv6-цель — существующий парсер | `TestU3DomainTargetViaRemoteDNS`, `TestUDPFragDropped`, `TestUDPAssociationLiveEvents` | повреждённая длина/поздний ответ gen — покрыты кодом, отдельный тест не выделен |
| U4 блок/VPN-only/fallback off/ask_before_switch, 0 пакетов, отказ от allow_once | PASS (строгий запрет) | `TestU4StrictBlockNoPacketsAndNoAllowOnce`, `TestUDPActionRequiredOnce` | VPN-only/ask_before_switch сквозной тест через демон не выделен |
| U5 тысячи целей при лимите, освобождение после close/Retire | PASS | `TestU5ManyDestinationsBoundedAndReleased` (600 целей, лимит 128 привязок, ActiveUDP→0) | TTL-путь отдельно не измерялся |
| U6 live direct→VPN A→VPN B с настоящим PlanFlow | BLOCKED | — | нет реального адаптивного стенда с VPN; `TestUDPPerDestinationFailoverNoReplay` сохранён как relay-тест, интеграция с настоящим AdaptiveSession.PlanFlow не дописана |

Команда: `go test -count=1 -timeout 300s ./internal/component/flowproxy` → ok (99 с).

## P1 · Честные измерения и выбор VPN (V1–V5) — PASS (unit/структурно)

Симптом (до правок P1): `initAlternates` отбрасывал узлы без TCP; HTTPS TTFB
записывался в `quality.Metrics.RTTMS`; `PlanFlow` запускал HTTPS-сравнение для
UDP-ключа; выбора по классам/окнам и UDP-измерения не было.

Что сделано:
- `internal/probe/udpresponder` — протокол BMU1 (magic, session u64, seq u32, flags),
  `Responder{Policy{Drop, Delay, Duplicate, Reorder}}`, `Probe(ctx, dial, addr, cfg)`
  → `Observation{RTTMS, JitterMS, Loss, Sent, Received, Reordered, Duplicated, Pairs,
  BytesTx, BytesRx, Session, At, Err}`; по умолчанию 30 пакетов, ≥5 пар, окно
  переупорядочивания 100 мс, свежесть 120 с, EWMA jitter 1/16, 32 Б payload,
  бюджет 64 КиБ; отмена контекста не вешает пробу.
- `internal/domain/quality`: `profile.go` — валидируемый профиль классов
  (`realtime` 40/30/30/0, `bulk` 10/5/15/70, `general` 30/15/25/30; `Bad*`,
  `GoodputGoalBps`, `Required{AnyOf, MinMetrics}`), `ScoreProfile`/`CommonMetrics`/
  `ScoreGroup` (одно подмножество метрик, перенормировка весов, 100×min(1, goodput/цель);
  у `general` минимум одна взвешенная метрика — TCP-замер даёт только goodput).
  `score.go`: `Candidate.Transport/WindowID`, `RankConfig.Profile/RequireWindows/
  Degraded/MinGainPctDegraded 25/ClassMinGoodput`, одно `WindowID` = одно наблюдение,
  переход — 3 РАЗНЫХ окна, ≥20 % и ≥5 баллов; при `Profile==nil` — прежний legacy-путь.
  `passive.go`: `TrackerConfig`, `OnUDPObservation`, `Quality(key, now)` — RTT/Jitter
  валидны при ≥5 парах и свежести 120 с, Loss — при ≥30 пронумерованных пакетах.
- `internal/daemon/exit_registry.go` — единый реестр кандидатов (TCP/UDP, движок,
  пакет и срок, pinned/explicit, ready/draining, аренды, тег поколения); `udp:true`
  добавляет UDP и при дефолтном `protocols:["tcp"]`, TCP-only выход UDP не выигрывает.
- `internal/daemon/quality_udp.go` — UDP-цель только из данных
  `st.Data["quality_udp_target"]` (доверенный ответчик, не адрес потока и не игровые
  серверы), проба через dial выхода, `Reserve(MaxBytes)/Commit`, 128 КиБ/6 с на
  TCP-образец, глобальный троттл 30 с, ≤2 проб (`MaxReady`); нет цели/профиля →
  `unknown` с причиной (`no_udp_target`, `udp_unsupported`, `no_profile`,
  `invalid_profile`, `budget_*`).
- `internal/daemon/alternate.go` — `states map[quality.Key]*RankState`, `samples`,
  `cycles`, `gen`, `stopComparison/resetRankStates`; `compareVPNMode` (TCP → HTTPS
  goodput; UDP → UDP-проба), `compareExitsMode` (профиль, `RequireWindows`, `Degraded`
  при отказе узла/деградации ≥25 % + минимум класса), рекомендация отдельно от
  применения (`resolveExitDecision`: при `switch_allowed=false`/`pinned` только
  `recommend` + `node.recommended`), отмена и отбрасывание поздних результатов по
  `gen` при смене настроек/сети/stop.
- `internal/daemon/{settings.go,quality_degrade.go,quality_sample.go,node_router.go,
  adaptive.go}` — настройки `quality_profile` и `quality_udp_target` с валидацией и
  сбросом состояний при изменении; деградация proxy → ускоренное сравнение с учётом
  лимита ротации; `node_router` передаёт `Profile/Transport/WindowID/RequireWindows`.
- `cmd/bypass-manager/adaptive.go` — `ConfigureExitsWithUDP(..., nil)`.

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| V1 одинаковый RTT/разный TTFB, нет подмены; UDP не по HTTPS | PASS (unit) | `TestV1UDPNotChosenByHTTPSTTBF`, `TestPhase2SelectsFasterReceiver`, `TestAlternateMeasuredVPN` | реальный транспортный RTT пассивно не снимается (`RTTMS` unknown) |
| V2 перестановки/дубли/точные потери UDP (EWMA 1/16, ≥5 пар, ≥30 пакетов, свежесть 120с) | PASS | `TestV2UDPReorderDuplicatesLoss` (Loss ровно 4/30, дублей 2, перестановки ≥1, свежесть 120/121 с), `TestJitterEWMAExact`, `TestProbeMinimumsGateMetrics`, `TestProbeCancelDoesNotHang`, `TestProbeDialErrorAndBudget` | боевой UDP-пробинг через SOCKS-релей выключен (`udpDial=nil`): в проде UDP-ветка даёт `udp_unsupported`; протокол доказан на loopback |
| V3 быстрее TCP A, стабильнее UDP B, разные решения для одного IP | PASS (unit) | `TestV3TCPSpeedVsUDPStability`, `TestV3UDPProbeThroughExitAndBudgets` | сравнение по ключу `host:port` + транспорт; один ключ за 30-с цикл |
| V4 деградация goodput на 40с → 1024Б/с на 60с, новый TCP через B, открытый на A | PASS (unit/структурно) | `TestV4StablePingThenBandwidthDrop` (`evaluateQuality` → `compareExitsMode(degraded=true)` → `selectedExit`/`PlanFlow` нового потока) | открытое соединение не перепланируется; автоперезапуск движка (`pool.Switch`) в бою не работает — переключение только для новых потоков; сценарий на реальном транспорте не гонялся |
| V5 запрет автоматики, устаревшие образцы, одинаково плохие каналы, смена сети | PASS (unit) | `TestV5AutoForbiddenStaleSamplesBadChannelsNetworkChange` (4 подтеста), `TestReviewLegacyExitRespectsAutomationGates`, `TestReviewLateResultAfterNetworkChangeAndConfigureExits`, `TestReviewDegradedRespectsRotationBudget` | `KindDown` в классификаторе отсутствует — `urgent=true` проверен прямым вызовом; `-race` недоступен |

## P1 · Каталог без привязки к сервисам (C1–C4) — PASS (unit/структурно)

Что сделано:
- `internal/kernel/routing/state.go` — `GroupState{Intent, Applied, Desired, User,
  Reason, Need, Forced, MismatchMS, LastSuccessMS, CooldownUntilMS}` и
  `GroupStates map[string]GroupState`; `compat.go` — единый адаптер
  (`MigrateLegacyGroups`, `LegacyView`, `legacyForced`, `GroupPathVPN`, `AdaptGroup`);
  `policy_fallback.go` — один цикл по `PlannedGroups()` с `ordered_paths` (включая
  3-й путь) и проверкой возможностей, per-group grace 45 с и cooldown 30 с,
  `st.Forced` для legacy пересчитывается каждый такт из текущих настроек, точный
  запрет/свой узел/`fallback off` сильнее автоматики.
- Демон: `routing_planner.go` — `routingPlanBudget.Groups` с миграцией из legacy,
  один общий `ActReconfigureXray` на такт, применение по группам, подтверждение
  `Applied=Desired` после успеха, откат `pending` при расхождении и после неудачного
  reconfigure; `routing_groups.go`, `routing_input.go`, `routing_loop.go`,
  `health.go`, `adapters.go` — без `switch g.Legacy`; `EffectiveRouting.Groups`.
- `internal/domain/config/config.go` — `Input.CatalogAuthoritative`: при `true`
  `YoutubeStreamDomains`/`DiscordStreamDomains` не добавляются в proxy/direct/bypass;
  `internal/probe/sites.go` + `targets.json` — цели проб из данных.
- `cmd/devcheck naming` — `go/ast` по `internal/kernel/routing`: идентификаторы,
  селекторы и строковые литералы по regex `youtube|discord|telegram|lastapplied|
  lastuser|mismatchsince|stream_a|stream_b|…`; исключения — `compat.go`, объявления
  полей DTO в `plan.go`, `*_test.go`; исключения выводятся в отчёт.

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| C1 третья вымышленная группа с 3 путями и сменой ID | PASS | `TestC1ThirdGroupThreePathsAndRename`, `TestC1PlannerAppliesUserGroupRename` | — |
| C2 ухудшение одной группы не сбрасывает таймер другой | PASS | `TestC2PerGroupTimersIndependent`, `TestReviewLegacyForcedRecomputedEachTick`, `TestReviewGroupConfigUsesAppliedPathInGrace` | — |
| C3 миграция, перезапуск, повторный запуск, откат | PASS | `TestC3LegacyMigrationIdempotent`, `TestC3LegacyBudgetMigrationRestartIdempotent`, `TestC3LegacyFieldsDoNotBypassPolicy`, `TestReviewRollbackAfterFailedReconfigure`, `TestReviewRollbackIdentity` | — |
| C4 совпадение решений API/Xray/sing-box/захвата; удалённый домен не возвращается | PASS (unit: ServiceRoutes, `config.BuildConfig`, sing-box compile, bypass) | `TestC4DecisionsApiXraySingBoxCaptureAgree`, `TestC4RemovedDomainNotResurrectedByFallback`; `devcheck naming` → 0 совпадений | реальный TUN-захват не поднимался; sing-box проверен через `CompileSingServiceRules`/`ServiceRoutes`, не отдельным запуском |

## P1 · приёмка (рабочая копия, не закоммичено)

- `go build ./...`, `go vet ./...` → 0.
- `go test -count=1 ./...` → единственный FAIL — известный не связанный флейк
  `internal/supervisor TestSupervisor_RealWorkerGracefulStopNoProcessAfter`
  (пакет диффом не тронут, изолированно PASS). Addressно V1–V5, C1–C4, `TestReview*`,
  `udpresponder`, `quality`, `routing`, старые `TestPlanner*`/`TestAlternate*`/
  `TestDSAutomatic*`/`TestPhase2*` — PASS; `-count=2` по V/Review/Probe/V2 — без флейков.
- `go run ./cmd/devcheck arch` → pass (234 ребра, 0 нарушений);
  `go run ./cmd/devcheck naming` → pass (0 совпадений; исключения: `compat.go`, поля DTO
  `plan.go`, `*_test.go`).
- `git diff --check` → 0 (только CRLF-предупреждения); `gofmt` — расхождений нет
  (8 файлов с CRLF не перенормированы); `t.Skip`/`|| true` в новом коде — 0.
- Ревью (`code-reviewer`): 8 замечаний 🟡 (путь в grace-такте, гейты автоматики в
  legacy-ветке, `udp:true` без protocols, счётчик `probed`, снимок под `alt.mu`,
  пробы без профиля, urgent при деградации, пересчёт `Forced`) — все закрыты и
  подтверждены повторным ревью: approve, новых 🔴/🟡 нет.
- `-race` — BLOCKED локально (нет gcc), проверяется job'ом Go CI (ubuntu, race).
- Объём: 27 изменённых + 21 новых файла поверх 24db77a; P1 ожидает коммита.

## Нагрузка D и итоговая проверка

(заполняется после прогонов)

Итоговые прогоны (после всех правок):
- `go test -count=1 -timeout 300s ./...` → FAIL только `internal/supervisor
  TestSupervisor_RealWorkerGracefulStopNoProcessAfter` (тот же исходный flake; изолированно
  пакет `ok` 3.1 с). Все остальные пакеты, включая `internal/component/flowproxy` (99–105 с),
  `internal/daemon`, `cmd/bypass-manager`, — ok.
- `go vet -tags 'integration components' ./...` → 0.
- `go test -tags integration -count=1 -timeout 180s ./tests/integration` → 0.
- `go test -tags lab -count=1 -timeout 180s ./tools/lab/...` → 0.
- `go run ./cmd/devcheck arch` → pass (229 рёбер, 0 нарушений); `parity` → pass.
- `GOOS=windows GOARCH=amd64 go build ./...` → 0; `GOOS=linux GOARCH=amd64 go build ./...` → 0.
- `go test -race ...` → BLOCKED локально: `go: -race requires cgo; enable cgo by setting CGO_ENABLED=1`
  (gcc отсутствует); проверяется job'ом Go CI (ubuntu, race).
- Нагрузочный сценарий D (bench с настоящим PlanFlow, двумя приёмниками, задержкой,
  метриками CPU/RSS/goroutines/p95/p99) — NOT_RUN: в этой сессии не реализован; A/B/C в
  `tools/lab/bench` не изменялись. (Позже D реализован в `2740dfa`, остывание massConnect — в
  `ccbb615`; полные прогоны ABC/D/long выполнены 22.12.2026 на `ccbb615` — см.
  [section5-bench-full-run.md](section5-bench-full-run.md).)
- `gofmt` измененных файлов чист; `os.Stat`/секреты не затронуты; привилегированных
  операций и изменений маршрутов основной машины не было.

## Коммиты и CI

- f4f252f — routing: carry tun_split explicitly to executor, keep full tunnel strict
- 40afcc6 — flowproxy: periodic UDP window evaluation, per-destination bindings, domain targets and action delivery
- 5a4aa68 — daemon: keep TTFB separate from RTT, never pick UDP exits from HTTPS results
- fac7c2e — test/docs (U5 relay, журнал)
- e9f5605 — test: give UDP window evaluation enough wall time under CI load (U1)
- CI на e9f5605: Go CI success (50867252546, 50867267022), Process tests success (50867252569, 50867267365),
  Windows Wintun live success (50867252594).
- Промежуточный fac7c2e: Go CI failure на ubuntu — U1 не успел за 10 с под нагрузкой (решения [direct]);
  исправлено увеличением окна отправки в тесте до 15 с, код не менялся.

### P1 (V2–V5, C1–C4) и фикс ревизий

- 1401598 — routing+quality: P1 — per-group state model, measured TCP/UDP exit selection, naming gate.
  - Приёмка: build/vet 0; `go test -count=1 ./...` — единственный FAIL известный флейк supervisor (изолированно PASS);
    адресные V1–V5, C1–C4, `TestReview*` PASS; `devcheck arch` 234 ребра / 0; `devcheck naming` 0 совпадений;
    code-reviewer: 8 🟡 закрыты и подтверждены, approve.
  - CI на 1401598: Process tests success; Go CI (ubuntu + race) FAIL — `TestExecutorChainQR07`:
    `connection.stop: ревизия настроек: ожидается 6, фактическая 8` (Linux, integration); Windows Wintun live FAIL.
- 363e98f — routing: desire change inside grace must not trigger reconfigure.
  - Причина: триггер `catalog` в `routingTickPlanner` сравнивал `prev.Groups` с желаемым путём `d.Groups`;
    отчёт здоровья менял желание группы в гистерезисе → reconfigure в обход grace → рост config_rev (6→8).
  - Фикс: `reconfigureGroups` считается до триггера, `catalog` сравнивает `prev.Groups` с применяемым кандидатом.
    Регрессия: `TestReviewDesireChangeInGraceDoesNotReconfigure` (на старом условии падал).
  - Локально: `TestExecutorChainQR07` ok 13.7 с; весь `tests/integration` ok 46.6 с; daemon 54 с ok; routing ok.
  - CI на 363e98f: Go CI push/PR success, Process tests push/PR success, Windows Wintun live success.

### Боевой UDP-диал через выход (SOCKS5 UDP ASSOCIATE) и живой loopback-стенд

- Причина: `installAdaptive` передавал в `ConfigureExitsWithUDP` `udpDial=nil`, поэтому в бою UDP-пробы
  давали `udp_unsupported`; клиента SOCKS5 UDP ASSOCIATE в `flowproxy` не было.
- `internal/component/flowproxy/upstream_udp.go` — `DialUpstreamUDP(ctx, d, up, target)`: RFC1929 → `UDP ASSOCIATE`
  → loopback BND (unspecified/`::ffff:` нормализуются, порт 0 и не-loopback отвергаются) → UDP-сокет;
  `Write` шлёт датаграмму с SOCKS5-заголовком на фиксированную цель, `Read` проверяет RSV=0/FRAG=0 и источник,
  дедлайны проброшены, `Close` идемпотентен (UDP + control). Тесты — `upstream_udp_test.go` (реальный upsRelay).
- `cmd/bypass-manager/adaptive.go` — `udpDial` идёт через `flowproxy.DialUpstreamUDP` к `upstreams[tag]`
  (приватный SOCKS-inbound движка, Xray `udp:true`); цель-имя хоста резолвится в `resolveUDPTarget` (IPv4 в приоритете).
  `sing-box` ветка не проверялась вживую; отказ ASSOCIATE → `probe_failed` (код `udp_unsupported` остался для `dialUDP==nil`).
- `internal/daemon/live_udp_xray_test.go` (`//go:build live_udp`, `TestLiveUDPSelectionThroughRealXray`):
  настоящий `F:\Plugins\bypass-tray\bin\xray.exe` (SHA-256 `1ca7a2cf…` сверяется), два socks-inbound 127.0.0.1
  с auth и `udp:true`, freedom+redirect на Go-форвардеры (A режет каждый 3-й пакет, B чистый), udpresponder BMU1,
  боевые `ConfigureExitsWithUDP` + `compareUDPExits`; всё только loopback, системный прокси/TUN не трогаются.
  - Прогон (×2 + ревьюер): PASS 4.6 с; `selected="alt-b"`, `lossA=0.3333`, `lossB=0.0000`, RTT/Jitter B валидны,
    lossy 90→60, clean 90→90, responder 150, `budgetUsed=16500`, `dialCalls=6`; после — Xray остановлен, temp удалён.
  - Приёмка: build/vet 0; flowproxy 101 с; daemon 47–48 с; `devcheck arch` 235/0; `naming` 0; `gofmt` чисто.
  - Ревью: approve; 🟡 (цель-имя хоста в `ParseAddrPort`) закрыт `resolveUDPTarget` + `TestResolveUDPTarget`;
    остаток `udpDial==nil` — только в тесте `quality_p1_test.go`.
- Не закрыто: боевой путь через реальный VPN-выход (VLESS/TLS) не гонялся — стенд доказывает механику ASSOCIATE
  на живом Xray; `sing-box` socks-inbound не проверялся; IPv6-loopback живьём не проверялся; `-race` локально недоступен.

### Итоговая проверка §5 на 8552e47 (tester, независимо)

HEAD `8552e47b1f26ec75ef405066aec6544417c3c8b7`, дерево до и после чистое.

| Команда | Exit | Итог |
| --- | --- | --- |
| `git diff --check` | 0 | чисто |
| `gofmt -l .` | 0 | 506 файлов в списке — все только из-за CRLF (`listed=506 withoutCR=0`); на 6 изменённых в 8552e47 `.go` — пусто |
| `go mod verify` / `go mod tidy -diff` | 0 | `all modules verified` / пусто |
| `go run ./cmd/devcheck arch` | 0 | 235 рёбер, 0 нарушений, `result=pass`, 935 мс |
| `go run ./cmd/devcheck parity` | 0 | `result=pass` (362 строки, `DIVERGENCE_OK: 0`, `NOT_STARTED: 305`) |
| `go vet -tags 'integration components' ./...` | 0 | пусто |
| `go test -count=1 -timeout 300s ./...` | 1 | 110 с; единственный FAIL — известный флейк `internal/supervisor TestSupervisor_RealWorkerGracefulStopNoProcessAfter` (`real_worker_test.go:81: лимит перезапусков исчерпан`); изолированный пакет — `ok` 3.0 с |
| `go test -tags integration -count=1 -timeout 180s ./tests/integration` | 0 | `ok` 42.8 с |
| `go test -tags lab -count=1 -timeout 180s ./tools/lab/...` | 0 | `ok` 0.45 с |
| `GOOS=windows GOARCH=amd64 go build ./...` / `GOOS=linux GOARCH=amd64 go build ./...` | 0 / 0 | 2 с / 6 с, дерево чистое |
| `go test -tags live_udp -count=1 -run TestLiveUDPSelectionThroughRealXray ./internal/daemon/` | 0 | PASS 4.61 с; `selected="alt-b"`, `lossA=0.3333`, `lossB=0.0000`, `lossy 90→60`, `clean 90→90`, `budgetUsed=16500`, `dialCalls=6`; новых процессов Xray нет |
| `go test -count=1 -run TestResolveUDPTarget ./cmd/bypass-manager/` | 0 | `ok` 0.13 с |

Не запускалось осознанно: `-race` (нет gcc/cgo — BLOCKED, делается job'ом Go CI на ubuntu). Тяжёлые профили bench (полный ABC, D и long, `tools/lab/bench -scale 1 …`) в этой сессии не гонялись, но выполнены позже, 22.12.2026, на `ccbb615` (`EXIT=0` — штатное завершение; итог ABC — 15/3/2, не PASS) — см. [section5-bench-full-run.md](section5-bench-full-run.md).

### Статус пунктов плана (итог после 8552e47; строки bench ABC/D/long добавлены 22.12.2026 по `ccbb615`)

| Пункт | Статус | Чем подтверждён |
| --- | --- | --- |
| T1 TestReviewSplit | PASS | `TestReviewSplit`; было FAIL до фикса |
| T2 Split+adaptive | PASS | `TestReviewSplitCandidateAndFullStrict`, `TestReviewCaptureModeConflict`, `TestReviewSplitPlatformRefusal`, `TestReviewUnknownCaptureRejected` |
| T3 Split-туннель через Xray | BLOCKED | нет VM/TUN; `openSplitTunnel` → `capability_missing` |
| T4 TUN-жизнь (DNS/IPv6/утечки) | BLOCKED | нет TUN/админ-стенда; CI wintun-live |
| U1–U5 | PASS | `TestU1…`, `TestU2…`, `TestU3…`, `TestU4…`, `TestU5…` |
| U6 live VPN A↔B | BLOCKED | нет реальных VPN-выходов; relay-тест есть |
| V1–V5 | PASS | `TestV1…`, `TestV2…`, `TestV3…`, `TestV4…`, `TestV5…` |
| C1–C4 | PASS | `TestC1…`, `TestC2…`, `TestC3…`, `TestC4…`; `devcheck naming` 0 |
| -race | BLOCKED локально | нет cgo/gcc; Go CI job (ubuntu, race) |
| bench D | PASS | полный прогон 22.12.2026 на `ccbb615` (scale 1, 3 повтора, 8 сценариев, `EXIT=0`): 21/21 «да» — [section5-bench-full-run.md](section5-bench-full-run.md) |
| bench ABC | FAIL (ориентиры не достигнуты: 15 «да», 3 «нет», 2 «н/п» из 20) | полный прогон 22.12.2026 на `ccbb615` (scale 1, 3 повтора, 7 сценариев, `EXIT=0`): «нет» — idle CPU C 0.1172 п.п. при ≤ 0,1; browser C−B 2.3972 п.п. при ≤ 0,5; video C−B 0.6509 п.п. при ≤ 0,5; «н/п» — bulk (числовой ориентир не задан) и throttle «B держит стабильный путь при падении A» (Decide фиксирован). Не PASS — [section5-bench-full-run.md](section5-bench-full-run.md) |
| bench long | PASS (4/4) | прогон `-long` A/B/C/D 22.12.2026 на `ccbb615` (scale 1, 1 повтор, `EXIT=0`): 4/4 «да» — [section5-bench-full-run.md](section5-bench-full-run.md) |

Примечание к bench ABC: три ориентира не достигнуты (медианы по 3 повторам, [min..max] — в файле
[automation-lab-full-abc.md](automation-lab-full-abc.md)): idle CPU C 0.1172 [0.0260..0.7031] п.п. при пороге ≤ 0,1;
browser C−B 2.3972 [1.3549..4.5078] п.п. и video C−B 0.6509 [-0.0781..3.5927] п.п. при пороге ≤ 0,5.
За PASS это не выдаётся.

Живые блокированные пункты требуют внешнего ресурса: VM с TUN-стендом (T3/T4), реального VPN-выхода (U6). Всё, закрываемое кодом, закрыто и запушено.
