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

## P1 · Честные измерения и выбор VPN (V1–V5) — частично

Симптом: `initAlternates` отбрасывал узлы без TCP; HTTPS TTFB записывался в
`quality.Metrics.RTTMS`; `PlanFlow` запускал HTTPS-сравнение для UDP-ключа.

Исправление (`internal/daemon/alternate.go`):
- `AlternateExit.Protocols` заполняется из метаданных узла; в реестр попадают и
  UDP-only узлы (пустой список = legacy TCP), но в HTTPS-сравнении участвуют только
  узлы с tcp;
- `compareVPN` возвращается сразу для `k.Protocol != "tcp"` (UDP не выбирается по
  HTTPS; доверенного UDP-ответчика нет → unknown → текущий выход сохраняется);
- TTFB больше не подменяет RTT: `RTTMS` остаётся неизвестным, оценка — только по
  подтверждённой приёмником скорости, общая цель пары = max(goodput base, candidate),
  100×min(1, goodput/цель); TTFB используется лишь как порог переключения.

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| V1 одинаковый RTT/разный TTFB, нет подмены; UDP не по HTTPS | PASS (структурно, unit) | `TestV1UDPNotChosenByHTTPSTTBF`, `TestPhase2SelectsFasterReceiver`, `TestAlternateMeasuredVPN` | реальный транспортный RTT пассивно не снимается (RTTMS unknown) |
| V2 перестановки/дубли/точные потери UDP (EWMA jitter 1/16, ≥5 пар, ≥30 пакетов, свежесть 120с) | NOT_RUN | — | нет UDP-ответчика с seq/сессией и метрик потерь/джиттера; пассивные данные не подключены |
| V3 быстрее TCP A, стабильнее UDP B, разные решения для одного IP | PASS (разные ключи transport tcp/udp), NOT_RUN (UDP B по пассивным метрикам) | `TestV1UDPNotChosenByHTTPSTTBF` | UDP-измерение качества отсутствует |
| V4 деградация goodput на 40с, новый TCP через B, открытый на A | NOT_RUN | существующий `quality.Score/Rank`/SwitchBudget не менялись | сценарий 8 МиБ/с→1 КБ/с не прогонялся |
| V5 запрет автоматики, устаревшие образцы, одинаково плохие каналы, смена сети | NOT_RUN | — | не реализовано в этой сессии |

## P1 · Каталог без привязки к сервисам (C1–C4)

NOT_RUN. `policy_fallback.go` по-прежнему использует LastAppliedYouTube/Discord и
общие hysteresisActions/hysteresisSince; карта по stable group ID, единый адаптер
совместимости и devcheck-запрет именных условий не сделаны. `Last*` поля остаются
источником для legacy-групп A/B.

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
  `tools/lab/bench` не изменялись.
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
