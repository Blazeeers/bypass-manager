# TUN readiness — журнал готовности (§1, §2 и далее)

Дата: 22.12.2026. Ветка: `Go-migration`, база `d2f7677` (правки §4 — от базы `2e54fa7`, §5 — от `d2f7677` — в рабочем дереве, не закоммичены; записи §2/§3 относятся к базе `538fa69`).

Обновление 23.12.2026 (HEAD `4291a99`): адаптер совместимости UDP ASSOCIATE
(`internal/component/flowproxy/adapter.go`) и Engine Capabilities
(`internal/component/capabilities.go`) реализованы в `f8d94ac`/`4291a99`;
SKIP для xray в opt-in split-лаборатории снят. Ограничение Xray 26.11.9
(п. 6 «Ограничений») обойдено адаптером и не является открытым ограничением
продукта; opt-in CI-прогон run 51254307372 (head `4291a99`) зелёный — см. §7.

Статусы:

- **PASS** — проверено исполнением: локально командой (вывод в «Проверках») или
  live-прогоном в CI (ссылка и дословные PASS-строки ниже).
- **WILL RUN** — тест/сценарий написан и компилируется, но live-прогон ещё не
  выполнялся (нужен Linux/TUN или одноразовый Windows с админом).
- **BLOCKED** — проверить нельзя по указанной причине.
- **ОГРАНИЧЕНИЕ** — поведение осознанно не реализовано и описано в «Ограничениях».

## §0. Таблица

| ID | Исходное поведение | Тест | Ожидаемый результат | Факт | Среда | Статус | Причина |
| --- | --- | --- | --- | --- | --- | --- | --- |
| §1.0 | `linuxBridgeSpec` передаёт `mode/dir/registry/name/iface/managed/leased`; `net.Interface.Index` не передаётся — интерфейс ищется по имени (`net.InterfaceByName`) | чтение `cmd/bypass-manager/tunnel_linux.go`, `TestLinuxFullBridgeConfig` | контракт общий для full и split; имя TUN — отдельное поле `name` | unit PASS; live-сценарий использует тот же путь (TestFullTunnelIsolated PASS) | Windows локально / ubuntu CI | PASS | — |
| §1.1 | Linux full bridge: TUN `bypass-tun-<4hex>`, `198.18.0.0/30`, mtu 1400, gvisor, `auto_route`, `route_exclude_address=[127.0.0.0/8, 198.18.0.0/30]`, SOCKS на `127.0.0.1:port`, IPv4-only | `TestLinuxFullBridgeConfig` | только loopback и подсеть моста исключены; приватные сети/DNS/адрес сервера не исключены; IPv6 адресов нет | unit PASS | Windows локально | PASS | — |
| §1.2 | Preflight: non-root, нет `/dev/net/tun`, включён IPv6, нет iface, занято имя моста, занят `198.18.0.1` — отказ `capability_missing` до изменения сети | `TestLinuxFullPreflightRefusals`, live-подтесты `TestFullTunnelIsolated` | отказы без маршрутов/TUN и без утечки | unit PASS; live PASS: `PASS busy address/name and IPv6 preflight refusals`; `PASS cancelled start cleaned up: проверка сетевого пути не прошла` | Windows локально / ubuntu CI (run 51047842043, job linux) | PASS (unit), PASS (live) | — |
| §1.3 | Реальный трафик через мост: TCP/UDP/DNS через мост, DNS re-resolution, недоступный VPN-выход не даёт direct-утечки, IPv6-egress закрыт | `TestFullTunnelIsolated` (два netns, реальный sing-box TUN) | TCP/UDP/DNS — `PROXIED`, direct-счётчики 0; при down proxy трафик не уходит напрямую | live PASS: `PASS TCP/UDP/DNS and DNS re-resolution through real sing-box TUN; stats={TCPProxied:5 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}`; `PASS unavailable VPN exit caused no direct traffic; stats={TCPProxied:6 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}`; `PASS domain-named VPN server resolved through pinned direct DNS; stats={TCPProxied:3 TCPDirect:0 UDPProxied:0 UDPDirect:0 DNSProxied:0 DNSDirect:6 ProxyUp:true}`; `PASS full-tunnel lab complete; stats={TCPProxied:74 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}` | ubuntu CI (`linux-guard.sh`, run 51047842043, job linux) | PASS (live) | — |
| §1.4 | Остановка/повтор: SIGTERM моста, SIGKILL моста, падение main engine, отмена ctx до готовности, busy address/name, IPv6 refusal, идемпотентный повторный stop, 20 циклов start/stop | `TestFullTunnelIsolated` | сессия замечает выход, lease свободен, TUN/процессов нет, снимки netns совпадают с baseline | live PASS: `PASS bridge exit stopped engine and restored network state`; `PASS bridge SIGKILL cleaned policy rules and interface`; `PASS engine crash released bridge and restored network state`; `PASS cancelled start cleaned up: проверка сетевого пути не прошла`; `PASS busy address/name and IPv6 preflight refusals`; `PASS 20 start/stop cycles with no leftover interface/rules/process/lease` | ubuntu CI (run 51047842043, job linux) | PASS (live) | — |
| §1.5 | При SIGKILL/панике моста `Child.StopBridge()` видит `!Alive()` и ничего не делает: `ip rule` с `lookup 2022` (и остальные правила блока auto_route) остаются | `TestBridgeRuleParserAndDiff`, `TestWaitBridgeContextCancelled` (unit); SIGKILL-подтест `TestFullTunnelIsolated` (live) | release после `waitInterfaceGone` удаляет только появившиеся за сессию правила блока sing-box (`pref 9000..9010`) и таблицы `2022`, не трогая чужие/базовые; при ошибке удаления release возвращает ошибку | unit PASS; live PASS: `PASS bridge SIGKILL cleaned policy rules and interface` | Windows локально / ubuntu CI (run 51047842043) | PASS (unit), PASS (live) | — |
| §1.6 | DNS движка не закреплён: `pinFullExits` правил только outbounds; DNS-серверы без `detour` и системный резолвер после установки TUN ушли бы в мост | `TestFullTunnelPinSingBoxDNS`, `TestParseResolvNameservers` (unit); доменный адрес VPN-сервера в `TestFullTunnelIsolated` (live) | sing-box: серверы `dns.servers` без `detour` получают `detour=bypass-pin-dns` (direct-outbound с `bind_interface`); чужие `detour` не меняются; при отсутствии `dns` и доменном `server` у outbound добавляются IPv4 nameserver-ы из `/etc/resolv.conf` с `domain_resolver` | unit PASS; сгенерированный конфиг проходит `sing-box 1.14.9 check`; live PASS: `PASS domain-named VPN server resolved through pinned direct DNS; stats={TCPProxied:3 TCPDirect:0 UDPProxied:0 UDPDirect:0 DNSProxied:0 DNSDirect:6 ProxyUp:true}` (DNSDirect:6 — разрешение имени сервера закреплённым direct DNS, не через мост) | Windows локально / ubuntu CI (run 51047842043) | PASS (unit), PASS (live) | — |
| §1.7 | Снимки netns ловили DAD-флаги (`tentative`/`optimistic`/`dadfailed`) и не видели таблицу 2022; cleanup оставлял хост-имена veth | `tools/lab/linux-guard.sh`, `labStripVolatile`, `labNetnsSnapshot`, `TestFullTunnelIsolated` | `accept_dad=0` на veth-c/veth-x до `link set up`; волатильные ключи вычищаются; route-снимки с `table all`; cleanup удаляет veth-c/veth-x | live PASS в составе `TestFullTunnelIsolated (16.67s)`: снимки netns сравниваются с baseline после каждого сценария; `PASS bridge SIGKILL cleaned policy rules and interface`, `PASS 20 start/stop cycles with no leftover interface/rules/process/lease`; `bash -n` PASS | ubuntu CI (run 51047842043) | PASS (live) | — |
| §1.8 | Системный kill switch отсутствует: удержание — только `auto_route` sing-box (TUN default route + правила); firewall-блокировки после выхода моста нет | анализ `linux_fulltunnel.go`, `tunnel_linux.go`, `sing-tun` | при штатной остановке правила снимает sing-box; при SIGKILL моста — release; при SIGKILL демона правила могут остаться | зафиксировано как ограничение | — | ОГРАНИЧЕНИЕ | системный kill switch вне §1, не реализован |
| §2 | Windows `tun_split` (Wintun) live-стенд: реальный исполнитель через обычный контракт и штатный helper, два движка, правила целей A/B direct↔VPN, принудительный VPN и запрет fallback, локальный direct-ответчик с журналом, остановка helper и движка, смена профиля, 20 циклов; белый список служб elevated-helper (`bypass-manager`); отдельно — драйвер Wintun и два host-маршрута | `TestWindowsSplitLab` (`windows && integration && components`, `BM_SPLIT_LAB=1`), `tools/lab/live-wintun-split.ps1`, job `split` (только `workflow_dispatch`, input `run_split_lab=true`); unit: `internal/helper` (строгая схема + `TestServiceAllowlist`/`TestExecuteRejectsForeignSchema`), `internal/platform/windows` (UAC/делегирование), `TestSystemElevatedTrigger` (зеркальный белый список служб/TUN-имён); отдельно driver job: `live-wintun.ps1` + `TestExternalComponents/WindowsTUN` | снимки Get-NetAdapter/Get-NetRoute/Get-NetIPInterface/Get-DnsClientServerAddress до/после; после каждого цикла состояние совпадает с baseline; helper не принимает произвольные команды/поля/конфиг и службы ОС (`mpssvc`, `Dnscache` и др.) — только `bypass-manager`; нет компонента/занято имя — отказ до захвата; журнал стенда фиксирует фактический выход A/B (VPN-выход и direct-ответчик); loopback relay доступен; UAC отказ даёт типизированную ошибку | unit/compile PASS: `go test ./internal/helper ./internal/platform/windows ./cmd/bypass-manager` ok, `go test ./internal/daemon` ok (48.951s), `go test -c -tags "integration components" ./tests/integration` ok, `go vet -tags "integration components" ./...` ok, PS-синтаксис ok в pwsh 7 и 5.1, исполнение требует pwsh 7 (`#requires -Version 7.0`), реальный `helper` отвергает `service_start mpssvc`/`service_stop Dnscache`; live-стенд `TestWindowsSplitLab` в этом сеансе НЕ запускался (локально нет прав администратора); PASS в opt-in CI `split` (run 51254307372, head `4291a99`, 23.12.2026): `TestWindowsSplitLab` ok 343.33s (sing-box 159.78s, xray 167.40s), 20 циклов start/stop на движок со снимками baseline — см. §7. Драйвер/два маршрута в CI (2b2a7ca, run 51047842043, job driver) PASS: `PASS Wintun: create, session, adapter visible after reply, remove`, `--- PASS: TestExternalComponents/WindowsTUN (4.22s)`, `PASS default routes preserved; test routes removed` | Windows локально (unit/compile) / windows-2022 opt-in job `split` | PASS (unit/compile), PASS (live CI 51254307372), BLOCKED локально | локально процесс без прав администратора (`IsInRole(Administrator)=False`), UAC-запуск helper не управляется неинтерактивно; live split-стенд подтверждён opt-in CI |
| §3 | Прозрачный UDP и регрессии игровых соединений: flowproxy (независимая оценка/ID целей/события привязок), Linux netns (full IPv4-серия UDP и split IPv4/IPv6 UDP), Windows tun_split (реальные sing-box/xray, обычный UDP-сокет через TUN, два управляемых UDP-ответчика direct/VPN, запрет) | unit: `TestUDPBindingEventsCarryPerTargetDecision`, `TestUDPBindingIdleCloseOnceWhileOtherTargetActive`, `TestUDPBindingCloseOnceOnErrorEpochAndStop`, `TestUDPDegradedTargetSwitchesOnlyOnNewAttemptNoReplay`, `TestUDPDegradedSwitchBlockedNoTransmission`, `TestUDPIPv6TargetsDirectVPNAndBlocked`, `TestUDPAssociationQuotaReleasedAcrossTargets`; live: `TestFullTunnelIsolated` (UDP series 2×8 + blocked series), `TestSplitIsolated` (UDP v4/v6 direct/VPN/block через реальный sing-box TUN), `TestWindowsSplitLab` (UDP SOCKS+TUN, IPv4/IPv6 VPN/block, IPv4 direct через SOCKS-вход политики) | flowproxy: per-binding снимок решения в FirstReply/FlowClose (ID привязки, цель, поколение Epoch, Allowed/DecisionReason/Scope/PolicyRevision), ровно одно закрытие привязки на idle/ошибке/смене эпохи/Stop с причиной, итоги ассоциации отдельным ID; смена выхода B только новой попыткой (Avoid=direct), без дублей/повтора, запрет — событие и ноль пакетов на выходах; IPv6 ATYP4 direct/VPN/block; аренды/Flows освобождены. Live: серии нумерованных пакетов, payload=точно, без дублей, выход по маркеру/журналу, запрет без передачи | локально PASS: `go test -count=3 -timeout 300s ./internal/component/flowproxy` → `ok ... 192.398s` (Windows, Go 1.27.4); `go build ./...`, `GOOS=windows go build ./...`, `go vet -tags 'integration components' ./...`, `go test -count=1 ./cmd/bypass-manager` (0.921s), `GOOS=linux go test -c -tags components ./cmd/bypass-manager`, `go test -c -tags 'integration components' ./tests/integration` — exit 0; devcheck arch 236/0, naming pass. Live-стенды локально не запускались (нет Linux/TUN и прав администратора); PASS в opt-in CI split run 51254307372 (head `4291a99`, 23.12.2026): xray IPv6 UDP TUN VPN/block через адаптер совместимости, sing-box — без адаптера, 20 циклов start/stop — см. §7 | Windows локально (unit/compile) / ubuntu CI `linux` (`TestFullTunnelIsolated`, `TestSplitIsolated`) / windows `split` job (opt-in `run_split_lab=true`) | PASS (unit/compile), PASS (live CI 51254307372), BLOCKED локально | live требует Linux netns+TUN либо elevated одноразовой Windows VM; CI прогоняет flowproxy с `-race` |
| §4 | Низкая скорость при хорошем ping и подбор узла (quality_degrade/quality_sample/quality_udp/node_router/pathquality/nodepool) | unit: `TestQualitySmallStreamNotDegradedByBytes`, `TestQualityBulkDemandDegradesAndEventsCarryMetrics`, `TestQualityPinnedKeepsRouteWithDiagnostics`, `TestQualityNoAlternativeNoCycles`, `TestQualityUDPSilenceNoLoss`, `TestQualityStarterConfigApplied`, `TestQualityBulkClosedThenSmallSameKeyNotDegraded`, `TestQualityBulkTTLExpiresForThrottledFlow`, `TestRankEventsCarryCandidates`, `TestRankCandidatesViewFieldsOnlyWhenMeasured`, `TestQualitySetConfigWithLoopRunningRefused` + существующие Quality/Rank/V3-V5/NodeRouter; стенд: `go run -tags lab ./tools/lab/bench -variants E -scenarios lowrate -scale 1 -repeats 1 -warmup 0s -out <json> -md <md>` | §4: единая конфигурация StarterClassifierConfig (окна 5 с, 3 плохих окна, min 30 с между переключениями, 3 хороших окна); события несут Б/с, RTT/jitter мс, потери с sample, кандидатов/причины/timeline; авто → следующая попытка через B; ручной/закреплённый A сохраняет маршрут + диагностика; простой/малый поток не degraded; нет циклов без альтернативы; потери UDP только активной нумерованной пробой; активные проверки в бюджете, в простое 0 | локально PASS: daemon Quality/Rank/V3-V5/NodeRouter ok, стенд E/lowrate 20/20 «да», 321.438 с (Windows loopback); `-race` локально BLOCKED (gcc/cgo нет) | Windows локально (loopback-стенд, реальный AdaptiveSession+flowproxy) / CI Linux для `-race` | PASS (unit + loopback-стенд), BLOCKED (реальные движки/сеть РФ/реальный сон), `-race` BLOCKED локально | реальные Xray/sing-box, полевая сеть РФ/сон и `-race` локально не проверяются; подробности — раздел «§4» ниже |
| §5 | Смена сети и сон: ключ сети только SSID/шлюз/MAC, опрос в `routingTick`, `externalSession.watch` не следит за исходной сетью; смена сети не сбрасывала оценки quality.Tracker/nodeRouter; внешний сеанс не пересобирал привязки движка и не подтверждал путь до Running | unit: `internal/domain/routing/network_snapshot_test.go` (Wi-Fi→Ethernet при обоих активных, адрес при том же имени, DNS, игнор bypass-tun-*, offline); `internal/daemon/network_p1_test.go` + `network_legacy_test.go` (смена ключа/поколения, отмена устаревшей пробы, сброс трекера/классификатора/ранжирования, старый выбор выхода не возвращается, фильтр чужой сети, debounce событий, редкий опрос); `cmd/bypass-manager/netinfo_parse_test.go` (фикстуры PowerShell JSON/ip route/addr/resolv.conf/route print); `cmd/bypass-manager/netrecover_test.go` (пересборка/подтверждение до Running, серия уведомлений → один пересмотр, ограниченный backoff, Stop во время backoff/пересборки, fallback poll, симуляция сна/пробуждения); live-детектор: `TestWindowsSnapshotLive`, `TestWindowsNetworkWatchCancel` | ключ = маршрут по умолчанию (v4/v6, индекс/имя/метрика) + адреса + DNS без собственного TUN; события ОС (Windows iphlpapi NotifyAddrChange/NotifyRouteChange, Linux netlink) + резервный опрос 30 с; один пересмотр на серию; смена сети: epoch++, остановка старого run, сброс оценок, устаревший ответ отброшен; внешний сеанс: Running=false до подтверждения пути/данных, backoff 1/2/4/8/16/30 с (7 попыток) и ожидание следующей смены сети, Stop прерывает восстановление, одно активное поколение | локально PASS: дата/домены/quality ok; daemon Network\|Quality\|Rank\|V3-V5\|NodeRouter\|Adaptive `-count=3` 36.365s; полный daemon 49.568s; cmd 3.578s; build windows/linux/darwin ok; vet integration/components ok; devcheck arch 238/0, naming pass. Реальный снимок этой машины и отмена подписки iphlpapi — PASS. Реальный Wi-Fi→Ethernet/сон — тест `TestNetChangeLab*` (`windows && integration`, `BM_NETCHANGE_LAB=1`) и `tools/lab/netchange-windows.ps1` скомпилированы, не запускались | Windows локально (без админа, один активный Ethernet) / одноразовая Windows VM с админом для live | PASS (unit/симуляция/live-снимок), WILL RUN CI/вручную (реальная смена сети), BLOCKED (реальный сон/смена Wi-Fi и `-race` локально) | локально нет прав администратора и второго физического адаптера, реальный сон недопустим на рабочей машине; `-race` — нет gcc/cgo; подробности — раздел «§5» ниже |
| §6 | Нагрузка и длительная работа: existing_proxy/split/full в ручном и авто режимах; 10 мин простоя, 15 мин смешанных TCP/UDP, ≥60 мин длительной работы; сэмплинг раз в 5 с (CPU/RSS/heap/goroutines/handles/threads/таблицы/пробы/служебные байты отдельно ядро/helper/движок); p50/p95/p99 задержки решения; окна покоя начало/конец; бюджеты | `tools/lab/bench`: варианты F (авто) и G (ручной) с реальным движком xray/sing-box на loopback (только сценарии idle/mixed/long), сценарий `mixed`, пресет `-steady` (idle 600 с, mixed 900 с, long 3600 с), `f_test.go` (12 тестов); `internal/labstat`; WILL RUN `TestSection6TunSteady` (`windows && integration && components`, mode-aware проверка TUN split/full) | 10 мин простоя; 15 мин смешанных TCP/UDP; ≥60 мин тяжёлого режима; одинаковые seed/нагрузка/стенд/версии; рост RSS/handles/goroutines/таблиц и зависшие аренды — проверки с абсолютными значениями и % | локально (22.12.2026, xray 26.11.9, seed 20261221): idle F/G 600 с — **22/22 PASS** (CPU 0,0026/0,0000 п.п., RSS медиана 12,47/9,02 МиБ ≤15 МиБ, пробы 0); mixed F/G 900 с — 9001/9001 решений proxy, 9000 TCP+54000 UDP, 0 ошибок, **16/19 и 17/19** (F: ядро RSS +18,1%, handles +19,7%, threads +26,3%; G: ядро RSS +11,9%, движок RSS +11,5%); повтор mixed/F — **14/19** (ядро handles +19,2%, threads +26,3%, helper handles/threads +14,4%/+23,1%, движок handles +12,1%; RSS ядра −7,0% — не воспроизвёлся); long F: окно 3600 с (активная нагрузка 3325 с — 56 порций: 55×60 с + 25 с; 55 пауз ×5 с = 275 с) — 33 306 решений proxy, 33 250 TCP+199 500 UDP, 0 ошибок, **16/19** (FAIL роста ядра RSS +21,8%, handles +16,1%, threads +20,0%); **формальный FAIL роста**; зависшей аренды/потоков нет (flows/active 0, Released да); для xray F/G handles/threads — ограниченный выход в плато (307–308/24 под нагрузкой, 279–281/24 в покое), end-state 60 мин ≈ 15 мин; **RSS/heap не доказаны** (один 60-мин прогон, медиана HeapAlloc в покое long ≈10,8 МиБ против 4,94/5,30 у mixed, live-heap после GC не снимался, RSS конца 23,06 против 22,09 МиБ — нужен повтор ≥60 мин и live-heap/профиль); sing-box 1.14.9 — короткий mixed smoke: механика/трафик PASS (181 решение, 0 ошибок), growth **14/19 FAIL** на коротком scale (5 «нет»), длинных прогонов нет; подробно — [section6-load-long.md](section6-load-long.md) | Windows локально (без админа) / одноразовая Windows VM с админом для TUN | PASS (idle, механика/трафик/сэмплинг, бюджеты проб); FAIL (повторяемая регрессия >10% handles/threads ядра/helper/движка в mixed/long; RSS нестабилен; RSS/heap не доказаны — нужен повтор ≥60 мин и live-heap/профиль); BLOCKED локально + WILL RUN (реальные split/full) | реальные split/full требуют админа/Wintun/TUN и смены маршрутов — на основной машине недопустимо; симуляция за реальные режимы не выдаётся; подробности — раздел «§6» ниже |
| §7 | Остальные пункты §7 плана | — | — | не выполнялись | — | BLOCKED | нет доступа из РФ и Windows VM |

## Факт CI §1 на 2b2a7ca

Запуск: **Windows Wintun live**, push `Go-migration`, SHA
`2b2a7ca3c68fcb76f08147f25624eede3d0ba84f` (22.12.2026 11:38 UTC):
<https://github.com/Blazeeers/bypass-manager/actions/runs/51047842043>

- job `linux` (id `157612081887`, `ubuntu-latest`, conclusion `success`):
  <https://github.com/Blazeeers/bypass-manager/actions/runs/51047842043/job/157612081887>
- job `driver` (id `157612081263`, `windows-2022`, conclusion `success`):
  <https://github.com/Blazeeers/bypass-manager/actions/runs/51047842043/job/157612081263>

Дословные строки job `linux` (шаг `Real Linux processes and Unix IPC`,
`tools/lab/linux-guard.sh` запускает собранный `bypass-manager.test` с
`-test.run '^TestFullTunnelIsolated$'`):

```
--- PASS: TestExternalComponents (5.53s)
--- PASS: TestSplitIsolated (0.17s)
fulltunnel_live_test.go:190: PASS TCP/UDP/DNS and DNS re-resolution through real sing-box TUN; stats={TCPProxied:5 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}
fulltunnel_live_test.go:226: PASS unavailable VPN exit caused no direct traffic; stats={TCPProxied:6 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}
fulltunnel_live_test.go:254: PASS bridge exit stopped engine and restored network state
fulltunnel_live_test.go:296: PASS bridge SIGKILL cleaned policy rules and interface
fulltunnel_live_test.go:318: PASS engine crash released bridge and restored network state
fulltunnel_live_test.go:329: PASS cancelled start cleaned up: проверка сетевого пути не прошла
fulltunnel_live_test.go:363: PASS busy address/name and IPv6 preflight refusals
fulltunnel_live_test.go:391: PASS 20 start/stop cycles with no leftover interface/rules/process/lease
fulltunnel_live_test.go:429: PASS domain-named VPN server resolved through pinned direct DNS; stats={TCPProxied:3 TCPDirect:0 UDPProxied:0 UDPDirect:0 DNSProxied:0 DNSDirect:6 ProxyUp:true}
fulltunnel_live_test.go:436: PASS full-tunnel lab complete; stats={TCPProxied:74 TCPDirect:0 UDPProxied:1 UDPDirect:0 DNSProxied:2 DNSDirect:0 ProxyUp:true}
--- PASS: TestFullTunnelIsolated (16.67s)
```

Итог §1: Linux full tunnel проверен реальным прогоном на 2b2a7ca — PASS по
TCP/UDP/DNS, повторному разрешению DNS, недоступному VPN-выходу (direct-счётчики
0), остановке моста, SIGKILL моста (правила и интерфейс убраны), падению
движка, отмене запуска, занятым адресу/имени и IPv6-preflight, 20 циклам без
остатков, доменному VPN-серверу через закреплённый direct DNS (`DNSDirect:6`).
Оставшиеся ограничения §1 перечислены ниже.

Драйверная часть job `driver` (отдельно от split E2E):
`PASS Wintun: create, session, adapter visible after reply, remove`,
`--- PASS: TestExternalComponents/WindowsTUN (4.22s)` (Xray, два host-маршрута
192.0.2.1/32 и 192.0.2.2/32, перезапуск TUN и panic cleanup),
`PASS default routes preserved; test routes removed`. Это проверяет подписанный
Wintun, адаптер и два отдельных маршрута; глобальный захват здесь не включается.

## Ограничения (осознанные)

1. **Системный kill switch (Linux).** Linux full tunnel не ставит
   firewall-правил: изоляция только за счёт маршрутов/правил `auto_route`,
   принадлежащих мосту. После исчезновения TUN маршруты table 2022 уходят с
   устройством; правила блока sing-box снимает сам sing-box при SIGTERM, а при
   SIGKILL моста — release сессии (`removeAddedBridgeRules`). Если SIGKILL
   получает весь демон bypass-manager, release не выполняется и правила
   `9000..9010` могут остаться в netns до следующего запуска/ручной очистки.
   Live-тест проверяет SIGKILL моста и падение движка, но **не** SIGKILL самого
   демона.
2. **DNS pinning — только sing-box.** У Xray секция `dns` не имеет привязки к
   интерфейсу (`sockopt`), внутренний резолвер конфигом не закрепить; для Xray
   закреплены только outbound-ы, DNS остаётся непокрытым (см. комментарии в
   `split.go`, `exits_dns.go`).
3. **Системный резолвер sing-box — только IPv4 из `/etc/resolv.conf`.** Если в
   конфиге нет `dns`, а адрес сервера узла — домен, используются только IPv4
   `nameserver` из `/etc/resolv.conf`. Loopback-стабы (`127.0.0.53`), IPv6
   nameserver-ы и legacy-формат DNS-серверов (удалён в sing-box 1.14) не
   обрабатываются; при отсутствии пригодных nameserver-ов конфиг остаётся без
   изменений (системный резолвер не закреплён).
4. **Правила моста.** Удаляются только правила, появившиеся после снимка старта
   в блоке sing-box (`pref 9000..9010`) или с таблицей `2022`. Если другой
   процесс одновременно добавит своё правило в этот же блок, оно будет принято
   за правило моста; при наличии базового правила с тем же `pref` откат
   «только по pref» не выполняется.
5. **Windows tun_split.** Стенд §2 включает глобальный `auto_route` (sing-box
   TUN) на время работы: на раннере/VM это прерывает обычный сетевой канал
   (включая связь с GitHub) до остановки сессии; поэтому он вынесен в отдельный
   opt-in job `split` и не входит в обычное задание с двумя маршрутами.
   Системного kill switch сверх `auto_route`/WFP-правил sing-box нет; при
   остановке/убийстве helper и движка освобождение проверяется тестом, SIGKILL
   самого демона bypass-manager в Windows-стенде не проверяется. Прямая цель A
   — публичный `1.1.1.1` (единственная внешняя зависимость стенда: проверяет,
   что TUN-трафик с правилом direct уходит через закреплённый outbound движка);
   цель B — `203.0.113.20` (TUN: proxy → журнал VPN-выхода; direct → недоступна).
   Локальный direct-ответчик на `hostIP` получает то же правило, что и B, и
   опрашивается через штатный локальный SOCKS-вход политики движка (тот же,
   куда TUN-мост направляет final): положительный direct-выход подтверждается
   счётчиком/журналом ответчика, а при закрытом VPN-выходе попадание в
   direct-ответчик невозможно (fallback ловится падением теста). Через TUN
   локальный адрес не проверяется осознанно: на Windows подключённый /24
   физического интерфейса длиннее маршрута TUN `/0`, поэтому такой запрос не
   попадает в TUN.
   Live-прогон стенда в этом сеансе не выполнялся (см. §2 ниже).
6. **IPv6 UDP через TUN для xray — не открытое ограничение продукта:
   обойдено адаптером совместимости UDP ASSOCIATE.** Сам Xray 26.11.9 не
   исправлен: его socks-inbound на UDP ASSOCIATE с адресом назначения
   (для IPv6 — ATYP=4) отвечает `rep=0`, но датаграммы не релеит. Менеджер
   обходит это прозрачным адаптером в процессе демона
   (`internal/component/flowproxy/adapter.go`, общий шаг ассоциации —
   `upstream_associate.go`): TUN-мост sing-box → loopback SOCKS5-адаптер без
   аутентификации на `127.0.0.1:<эфемерный порт>` → socks-inbound Xray. Адаптер
   сам открывает ассоциацию к Xray с DST `0.0.0.0:0` (как рабочий
   socks→socks путь) и гоняет датаграммы клиента дословно, сохраняя
   настоящий IPv6-адрес назначения (ATYP 1/3/4), — маршрутизацию по-прежнему
   выполняет Xray. Решение принимает Engine Capabilities
   (`internal/component/capabilities.go`): xray 26.11.9 (win/linux)
   `tun_host`/`tun_split`/`tun_full` + `tun_udp_v6_bridge` = `compatibility`,
   sing-box 1.14.9 = `supported`; `supported` → адаптер не нужен,
   `compatibility`/`unknown` → включается, `unsupported` → адаптер не
   поможет. Overrides читаются из `<data-dir>/engine-capabilities.json` и
   учитываются только с `source=selfcheck` (совпадение всех ключей, самый
   свежий `checked_at`). `health.executor` теперь отдаёт `engine_version`,
   `udp_transport`, `udp_adapter_port` (у sing-box без адаптера поле
   отсутствует). В стенде §2/§3 с `4291a99` xray TUN IPv6 VPN/block
   проверяется без SKIP (см. §7, run 51254307372). Это не подмена мока: мост
   реальный (sing-box), запросы и датаграммы реальные, проверено на реальном
   xray 26.11.9. IPv6 direct через TUN на Windows в split-стенде
   по-прежнему не проверяется (нет управляемого IPv6 direct-ответчика,
   достижимого через TUN), но изолированный direct-стенд
   `TestUDP6DirectLab` (`BM_UDP6_LAB=1`, реальный Xray) проверяет `[::1]`
   direct через адаптер — см. §3 и §7.

## §2. Windows tun_split: что добавлено и как запускать

**Первый CI-прогон split job (run 51056095657, 538fa69):** тест дошёл до негативных сценариев и упал на `labHelperNameConflict` из-за невалидного для split имени `bypass-tun-conflict` (19 символов > 15) в самом тесте — helper вернул `split interface name too long`; исправлено на `bypass-tun-c0de` (15, форма `bypass-tun-<4hex>`) и `bypass-tun-pr0t` (15) в протокольных негативах; живой прогон ещё не завершён.
**Второй CI-прогон split job (run 51066386307, 2e54fa7):** негативы helper (name conflict `bypass-tun-c0de` → `interface exists`, missing component), TCP original/VPN-L и UDP TUN IPv4 VPN (5 нумерованных пакетов, payload точно)/block прошли для обоих движков; xray UDP SOCKS IPv6 VPN/block прошёл. Подтесты упали на `sing-box UDP SOCKS proxy-правило для direct-ответчика` и `xray TUN IPv6 UDP` — причина в стенде: `labVRExit` читал в UDP ASSOCIATE только ATYP=1, а socks-клиент sing-box (и main-engine из SOCKS-входа, и TUN-мост) кладёт адрес назначения в запрос с ATYP=4 (подтверждено локально на sing-box 1.14.9: `VPN SOCKS req cmd=3 atyp=4`), поэтому мок-выход закрывал соединение без ответа. Исправлено: `labDiscardSocksAddr` читает ATYP 1/3/4 в запросе UDP ASSOCIATE; локальная проверка `labVRExit` (ATYP4 IPv4-mapped и IPv6 → ответ `BM-LAB-VPN:` и журнал) PASS. Это дефект стенда, не ограничение движка/продукта; живой прогон ещё не завершён. (Историческая запись; ограничение xray позже обойдено адаптером совместимости в `4291a99`, см. §7.)
**Третий CI-прогон split job (run 51080374024, d2f7677):** откат снимка сработал (`restored=true`, `snapshot_diff=[]`, `diff_after_restore=[]`). Прошли негативы helper/имя (`bypass-tun-c0de` → `interface exists`)/компонент, sing-box original/L, UDP TUN IPv4 VPN (5 нумерованных пакетов)/block для обоих движков, UDP SOCKS IPv6 для обоих движков, sing-box UDP TUN IPv6 VPN (3 нумерованных пакета) и block, sing-box forced-vpn (без fallback). Упали: (1) `sing-box vpn-restored: 203.0.113.20 did not exit through VPN` — в журнале VPN-выхода после `vpn.down()`/`up()` нет записей, а в forced-down dial udp6 получил `unreachable network` (признак потери TUN/маршрутов/сеанса, не только клиента); локально подтверждено, что `labVRExit` после down/up переслушивает порт и отвечает (в т.ч. на LAN-адресе), а sing-box/xray восстанавливают выход после down/up (включая цепочку sing-box→sing-box); в стенд добавлены self-check переслушанного VPN-выхода, свежий HTTP-клиент + CloseIdleConnections на каждую попытку, `captureAlive` (TUN-адреса, default-маршруты IPv4/IPv6, helper/engine/bridge/исполнитель) в точках forced-vpn и после `vpn.up()`, а также флаг downFlag у `labVRExit`, чтобы принятые до down соединения не обслуживались в forced-vpn; (2) `xray-tun-v6` — подтверждённое ограничение движка xray 26.11.9: socks-клиент sing-box-моста передаёт в UDP ASSOCIATE адрес назначения; для IPv6 это ATYP=4, xray отвечает rep=0, но датаграммы не релеит (локально на xray 26.11.9: запрос с нулевым адресом работает, с IPv6-адресом — timeout и journal=0); тест теперь явно SKIP-логирует TUN IPv6 VPN/block для xray (SOCKS UDP IPv6 VPN/block для xray остаются), для sing-box добавлен ограниченный warm-up с новыми номерами и строгая серия 3 пакетов; живой прогон ещё не завершён. (Историческая запись: SKIP для xray снят в `4291a99` после внедрения адаптера совместимости; см. «Ограничения», п. 6 и §7.)

Добавлено (рабочее дерево, не закоммичено):

- `internal/helper/helper.go` — строгий разбор кадра (`DisallowUnknownFields`,
  отказ при лишних данных) и схема запроса: фиксированные `Type`, `Name`
  (`bypass-tun...`), `Port`, `Split`, `Full`, `Exclude`, `Routes`, `Target`;
  для split запрещены `Full/Target/Routes/Exclude`, для full — `Target/Routes`,
  для `tun_remove`/`service_*` — любые поля кроме `Name`. Произвольная команда
  или конфиг отклоняются до вызова бэкенда. Для `service_start`/`service_stop`
  — фиксированный белый список имён служб продукта: единственная служба
  `bypass-manager` (`ServiceBypassManager`, `AllowedService`); `mpssvc`,
  `Dnscache` и любые другие имена отклоняются до бэкенда. Зеркально проверяют
  `internal/daemon/server.go` (`handleSystemElevated` — `INVALID_PARAMS` до
  исполнителя) и `cmd/bypass-manager/platform_probe_windows.go` (защита в
  глубину до UAC-запуска).
  Тесты: `TestExecuteRejectsForeignSchema`, `TestServiceAllowlist`,
  `TestServeRejectsUnknownField`, `TestSystemElevatedTrigger`.
- `internal/platform/windows/bridge_windows.go` — подтверждение TUN-моста
  засчитывается только при живом дочернем sing-box (`child.Alive()`), чтобы
  чужой адаптер с тем же именем не был принят за свой.
- `tests/integration/split_windows_lab_test.go` (теги
  `windows && integration && components`, запуск только при `BM_SPLIT_LAB=1`):
  реальный `bypass-manager serve` + `bypass-ctl` + штатный helper (UAC), реальные
  `sing-box.exe`/`xray.exe`/`wintun.dll` из `BM_COMPONENTS`;
  - отрицательные сценарии: протокол helper (реальный бинарник, stdin-кадры:
    неизвестный тип, чужое поле, чужое имя, split+Exclude/Target,
    full+Routes, remove+Port, service+Split); конфликт имени (реальный
    Wintun-адаптер `bypass-tun-c0de` занят → split-мост получает отказ
    `interface exists`, затем адаптер снимается); отсутствие компонента
    (каталог без `sing-box.exe` → `start` отказ, адаптер/маршруты не созданы,
    снимок ОС равен исходному);
  - для каждого движка (`sing-box`, `xray`): обычный HTTP-клиент без
    proxy-переменных; цель A `1.1.1.1` по правилу `direct`, цель B
    `203.0.113.20` по правилу `proxy` (локальный SOCKS-выход стенда + HTTP-
    маркер `X-BM-Lab-Exit: vpn`), журнал стенда фиксирует цель на выходе;
    цель `L = hostIP:<port>` (локальный direct-ответчик `BM-LAB-DIRECT`,
    счётчик попаданий + журнал) получает в `nodes.json` то же правило, что и
    B (`routeB`), и опрашивается через штатный локальный SOCKS-вход политики
    движка (`127.0.0.1:<listen>`): при `routeB=proxy` отвечает VPN-маркер и
    запись VPN-журнала (счётчик direct-ответчика не растёт), при
    `routeB=direct` отвечает direct-ответчик (счётчик/журнал растут, VPN-журнал
    не меняется). loopback relay (`127.0.0.1:<port>`) отвечает на SOCKS
    greeting; helper и движок — отдельные процессы (движок — дочерний у
    демона, мост sing-box — дочерний у helper); проверка адаптера этой сессии:
    ровно один `bypass-tun-<4hex>` с `198.18.0.1` и `fdfe:dcba:9876::1`;
  - принудительный VPN/запрет fallback: тестовый VPN-выход закрывается → цель B
    не получает VPN-ответа и не появляется в журнале, запрос к локальной цели
    L через вход политики не проходит и **не попадает в direct-ответчик**
    (если попал — падение теста: fallback реально нарушен), цель A (direct)
    продолжает работать; выход поднимается обратно;
  - смена правил местами без изменения кода: `nodes.json` переписывается
    (A→proxy, B→direct), сессия перезапускается обычным контрактом: A приходит
    с маркером VPN и записью в журнале, B VPN-маркера не получает, локальная
    цель L подтверждает direct-выход записью в журнале direct-ответчика;
    затем смена профиля `default`→`swap`→`default` через `bypass-ctl apply`
    (текущие профили меняют только `active_profile`, правила движка остаются
    из `nodes.json`; перезапуск сессии с профилем `swap` повторно подтверждает
    direct-ответчик для L и VPN для A);
  - остановка движка (kill движка) и остановка helper (kill процесса helper):
    TUN пропадает, движок/helper завершаются, состояние ОС совпадает со
    снимком; после остановки движка сессия перезапускается штатным `stop`/`start`,
    после остановки helper проверяется наблюдаемое состояние (канал к мёртвому
    helper даёт cleanup-ошибку release, но TUN и процессы освобождены);
  - 20 циклов start/stop на каждый движок; после каждого цикла сравниваются
    `Get-NetAdapter`, `Get-NetRoute`, `Get-NetIPInterface`,
    `Get-DnsClientServerAddress` и процессы (sing-box/xray/helper) с baseline.
- `tools/lab/live-wintun-split.ps1` — требует PowerShell 7
  (`#requires -Version 7.0`, watcher запускается тем же `pwsh`), явный запуск
  (`-AllowGlobalCapture` обязателен) и guard одноразовой машины
  (`GITHUB_ACTIONS=true` + `RUNNER_ENVIRONMENT=github-hosted` ИЛИ явный
  `-OneShotVM`, иначе отказ до снимков); снимки ОС до/после четырьмя
  командлетами (сырые JSON + нормализованный срез), независимый watcher
  отдельным процессом (срок `-DeadlineSeconds`, смерть контроллера без
  `done.flag`; после отката watcher снимает `watcher-restored`-снимок,
  сравнивает с `before` и пишет `watcher-restore.txt`, при расхождении
  ненулевой код), откат при расхождении/сбое, `-RestoreOnly` для ручного
  отката, артефакты в `-ResultsDir`. Восстановление DNS сгруппировано по
  `InterfaceAlias`: один вызов `Set-DnsClientServerAddress` с объединённым
  списком IPv4+IPv6 на интерфейс (у командлета нет `-AddressFamily`).
  Ошибки `Remove-NetAdapter`/`Remove-NetRoute` логируются в `restore.log`
  (`-ErrorAction Stop`), а не подавляются молча.
- `.github/workflows/wintun-live.yml` — job `split` только для
  `workflow_dispatch` с input `run_split_lab=true` (по умолчанию false, при
  push не запускается); обычные job `driver` и `linux` не изменяют поведение.
  Таймауты: go test 20m < watcher deadline 1500s (25m) < шаг 28m < job 35m.

Запуск в CI (после коммита workflow в `Go-migration`):

```
gh workflow run wintun-live.yml --ref Go-migration -f run_split_lab=true
gh run list --workflow wintun-live.yml --limit 5
```

Артефакт `wintun-split-lab`: `summary.json`, `go-test.log`,
`before-*.json`/`after-*.json` (adapter/route/ipinterface/dns),
`before-snapshot.json`/`after-snapshot.json`, `stand-journal.jsonl`,
`watcher.log`, `restore.log`. Признак успеха — строка `PASS Windows tun_split
lab` в `go-test.log` и `test_exit=0`, `snapshot_diff=[]` в `summary.json`.

Запуск локально на одноразовой Windows-машине с правами администратора
(UAC-helper запускается через `runas`; неинтерактивный prompt недопустим):

```powershell
$env:BM_COMPONENTS = 'C:\temp\bm-components'
./tools/lab/get-components.ps1 -Destination $env:BM_COMPONENTS
pwsh -File tools/lab/live-wintun-split.ps1 -AllowGlobalCapture -OneShotVM -ResultsDir 'C:\temp\split-results'
```

Требования: Windows x64, pwsh 7, права администратора, одноразовая VM/раннер
(guard `-OneShotVM` или GitHub-hosted env), доступ в интернет (загрузка
закреплённых компонентов и цель A `1.1.1.1`), отсутствие чужих адаптеров
`bypass-tun-*`; ожидаемое время — единицы-десятки минут (2 движка × 20 циклов);
go test timeout 20 минут, watcher deadline 1500 с (25 минут), шаг CI 28 минут,
job timeout 35 минут.

Ручной откат (если контроллер/VM пережил аварию):

```powershell
pwsh -File tools/lab/live-wintun-split.ps1 -RestoreOnly -ResultsDir 'C:\temp\split-results'
```

Откат останавливает процессы стенда (`sing-box`, `xray`, `bypass-manager`),
удаляет адаптеры `bypass-tun-*` не из снимка, снимает их маршруты, возвращает
пропавшие маршруты и DNS-серверы из `before-snapshot.json` для существующих
интерфейсов. На обычной рабочей машине снимок может содержать чужие
`bypass-tun-*` — они сохраняются (в снимке), удаляются только новые.

Честно не проверено:

- live-прогон `TestWindowsSplitLab` в этом сеансе НЕ выполнялся: локальный
  процесс без прав администратора; job `split` в CI ещё не запускался
  (WILL RUN CI). PASS на CI возможен только после реального прогона.
- Отказ UAC проверен unit-тестами (`TestLaunchHelperElevatedDenied`,
  `TestDelegateElevatedOpLaunchFail`, `TestSystemElevatedTrigger` —
  `PERMISSION_DENIED`), но не живым отклонением prompt: на GitHub-раннере
  процесс уже повышен, а на локальной машине без прав запуск показал бы
  интерактивный UAC-prompt.
- Цель A `1.1.1.1` зависит от исходящего доступа раннера в интернет (это не
  мок; локальный direct-ответчик на `hostIP` проверяет direct-выход для цели с
  правилом B через SOCKS-вход политики, но не через TUN — см. ограничение 5).
- Смена правил выполнена переписыванием `nodes.json` + перезапуском сессии;
  смена профиля — `bypass-ctl apply default|swap` (текущий конфиг профилей
  меняет только `active_profile`, правила движка задаёт `nodes.json`, поэтому
  профиль сам правило A/B не меняет — это отмечено честно).
- Живой прогон локального direct-ответчика и журнала через реальные движки
  будет подтверждён только в CI (`WILL RUN`); логика direct-ответчика
  проверена локально на `sing-box 1.14.9` (direct outbound с `bind_interface`
  доходит до HTTP-сервера на `hostIP`), для `xray` — нет.

## §3. Прозрачный UDP и привязки flowproxy

Сделано в рабочем дереве (не закоммичено):

- **flowproxy (`internal/component/flowproxy/udp.go`) — исправленные реальные
  дефекты (сначала воспроизводящий тест, потом фикс):**
  1. `EventFirstReply` строил `Allowed/DecisionReason/Scope/PolicyRevision` из
     `flowRecord` ассоциации, который перезаписывается решением каждого
     следующего назначения: в одной ассоциации ответ цели A получал политику
     цели B. Воспроизведено `TestUDPBindingEventsCarryPerTargetDecision`
     (падение до фикса: `FirstReply ID 2 ... Allowed:[direct]
     DecisionReason:policy_b ... ожидалось Allowed:[vpn-a] policy_a`). Фикс:
     снимок решения политики хранится в `udpLink` при открытии привязки и
     используется в FirstReply и FlowClose.
  2. `EventFlowClose` привязки не нёс решение конкретной привязки: `retire()`
     отдавал только `FlowID/Epoch/Target/Upstream/EndReason`, а закрытия
     привязок при конце ассоциации — только `FlowID/Epoch/Target/Upstream` без
     `EndReason` и с `FirstReplyAt=0`. Воспроизведено теми же тестами. Фикс:
     все закрытия привязки несут `Allowed/DecisionReason/Scope/PolicyRevision`,
     `EndReason` (причина конца ассоциации для активных привязок и причина
     retire для остальных), `FirstReplyAt` (реальный момент первого ответа;
     `udpBindingRef` хранит его для закрытий активных привязок в конце
     ассоциации, 0 — только если ответа не было); ID привязки и ID ассоциации
     различны, итоги ассоциации (RX/TX/UDPRX/UDPTX) — только в событии закрытия
     ассоциации. `EventFlowClose connect_failed` (все кандидаты не открылись)
     теперь несёт снимок решения цели (`Allowed/DecisionReason/Scope/
     PolicyRevision`), `Reason=connect_failed` и `Err`; своего `FlowOpen` у
     привязки нет — `FlowOpen` эмитится только для ассоциации.
  3. Привязка, закрытая по собственному idle при живой ассоциации, получала
     `EndReason=closed` без решения. Воспроизведено
     `TestUDPBindingIdleCloseOnceWhileOtherTargetActive` (до фикса
     `FlowClose B ... EndReason:closed Allowed:[]`). Фикс: раздельные ветви
     `closed`/`idle`; причина собственного idle — `idle`.
  4. Пакет после закрытия привязки по ошибке входа, но до тика evaluate
     (250 мс), уходил в ветку idle и давал `EndReason=idle` вместо `closed`.
     Воспроизведено `TestUDPErrorClosePacketBeforeEvaluate`; фикс: в обработчике
     пакета отдельно проверяются `l.closed` → `closed` и истёкший idle → `idle`.
  5. Гонка между горутиной ответов и `retire()`: `FlowClose` мог обогнать
     `FirstReply` или нести `FirstReplyAt=0`, а поздний ответ уходил клиенту
     после закрытия. Фикс: `udpLink.deliverMu` сериализует доставку клиенту +
     `FirstReplyAt`/`FirstReply` и `retire`/FlowClose (запись `firstReplyAt` и
     `FirstReply` — под тем же локом до снятия; порядок блокировок `deliverMu`
     → `rec.txMu`, взаимных блокировок нет); контрольная горутина закрывает
     привязку тоже под `deliverMu`. Стресс `TestUDPRetireSerializedWithReplies`
     (много ответов + закрытие одновременно) проверяет порядок событий и
     согласованность `FirstReplyAt`.
- **Проверенное новыми тестами поведение (без изменения кода):** окна
  диагностики per-target (общий независимый тикер 250 мс, у каждой привязки
  свои `windowEnd/sentWin/replyWin/emptyWindows`, непрерывный A не подавляет
  окна B); до первого ответа состояние `recovering` и молчание не считается
  отказом; после `udpSuspect` только новая попытка B (новый `FlowID`, `Avoid`
  отказавшего выхода) открывает привязку через разрешённый политикой выход —
  старые пакеты не повторяются и не дублируются, A не переспрашивает политику;
  запрещённая попытка B даёт `connect_error` и одно `routing.action_required`
  (`keep_blocked` для Strict) и ноль пакетов на выходах; IPv6-цели (ATYP4)
  direct/VPN/block; ровно одно закрытие на привязку при control-close/ошибке
  входа (`closed`)/смене эпохи (`epoch_changed`)/Stop (`server_closed`), причём
  `Epoch` — поколение открытия, а `FirstReplyAt` у закрытия равен моменту
  первого ответа (проверяется в `TestUDPBindingEventsCarryPerTargetDecision` и
  закрытиях idle/ошибка/эпоха/Stop/stress); `connect_failed` несёт решение и
  `Err` (`TestUDPConnectFailedCloseCarriesDecision`); после 3×200 уникальных
  целей `ActiveUDP()==0` и `Flows()` пуст.
- **Linux netns:** `TestFullTunnelIsolated` — добавлена серия из 2×8
  нумерованных UDP-пакетов к двум управляемым UDP-ответчикам helper-а (два
  порта, маркер `PROXIED`, счётчики `UDPProxied`/`UDPDirect`), проверка точной
  полезной нагрузки и отсутствия дублей/лишних ответов; при закрытом VPN —
  серия 6 нумерованных пакетов без ответа и без попадания на оба выхода
  (`UDPDirect=0`, `UDPProxied` не растёт). `TestSplitIsolated` — локальная
  точка политики расширена SOCKS UDP ASSOCIATE, добавлены два управляемых
  UDP-ответчика с маркерами `BM-LAB-DIRECT:`/`BM-LAB-VPN:` и журналом
  payload/счётчиками; обычный UDP-сокет клиента через реальный sing-box TUN
  (`SplitBridgeConfig`, включая IPv6 `fdfe:dcba:9876::1`) проверяет IPv4 и
  IPv6 direct/VPN (5 нумерованных пакетов каждый, payload=точно, без дублей,
  один выход на привязку) и запрет (ответа нет, ни один выход не получил
  пакет, точка политики отбросила 3 пакета). В `tools/lab/linux-guard.sh`
  для split-пространства добавлены IPv6-адрес и default-маршрут на `testwan`,
  после `TestSplitIsolated` проверяется очистка IPv4- и IPv6-правил
  `lookup 2022` и отсутствие IPv6-маршрутов `bypass-tun` в table all;
  таймаут теста увеличен до 60 с.
- **Windows tun_split (`tests/integration/split_windows_lab_test.go`):**
  `labVRExit` получил SOCKS5 UDP ASSOCIATE-ответчик (`BM-LAB-VPN:`, журнал
  `kind=vpn-udp`, payload, target, direction, exit=vpn, счётчики payload/target;
  `down()` закрывает активные UDP-ассоциации), `labDirectExit` — UDP-ответчик на
  hostIP (`BM-LAB-DIRECT:`, журнал `kind=direct-udp`, src/payload, счётчик);
  добавлен обычный UDP-клиент через TUN (серии с нумерацией и проверкой
  дублей), SOCKS UDP-клиент к штатному входу политики движка, правила
  `block`/IPv6-цели в `nodes.json`. Для каждого движка (`sing-box`, `xray`):
  TUN IPv4 VPN — 5 нумерованных пакетов с маркером VPN и журналом; TUN IPv4
  block — тишина и ноль записей на выходах; direct-ответчик с правилом B
  (`proxy`) в исходных правилах выходит через VPN и не попадает в direct;
  IPv6-цель через SOCKS UDP — VPN и блок; IPv6 через TUN — VPN/block для
  sing-box (ограниченный warm-up 1 + строгая серия 3 пакетов) и для xray
  через адаптер совместимости UDP ASSOCIATE (с `4291a99`: адаптер открывает
  ассоциацию к Xray с DST `0.0.0.0:0`, датаграммы с IPv6-адресом назначения
  идут дословно; сам xray 26.11.9 socks-inbound такой адрес не релеит — см.
  «Ограничения», п. 6);
  при закрытом VPN — TUN UDP и SOCKS UDP не проваливаются в direct;
  после подъёма VPN TUN UDP восстанавливается; swap — direct-ответчик
  обслуживает direct-цель (журнал/счётчик), A через TUN уходит в VPN, B
  direct не попадает в VPN; в циклах 1/20 — UDP-проверки. `labWriteNode`
  добавляет IPv4-block и IPv6 правила в `policy`. Ошибки dial в необязательных
  IPv6/forced-down ветках логируются как `SKIP ...` (не молча), обязательный
  IPv4 forced-down dial — `t.Fatalf`; `labUDPExpectBlocked` считает ошибку
  записи провалом, а не доказательством запрета — запрет подтверждается
  отсутствием пакетов в журналах/счётчиках выходов.
- **Ограничение (осознанное, не обещается):** смена IP/выхода при деградации
  происходит только новой попыткой приложения (после подтверждения `suspect`
  тремя пустыми окнами уже после первого ответа). Существующие сеансы игры
  при смене выхода/IP могут требовать переподключения — их сохранение
  прозрачным UDP не гарантируется и не проверяется.
- **IPv6 direct на Windows через TUN не проверяется:** локальный
  direct-ответчик на `hostIP` недостижим через TUN (connected /24 физического
  интерфейса длиннее TUN `/0`), а внешний управляемый IPv6-ответчик в стенде
  не используется. Direct UDP проверен на IPv4 через SOCKS-вход политики и в
  flowproxy unit (IPv6 ATYP4) и в Linux split-стенде (mock-точка политики).
  IPv6 VPN/block на Windows проверяются через SOCKS UDP-вход всегда и через
  TUN — для обоих движков (xray с `4291a99` — через адаптер совместимости).
  Изолированный IPv6-direct стенд `TestUDP6DirectLab` (`BM_UDP6_LAB=1`,
  реальный Xray 26.11.9, loopback, без TUN) проверяет `[::1]` direct через
  адаптер, block `2001:db8::22` и IPv4 direct — см. §7.
- **Linux split live:** TUN-мост — реальный sing-box; точка политики за ним —
  mock SOCKS с UDP ASSOCIATE (два управляемых ответчика direct/VPN). Реальные
  policy-движки sing-box и xray проверяются в Windows-стенде; реальный
  sing-box полного туннеля — в `TestFullTunnelIsolated`. Живые прогоны
  Linux/Windows локально не выполнялись (WILL RUN CI; Windows `split` job —
  opt-in `workflow_dispatch` с `run_split_lab=true`).
- **Факт CI run 51066386307 (2e54fa7):** job `linux` — success: новые
  UDP-серии `TestFullTunnelIsolated` (2 ответчика × 8 пакетов, blocked-серия
  6 пакетов без выхода) и `TestSplitIsolated` (IPv4/IPv6 direct/VPN/block через
  реальный sing-box TUN, два управляемых ответчика) прошли, включая IPv6
  split. Job `split` (Windows) прошёл негативы helper/name conflict/missing
  component, TCP original и UDP TUN IPv4 VPN/block обоих движков, IPv6 SOCKS
  UDP xray; упал на двух UDP-проверках из-за дефекта стенда `labVRExit`
  (ATYP=1-only в UDP ASSOCIATE; см. §2) — исправлено, ожидается повторный
  opt-in прогон.
- **Факт CI run 51080374024 (d2f7677):** job `split` (Windows): откат снимка
  сработал (`restored=true`, `snapshot_diff=[]`, `diff_after_restore=[]`);
  прошли негативы helper/имя/компонент, sing-box original/L и UDP TUN IPv4
  VPN/block, UDP SOCKS IPv6 обоих движков, sing-box UDP TUN IPv6 VPN (3 пакета)
  и block, sing-box forced-vpn без fallback. Упали: `sing-box vpn-restored`
  (после `vpn.down()/up()` HTTP не дошёл до VPN-выхода, журнал пуст; в
  forced-down IPv6 dial получил unreachable network — признак возможной
  потери TUN/маршрутов/сеанса; в §2 добавлены `captureAlive`, self-check
  VPN-выхода, свежий клиент на попытку и downFlag; локально down/up выхода и
  восстановление движков подтверждены) и `xray-tun-v6` — продуктовое
  ограничение (см. «Ограничения», п. 6): TUN-мост всегда использует
  socks-клиент sing-box, а xray 26.11.9 socks-inbound UDP ASSOCIATE с
  IPv6-адресом назначения (ATYP=4) отвечает rep=0, но датаграммы не релеит
  (локально на xray 26.11.9: zero-request OK, v6-address-request timeout,
  journal=0). Для xray TUN IPv6 VPN/block теперь явный SKIP с причиной;
  проверяются IPv4 TUN VPN/block (оба движка) и SOCKS UDP IPv6 VPN/block
  (включая xray); для sing-box TUN IPv6 — warm-up + строгая серия 3 пакетов;
  это не мока-подмена. Ограничение прежнее:
  IPv6 direct через TUN на Windows не проверяется (нет управляемого IPv6
  direct-ответчика, достижимого через TUN). (Историческая запись: ограничение
  xray обойдено адаптером совместимости в `4291a99`, SKIP снят; см. §7.)
- **-race:** локально недоступен (`CGO_ENABLED=0`, `gcc` не найден), поэтому
  race-условия закрыты статически и стрессом: в тестах map `replies`,
  разделяемый горутиной-читателем, читается/копируется только под `rmu`
  (снимок `snapshotCounts`), у `uc` есть `defer uc.Close()`; в `udp.go`
  доставка/`FirstReply`/`retire` сериализованы `deliverMu`; стресс
  `TestUDPRetireSerializedWithReplies` прогнан `-count=20`, затронутые
  UDP-тесты — `-count=10` (см. «Проверки»). Два тяжёлых UDP-теста деградации
  помечены `t.Parallel()` и не делят серверов/сокетов. Шаг `race` в
  `.github/workflows/go-ci.yml` поднят с `-timeout 180s` до `-timeout 300s`
  (под `-race` новые UDP-тесты могут не уложиться в 180 с; сами тесты не
  ослаблялись). CI прогонит `go test -race ... ./...`.

## Проверки

Выполнено локально 22.12.2026 (Windows, PowerShell 7, Go 1.27.4 windows/amd64,
без прав администратора):

- `go test -count=1 ./cmd/bypass-manager ./internal/helper ./internal/platform/windows`
  → `ok` по всем трём пакетам (включая `TestExecuteRejectsForeignSchema`,
  `TestServiceAllowlist`, `TestServeRejectsUnknownField`).
- `go test -count=1 ./internal/daemon` → `ok` 48.951s (включая расширенный
  `TestSystemElevatedTrigger`: `mpssvc`/`Dnscache`/`svc`/чужое имя TUN →
  `INVALID_PARAMS` без вызова исполнителя; `service_stop bypass-manager` — ok).
- `go vet -tags 'integration components' ./...` → exit 0.
- `go build ./...` → exit 0; `GOOS=windows GOARCH=amd64 go build ./...` → exit 0.
- `go test -c -tags 'integration components' -o <temp> ./tests/integration` →
  exit 0 (новый `TestWindowsSplitLab` компилируется; не запускался — нет прав).
- `go run ./cmd/devcheck arch` → `result=pass`, 236 рёбер, 0 нарушений.
- Реальная роль `bypass-manager.exe helper` (stdin-кадры, без прав
  администратора, бэкенд не вызывается): `{"type":"exec",...}` →
  `{"ok":false,...,"error":"неизвестная операция: exec","v":1}`;
  `{"type":"tun_create",...,"command":"calc.exe"}` → `битый кадр запроса:
  json: unknown field "command"`; `name=bypass-tun-proto` с `split:true` и
  `exclude` → `split accepts only name and port`; чужое имя →
  `invalid TUN adapter name`; `service_start mpssvc` и `service_stop Dnscache`
  → `service is not in the product allowlist`.
- Синтаксис `tools/lab/live-wintun-split.ps1`:
  `[System.Management.Automation.Language.Parser]::ParseFile` → ошибок нет в
  pwsh 7 и в Windows PowerShell 5.1 (файл сохранён UTF-8 с BOM; исполнение —
  только pwsh 7 по `#requires`).
- `gofmt -l` по изменённым Go-файлам (с приведением CRLF→LF) → пусто.
- `git diff --check` → exit 0.
- YAML workflow разобран `yaml.safe_load` → jobs `['driver','split','linux']`.

§3, выполнено локально 22.12.2026 (те же условия, Windows, Go 1.27.4,
без прав администратора, gcc/cgo нет — `-race` недоступен):

- `go test -count=3 -timeout 300s ./internal/component/flowproxy` →
  `ok github.com/Blazeeers/bypass-manager/internal/component/flowproxy 192.398s`
  (включая 10 новых тестов §3 и все прежние U1–U5/Phase1/binding).
- `go test -count=10 -run 'TestUDPDegradedSwitchBlockedNoTransmission|TestUDPDegradedTargetSwitchesOnlyOnNewAttemptNoReplay|TestUDPErrorClosePacketBeforeEvaluate' -timeout 280s ./internal/component/flowproxy`
  → `ok ... 111.748s` (race-подход без `-race`: повторения и проверка
  синхронизации map `replies`/`uc.Close`).
- `go test -count=20 -run TestUDPRetireSerializedWithReplies -timeout 120s ./internal/component/flowproxy`
  → `ok ... 70.597s` (много ответов + закрытие одновременно: ровно одно
  закрытие, `FirstReply` не позже `FlowClose`, `FirstReplyAt` совпадает).
- Копия HEAD (`git archive HEAD` во временный каталог + новые тесты):
  `go test -run TestUDPBindingEventsCarryPerTargetDecision ./internal/component/flowproxy`
  → FAIL по правильной причине: `FirstReply ID 2 ... Allowed:[direct]
  DecisionReason:policy_b ... ожидалось [vpn-a]/policy_a` (решение из rec).
- `CGO_ENABLED=0`, `gcc` не найден → `-race` локально недоступен; шаг `race`
  в `.github/workflows/go-ci.yml` поднят до `-timeout 300s`.
- `go test -count=1 -timeout 120s ./cmd/bypass-manager` → `ok ... 0.890s`.
- `go build ./...` → exit 0; `GOOS=windows GOARCH=amd64 go build ./...` → exit 0.
- `go vet -tags 'integration components' ./...` → exit 0.
- `GOOS=linux GOARCH=amd64 go test -c -tags components -o <temp> ./cmd/bypass-manager`
  → exit 0 (новые `TestFullTunnelIsolated` UDP-серии и `TestSplitIsolated`
  UDP v4/v6 компилируются; live не запускался — нет Linux netns/TUN).
- `go test -c -tags 'integration components' -o <temp> ./tests/integration`
  → exit 0 (расширенный `TestWindowsSplitLab` с UDP-сценариями компилируется;
  live не запускался — нет прав администратора).
- `gofmt -l` по изменённым Go-файлам → пусто; `git diff --check` → exit 0
  (предупреждения Git только о LF→CRLF); `go build ./...` → exit 0.
- `.github/workflows/go-ci.yml`: `race` шаг `-timeout 180s` → `-timeout 300s`
  (новые UDP-тесты под `-race`; тесты не ослаблялись).
- `go run ./cmd/devcheck arch` → `result=pass`, 236 рёбер, 0 нарушений;
  `go run ./cmd/devcheck naming` → `result=pass`, совпадений 0.
- `C:\Program Files\Git\bin\bash.exe -n tools/lab/linux-guard.sh` → exit 0
  (Git bash на машине есть; исполнение — в CI на ubuntu-latest).

Не выполнялось (WILL RUN/BLOCKED): `TestWindowsSplitLab` в opt-in job `split`
и UDP-сценарии `TestFullTunnelIsolated`/`TestSplitIsolated` в job `linux`
(после пуша в CI; локально нет Linux netns/TUN и прав администратора),
Windows VM-стенды §2/§3, проверка из РФ.

## §4. Низкая скорость при хорошем ping и подбор узла — 22.12.2026

База: ветка `Go-migration`, HEAD `2e54fa7`, правки — в рабочем дереве (не закоммичены).
Артефакт стенда: [section4-lowrate-bench.md](section4-lowrate-bench.md) (копия MD-отчёта
прогона; JSON остался в `%TEMP%\bm-e-lowrate.json`).

### Найденные пробелы и правки

Воспроизведено тестами до фикса (`internal/daemon/quality_sec4_test.go`, вывод до правок):
`TestQualitySmallStreamNotDegradedByBytes` → `малый поток классифицирован как degraded
(state=degraded, end=1m0s)`; `TestQualityBulkDemandDegradesAndEventsCarryMetrics` →
`rtt_ms = <nil>, хотим 12..16 мс`; `TestQualityPinnedKeepsRouteWithDiagnostics` →
`pinned A: Plan="proxy" [proxy] reason="quality_degraded", хотим маршрут direct сохранён`.

1. **Стартовые настройки §4 не были единой конфигурацией.** `DefaultClassifierConfig`
   давал `RecoveryObservations=2` (два здоровых наблюдения с разносом 10 с), лимит
   `MaxSwitches=2/10m` без минимального интервала между переключениями. Добавлено поле
   `quality.ClassifierConfig.MinSwitchInterval` (по умолчанию **0** — обратная
   совместимость: существующие тесты и их значения не менялись),
   `quality.StarterClassifierConfig()` = окна **5 с**, `ConsecutiveWindows=3`,
   `MinSwitchInterval=30s`, `RecoveryObservations=3`, `RecoveryGap=5s` (три соседних
   хороших окна), остальные пороги из Default (в т.ч. `Hold=120s`, `MaxSwitches=2`,
   `SwitchWindow=10m`). `SwitchBudget` получил `BlockReason`/`NodeRotationBlockReason`
   (`switch_cooldown` / `switch_budget_exhausted`); `AdaptiveSession.qualityConfig()/
   setQualityConfig()` применяет одну конфигурацию к классификатору, бюджету пути и
   бюджету узлов; `LabOptions.QualityConfig` передаёт её в стенд. `TestQualityStarterConfigApplied`
   доказывает: 2 плохих окна — не degraded, 3 — degraded; после hold 120 с 2 хороших окна —
   ещё нет восстановления, 3-е — `quality.recovered`; повторная деградация через 15 с
   блокируется `blocked_by=switch_cooldown`, маршрут остаётся direct.
   `setQualityConfig` берёт `qualityMu` и меняет `nr.switchBud` под `nr.mu`; при уже
   запущенном фоновом цикле оценки (`qualStop != nil`) живые classifier/switchBud НЕ
   подменяются (возврат false), т.к. их читатели не держат `qualityMu` — иначе была бы
   гонка; проверено `TestQualitySetConfigWithLoopRunningRefused`. Смена настроек боевой
   сессии — через пересоздание сессии.
2. **События API не сохраняли метрики и причины.** `qualityEventData` теперь пишет
   `goodput_unit=bytes/s`, `rtt_unit=ms`, `jitter_unit=ms`, `loss_unit=fraction`,
   `window_s=5`, `rtt_ms`/`jitter_ms`/`loss` (null при отсутствии измерения, не 0),
   `loss_sample`, `timeline` (последние 6 окон: start_ms/end_ms/goodput_bps/bytes/
   covered_s/valid/demand_confirmed), `candidates` (политика по direct/proxy и выбранный),
   `choice_reason`/`reject_reason`; `quality.recovered` и `routing.action_required` — те же
   поля; `node.changed`/`node.recommended`/`routing.action_required` ранжирования несут
   `candidates` (выход/узел, число отсчётов, окно, observed_ms, selected; метрики
   `goodput_bps`/`rtt_ms`/`jitter_ms`/`loss` — только при наличии измерения, поле отсутствует
   при неизвестной метрике; для rank — `rankCandidatesView` из `node_router.go`, также в
   `publishNodeChanged` и `publishRankBlocked`; проверено `TestRankEventsCarryCandidates` и
   `TestRankCandidatesViewFieldsOnlyWhenMeasured`), `choice_reason`,
   `reject_reason`, `goodput_unit=bytes/s`. Существующие поля и типы сохранены
   (`window_goodput_bps`, `baseline_bps`, `drop`, `slow_windows`, ...). `quality.Tracker.Observed`
   отдаёт сырые RTT/jitter/loss с числом пар и размером выборки потерь.
3. **Малый поток классифицировался как замедление по числу байт.** `sampleQualityFlows`
   выставлял `OnDemand=true` по любому приросту TCP. Теперь спрос подтверждается приростом
   только для ПОТОКА (FlowID), показавшего объём не ниже минимального уровня класса
   (`MinProfileGoodput(general)=16 КиБ/с` за такт). Признак объёма хранится по FlowID:
   пока поток открыт и виден в `Flows()` (включая уже ограниченный сервером до 1024 Б/с
   открытый большой запрос), demand продолжается и degraded срабатывает за 3 окна; при
   исчезновении потока из снимка (закрытие/ошибка/смена epoch) запись удаляется, а при
   отсутствии объёмного прироста дольше `sampleBulkTTL=3m` (> `qualityDegradeHold=120s`)
   признак объёма снимается. Поэтому новый малый поток на том же host:port/path/upstream
   не наследует bulk и старую базу. Таблица ограничена числом активных потоков и жёстким
   cap `sampleBulkMaxFlows=4096`; `sampleSeen`/безлимитные ключевые map удалены.
   Регрессии: `TestQualitySmallStreamNotDegradedByBytes` (свежий ключ, 60 с × 2 КиБ/с →
   не degraded); `TestQualityBulkClosedThenSmallSameKeyNotDegraded` (до фикса падал:
   «новый малый поток на том же ключе унаследовал bulk закрытого потока: state=degraded»;
   теперь bulk 64 КиБ/с → закрытие 5 с → новый FlowID 2 КиБ/с 30 с на том же ключе →
   не degraded, `quality.degraded` 0, Plan direct); `TestQualityBulkTTLExpiresForThrottledFlow`
   (throttled-поток даёт degraded за 3 окна, после TTL признак объёма снят, запись удалена,
   demand по приросту больше не синтезируется). Большой поток 64 КиБ/с → ограничение
   1024 Б/с даёт те же 3 окна и degraded. Простой UDP-поток без подтверждения спроса окон
   не создаёт.
4. **Закреплённый A переключался.** `qualityBlockedBy` не учитывал `nr.pinned`; добавлено
   `blocked_by=pinned`, маршрут сохраняется, публикуются `quality.degraded` с диагностикой
   и `routing.action_required`. Ручной пресет (`select_path_off`) проверен и стендом:
   `Plan=direct [direct] reason=default_path`, `blocked_by=select_path_off`,
   `action_required=0`, попытка идёт через A и медленная. `TestQualityNoAlternativeNoCycles`:
   при `ProxyAllowed=false` degraded фиксируется один раз, переключений 0, recovered 0.
5. **Потери UDP не выводятся из молчания** (`TestQualityUDPSilenceNoLoss`: без нумерованной
   пробы `Tracker.Loss` недостоверен, `Quality.Loss.Valid=false`, state не degraded);
   пассивные байты UDP в goodput не идут. Активные пробы — только в рамках бюджета
   (`probeUDPExit`/`probe` резервируют и коммитят байты; в простое счётчики 0).

### Стенд с двумя выходами (вариант E, сценарий `lowrate`)

`tools/lab/bench/lowrate.go` (+lab-хуки в `internal/daemon/lab_session.go`:
`LabQualityKey/LabTracker/LabState/LabSubscribe/LabCompareUDP`, `LabOptions.QualityConfig/
QualityProfile/QualityUDPTarget`). Новый вариант E и сценарий `lowrate` изолированы:
дефолтный `all` их не включает, `-variants E` допустим только с `-scenarios lowrate`;
сценарии/ориентиры A/B/C и D не менялись (общие правки D — только аддитивные счётчики
решений по primary/причине; быстрый смоук D idle и A/B/C idle на scale 0.05 — exit 0).

Что делает стенд (всё на loopback 127.0.0.1, helper-процессы отдельные: `echo`, `upstream`,
`gen`, новый `udpresp`):
- выход A (прямой путь) — малый RTT, начальная скорость 1 МиБ/с; серверный лимитер в
  процессе `upstream` (monotonic `time.Now/Since`, token bucket) через 36 с режет
  target→client до **1024 Б/с** на 40 с, затем восстанавливает 1 МиБ/с (`Recover`);
- выход B (proxy) — задержка ответа CONNECT **+60 мс** на сервере `upstream`, нормальная
  скорость; запросы переписываются на независимый `echoB`;
- UDP — новый процесс `udpresp` (udpresponder, протокол BMU1 с номерами seq): выход A —
  потери `seq%5==0` и задержка 20 мс на чётных, выход B — чистый; пробы идут реальным
  `compareUDPExits`/`probeUDPExit` через SOCKS5 UDP ASSOCIATE заглушек выходов к
  доверенной `quality_udp_target`, профиль `min_metrics=1`, 3 окна `quality.Rank`;
- классификатор/PlanFlow — реальные `quality.Classifier` (StarterClassifierConfig) и
  `AdaptiveSession.PlanFlow` за production-фильтром Avoid/Strict (`DCollector`).

Точная команда (Windows, без админа, ~5 мин 20 с):

```
go run -tags lab ./tools/lab/bench -variants E -scenarios lowrate -scale 1 -repeats 1 -warmup 0s -out C:\Users\Egor Egorov\AppData\Local\Temp\bm-e-lowrate.json -md C:\Users\Egor Egorov\AppData\Local\Temp\bm-e-lowrate.md
```

Фактический прогон 22.12.2026 (Go 1.27.4 windows/amd64, 16 ядер, wall **321.438 с**
(wallMs=321438), EXIT=0, проверок **20/20 «да»**; шкала и счётчики — из
[section4-lowrate-bench.md](section4-lowrate-bench.md)):

| Что | Измерено |
|---|---|
| A до ограничения | медиана 1 048 400 Б/с (нормальная скорость), последняя 1 048 400 Б/с |
| A после серверного ограничения | 1 024 Б/с (последняя точка фазы throttle), 3 плохих окна → `quality.degraded` (slow_windows=3, window_goodput_bps=1024) |
| Авто: следующая попытка после degraded | primary=**proxy**, reason=`quality_degraded`, 114 272 256 байт за 3187 мс → **35 855 649 Б/с** (нормальная скорость B) |
| Восстановление | `quality.recovered` через **130.1 с** после degraded (hold ≥120 с + 3 хороших окна), state=healthy, Plan=direct |
| Авто: попытка после восстановления | primary=**direct**, reason=`direct_confirmed`, 361 412 Б/с |
| Ручной режим | state=degraded, Plan=direct [direct] reason=`default_path`, попытка direct 656 Б/с (2048 байт за 3123 мс), blocked_by=`select_path_off`, action_required=0 |
| Диагностика в событии | `goodput_unit="bytes/s"`, window_s=5, timeline=6, candidates=2, choice_reason=`keep_direct`, reject_reason=`select_path_off` |
| Простой (12 с) | probes=0, qualityRequests=0, attempts=0, skipped=0, keys=0, degraded=0 |
| Малый поток (2 КиБ/с, 32 с) | state=`insufficient_data`, degraded=0, Plan=direct, attempts=0, скорость 2048 Б/с |
| UDP через A (lossy) | loss=**0.200**, sample=**30**, получено 24, jitter=**16.94 мс**, RTT 0.00 мс (loopback, шаг часов Windows ~0.5 мс; метрика валидна ≥0), ответчик received=90 dropped=18 |
| UDP через B (clean) | loss=**0.000**, sample=30, получено 30, jitter=**0.09 мс**, RTT 0.00 мс, dropped=0 |
| UDP выбор | `quality.Rank` за 3 окна → primary=`alt-b`, allowed=[alt-b,proxy], reason=`confirmed_goodput` |
| Бюджет активных проб | лимит 10 485 760 байт; UDP-этап: 17 100 байт / 342 пакета, attempts=6 ok=6 failed=0; авто-этап: 0 активных проб (лимит 10 485 760, TCP=0 UDP=0) |
| Освобождение ресурсов | Released=true (авто, ручной, простой/малый поток, UDP — отдельные проверки) |

Уточнения к артефакту прогона: отчёт перегенерирован 22.12.2026 после правок
`report.go`/`lowrate.go`; строка «счётчики проб только авто-этапа … TCP=0 UDP=0» —
пассивный классификатор, активных проб нет; счётчики **UDP-этапа** печатаются отдельной
строкой: UDP=17 100 байт / 342 пакета, attempts=6 ok=6 failed=0 skip=0 (проверка «UDP:
активные пробы в рамках бюджета, бюджет учтён»). Колонка «Факт. длительность замера,
с = 330.00» — это EffectiveSec (плановая); фактическая стена — **321.438 с** (wallMs=321438),
она же напечатана в разделе E. Строка E в «Сводке по сценариям» нулевая (CPU/RSS/байты
процесса стенда в E не измеряются) — под таблицей стоит отсылка к разделу «Вариант E»;
строка «простой: probes=…» использует `ScheduledProbes`. В прогоне 20 проверок: 18
исходных + «ручной режим: освобождение ресурсов после Close» (Released=true) и
«простой и малый поток: освобождение ресурсов после Close» (Released=true).

Ограничения стенда: это **loopback-заглушки**, а не реальные Xray/sing-box и не полевая
сеть РФ. RTT/jitter/loss пассивного TCP в событиях честно `null` (пассивный трекер их не
измеряет); RTT/jitter/loss проверены активной нумерованной UDP-серией. Задержка RTT выхода B
эмулируется паузой CONNECT на сервере-заглушке; лимитер A — серверный token bucket на
монотонных часах. `warmup` в E не используется (фазы отсчитываются от первого байта).

### Проверки §4 (локально, Windows, Go 1.27.4, без админа, gcc/cgo нет)

- `go test ./internal/daemon -run 'Quality|Rank|V[345]|NodeRouter|Network' -count=3` →
  `ok github.com/Blazeeers/bypass-manager/internal/daemon 33.509s`.
- `go test ./internal/domain/quality -count=3` → `ok ... 0.610s`.
- `go test ./internal/daemon -count=1` → `ok ... 49.045s`.
- `go test -tags lab ./tools/lab/bench -count=1` → `ok ... 1.811s` (включая
  `TestELimiterRecoverPhases`, `TestEUDPKnownNumberPolicy`, `TestSelectScenariosELowrateOnly`;
  в `d_test.go` неизвестным вариантом теперь `Z`, `E` — допустимый).
- `go build ./...`, `GOOS=windows go build ./...`, `GOOS=linux go build ./...` → exit 0;
  `go build -tags lab` под windows и linux → exit 0; `go vet -tags lab ./tools/lab/bench` → exit 0.
- `go vet -tags 'integration components' ./...` → exit 0.
- `go run ./cmd/devcheck arch` → `result=pass`, рёбер 236, нарушений 0;
  `go run ./cmd/devcheck naming` → `result=pass`, совпадений 0.
- `gofmt -l` по новым файлам и изменённым с LF — пусто; `node_router.go`,
  `quality_degrade.go`, `quality_sample.go` — единственное расхождение gofmt в рабочей
  копии это CRLF→LF всего файла (содержимое после нормализации LF — без расхождений).
- `git diff --check` → exit 0.
- После закрытия замечаний приёмки и ревью §4 (candidates в rank-событиях `node.changed`
  из `node_router.go` и `routing.action_required` из `publishRankBlocked`; поля candidates
  только при измерении; `setQualityConfig`/`ensureQuality`/`qualityConfig` под `qualityMu`;
  bulk по FlowID с удалением закрытых потоков, TTL 3m и cap 4096; Released-проверки ручного
  и idle/small этапов стенда; PASS-лог Windows split-стенда только после успешных
  подтестов): новые тесты `TestRankEventsCarryCandidates`,
  `TestRankCandidatesViewFieldsOnlyWhenMeasured`, `TestQualitySetConfigWithLoopRunningRefused`,
  `TestQualityBulkClosedThenSmallSameKeyNotDegraded`, `TestQualityBulkTTLExpiresForThrottledFlow`
  — ok. Команды этого прохода (фактические выводы):
  - `go test -count=3 -timeout 300s ./internal/daemon -run 'Quality|Rank|V[345]|NodeRouter|Network'`
    → `ok ... 33.634s` (первый прогон после правки `ensureQuality` упал по таймауту:
    `ensureQuality` брал `nr.mu`, а вызывается из `nodeRouter.confirmNode`, который уже
    держит `nr.mu` → дедлок; `nr.switchBud` из `ensureQuality` убран, обновляется только
    в `setQualityConfig` под `nr.mu`; повтор `-count=3` — ok);
  - `go test -count=1 ./internal/daemon` → `ok ... 48.842s`;
  - `go test -tags lab ./tools/lab/bench -count=1` → `ok ... 1.831s`;
  - `go build ./...`, `go vet -tags 'integration components' ./...`,
    `go vet -tags lab ./tools/lab/bench`, `GOOS=windows go test -c -tags 'integration components'
    ./tests/integration` → exit 0; devcheck arch 236/0, naming pass; `git diff --check` → 0;
  - полный прогон стенда E/lowrate перезапущен: **20/20 «да»**, wall **321.438 с** (wallMs=321438),
    артефакт [section4-lowrate-bench.md](section4-lowrate-bench.md) перегенерирован.
- Смоук обратной совместимости: `-variants D -scenarios idle -scale 0.05` (6 с) и
  `-variants A,B,C -scenarios idle -scale 0.05` (18 с) → exit 0; `-variants E -scenarios failover`
  → отказ «доступен только с вариантом D» (exit 2).

### Статусы §4

- **PASS (unit, локально):** все одиннадцать новых тестов §4 (`quality_sec4_test.go`:
  SmallStream, BulkClosedThenSmallSameKey, BulkTTLExpires, BulkDemand+события, Pinned,
  NoAlternative, StarterConfig, SetConfigWithLoopRunningRefused, RankEventsCarryCandidates,
  RankCandidatesViewFieldsOnlyWhenMeasured, UDPSilenceNoLoss) и существующие Quality/Rank/
  V3–V5/NodeRouter; `-count=3` стабильно; `-race`-специфичных гонок не добавлялось (новые
  поля под существующими мьютексами `qualityMu`/`sampleMu`/`alt.mu`; `setQualityConfig`
  не подменяет живые объекты при запущенном цикле).
- **PASS (loopback-стенд, локально):** `lowrate` E 20/20 «да», 321.438 с, см. выше.
- **BLOCKED (реальные движки):** поведение §4 не проверялось через реальные Xray/sing-box
  и реальный TUN — для этого нужен Windows/Linux стенд с движками; локальный стенд
  использует только loopback-заглушки.
- **BLOCKED (сеть РФ, реальный сон/смена сети):** полевых проверок §4 нет; смена сети/
  устаревшие измерения проверены только unit-сценариями (`TestV5... stale_samples_ignored`,
  `stop_and_network_change_drop_late_result`) и сбросом поколения, не реальным Wi-Fi→Ethernet
  или сном.
- **BLOCKED (локально `-race`):** `CGO_ENABLED=0`, gcc/cgo отсутствуют; повторения
  выполнены `-count=3` на Windows, `-race` — только в Linux CI.

## §5. Смена сети и сон — 22.12.2026

База: ветка `Go-migration`, HEAD `d2f7677`, правки — в рабочем дереве (не закоммичены).

### Найденные пробелы (сверка с §5)

1. **Ключ сети не отражал исходный маршрут, индекс, адреса и DNS.** `NetworkKey`
   брал только MAC→шлюз→SSID; при Wi-Fi→Ethernet с тем же шлюзом или при новом адресе
   на том же имени интерфейса ключ не менялся. Детекторы Windows/Linux брали только
   SSID/шлюз (`netsh`/`route print`/`nmcli`/`ip route`), без индекса, v4/v6-адресов и DNS;
   собственный TUN не исключался. Событий ОС не было — только опрос из `routingTick` (5 с).
2. **Сброс при смене сети был неполным.** `networkTick` увеличивал `epoch`, отменял
   сравнения (`stopComparison`) и действия, но не сбрасывал `quality.Tracker`,
   классификатор, деградации, сэмплы спроса и гистерезис/выбранный путь в `nodeRouter`;
   ранжирование узлов не фильтровало ключи трекера по сети. Воспроизведено тестом до
   фикса: `TestNetworkChangeLegacyDetectorResetsEstimates` на HEAD `d2f7677` падает
   («трекер сохранил оценки прежней сети: [{... old.example 443 direct ...}]»), в рабочем
   дереве — проходит.
3. **Внешний сеанс не следил за сменой сети.** `externalSession.watch` проверял только
   готовность собственного TUN (`splitReady`/`fullTunnelReady`); смена исходного
   интерфейса оставляла движок привязанным к старому `bind_interface`. Не было
   пересборки движка/моста, подтверждения пути и передачи данных до `Running=true`,
   ограниченного backoff, реакции на пробуждение после сна.
4. **Не было объединения уведомлений и события ОС.** Требовались события ОС + редкий
   резервный опрос и один пересмотр на серию уведомлений.

### Исправления

- **Ключ и снимок сети** (`internal/domain/routing/network.go`): `NetworkSnapshot`
  (маршруты по умолчанию v4/v6 с `Gateway/Interface/IfIndex/Metric`, адреса v4/v6,
  DNS, SSID/MAC), `Key()` (лучший маршрут каждого семейства по метрике, стабильная
  сортировка адресов/DNS, `bypass-tun-*` исключаются), `StableKey()`/`OfflineNetworkKey`
  («сети нет» — отдельный переход), `IsOwnTUNInterface`; прежний `NetworkKey` сохранён.
- **Детекторы** (`cmd/bypass-manager/netinfo_*.go`, платформенный разбор в
  `netinfo_parse.go`, общий для тестов на фикстурах):
  - Windows: один снимок PowerShell `Get-NetRoute/Get-NetIPAddress/Get-DnsClientServerAddress/
    Get-NetAdapter` (JSON, без локалезависимого текста, без админа; проверено на этой
    машине: `iface="Ethernet" ifIndex=15 gw="192.168.0.1" key="net-4fb0ab4e1c6272aa"`);
    резерв без PowerShell — `net.Interfaces` + `route print -4 0.0.0.0` + `netsh wlan`.
  - Linux: `ip -o -4/-6 route show default`, `ip -o addr show` (только адреса
    интерфейсов-источников, без TUN/lo/link-local), `/etc/resolv.conf`, `nmcli` SSID.
  - События ОС: Windows `iphlpapi!NotifyAddrChange`/`NotifyRouteChange` (асинхронная
    форма с OVERLAPPED, отмена `CancelIPChangeNotify`; stdlib `syscall`, без cgo и
    внешних зависимостей; `TestWindowsNetworkWatchCancel` PASS); Linux — netlink
    `AF_NETLINK/NETLINK_ROUTE` (link/addr/route группы): неблокирующий сокет
    (`SetNonblock`), читатель сам опрашивает его с паузой 100 мс и проверяет ctx,
    дескриптор закрывается ровно один раз (`defer syscall.Close(fd)` в читателе,
    без закрытия из второй горутины — нет двойного close/fd-reuse); при
    недоступности — `Watch` возвращает nil/закрытый канал, остаётся опрос.
  - Windows fallback не меняет ключ при деградации источника: `windowsNetInfo`
    (общий экземпляр `sharedWindowsNetInfo` для daemon и внешнего наблюдателя)
    помнит последний удачный PowerShell-снимок (`lastPS` под `mu`); если
    PowerShell отказал/таймаут, а резервный снимок описывает то же физическое
    подключение (`samePhysicalConnection`: IPv4-маршрут по умолчанию — шлюз,
    индекс/имя интерфейса; IPv4-адреса источника; MAC с нормализацией формата;
    IPv6/DNS в резерве не сравниваются как недоступные), возвращается последний
    PowerShell-снимок — ключ/epoch/оценки не меняются и движок не пересобирается.
    Другое подключение в резерве или резерв до первого PS-снимка возвращаются
    как есть (реальная смена сети).
  - `tools/lab/netchange-windows.ps1`: `ConvertTo-Json -Depth 5 -Compress`
    (было `-Depth 5,Compress` — PowerShell читал `5,Compress` как object[] и
    падал), маршруты по семействам (`Get-NetRoute -AddressFamily IPv4|IPv6
    -DestinationPrefix ... -ErrorAction SilentlyContinue`) — без IPv6-маршрута
    по умолчанию `::/0` больше не бросает исключение при `$ErrorActionPreference='Stop'`.
    Реальный read-only запуск `-Mode snapshot` в pwsh 7 и Windows PowerShell 5.1
    → exit 0, JSON с `routes`/`addrs` (Ethernet ifIndex 15, gw 192.168.0.1);
    парсеры 5.1 и pwsh 7 → 0 ошибок; UTF-8 с BOM.
- **Daemon** (`internal/daemon/network.go`, `server.go`, `adapters.go`):
  `NetworkSnapshotDetector` и `NetworkEventSource` (опциональные интерфейсы; простой
  `NetworkDetector` совместим); `networkEventLoop` объединяет серию уведомлений
  (`networkDebounceQuiet=400ms`, `networkDebounceMax=2s`) в один `networkTick`;
  закрытие канала событий раньше ctx (API iphlpapi недоступен) снимает канал из
  select (`events = nil`) — без busy-loop и вечно сдвигаемого debounce, остаются
  `stopCh` и резервный опрос; мёртвый `Server.NotifyNetworkChange`/`networkEventCh`
  удалены;
  `routingTick` у событийного детектора делает редкий резервный опрос
  (`networkFallbackEvery=30s`, вне такта — PowerShell не задерживает планировщик), у
  простого — как раньше. На смене ключа (включая offline/возврат): `epoch++`,
  `network.Store(newKey)`, очистка целей проб, `resetNetworkEstimates` — ожидание
  отмены активных сравнений (`stopComparison`), `Tracker.ClearAll`,
  `Classifier.ClearStates`, очистка деградаций/событий/сэмплов спроса,
  `nodeRouter.resetNetworkEstimates` (endpoints, nodeRank, path, degradeSince,
  switchBud); `invalidateActions`; политика (VPN-only/proxy_forbidden) и закрепление
  не меняются; событие `networks.changed` несёт `key`, `prev`, `generation`.
  `keysForNodeLocked` отбрасывает ключи трекера другой реальной сети (`net-*`).
- **Внешний сеанс** (`cmd/bypass-manager/external.go`, `netrecover.go`):
  `externalLaunchSpec.launchRun` — пересборка конфига движка с привязкой к текущему
  исходному интерфейсу (`pinSplitExits`/`pinFullExits`, новый `splitPlan`/имя TUN,
  свежий порт), запуск процесса/моста, подтверждение пути (`waitPathWith`) и передачи
  данных (`confirmDataPath` при `DataProbe`) до `Running=true`; адаптивная сессия
  пересоздаётся через `ExecutorCandidate.AdaptiveFactory` (daemon берёт текущее
  состояние профиля/запретов), старый run останавливается и освобождает
  процесс/TUN/lease/adaptive (одно активное поколение). Закрытый канал событий
  `s.netEvents` снимается локальной копией (`netEvents = nil`) — без busy-loop;
  остаются ctx, таймеры пути и резервный опрос. `watch` наблюдает сеть:
  снимок от `netInfoPort()`, события ОС, резервный опрос 30 с, debounce серии
  (`networkEventCoalescer`, 300 мс / max 600 мс). На смене ключа: `netGen++`,
  `Running=false`, `Path=unknown`, `PathMeasuredAt` сбрасывается, старый run
  останавливается; пересборка повторяется с backoff `[1s,2s,4s,8s,16s,30s]`
  (7 попыток), после исчерпания — `Running=false`, `Path=unavailable`, причина
  «исчерпало попытки», повтор только на следующей смене сети (нет бесконечного цикла
  перезапусков). `stop` отменяет `watchCtx`, прерывает backoff/пересборку, гасит
  процесс, ждёт выхода наблюдателя, идемпотентен. Пробуждение после сна: разрыв
  времени между итерациями > `wakeGap` (45 с) → `onWake`: `Running=false` до повторной
  пробы пути; путь подтверждён — `Running=true` без пересборки, нет — пересборка с
  backoff. (В симуляции время/события инъецируются; реальный сон см. статусы.)
- **Тесты**: `internal/domain/routing/network_snapshot_test.go`,
  `internal/daemon/network_p1_test.go`, `internal/daemon/network_legacy_test.go`,
  `cmd/bypass-manager/netinfo_parse_test.go`, `cmd/bypass-manager/netinfo_windows_test.go`,
  `cmd/bypass-manager/netrecover_test.go`, `cmd/bypass-manager/netchange_integration_windows_test.go`
  (тег `windows && integration`, только VM/админ), `cmd/bypass-manager/netinfo_events_linux_test.go`
  (тег linux: 20 циклов watch/cancel, канал закрывается, fd не течёт; на Windows
  только компиляция `GOOS=linux go test -c`), `cmd/bypass-manager/external_adaptive_lab_test.go`
  (тег lab: `launchRun` до `installAdaptive` с ошибкой → свежая AdaptiveSession
  Retire'нута, `Plan` → `not_ready`). Регрессии деградации источника и нитов:
  `TestSamePhysicalConnection`, `TestWindowsNetInfoFallbackKeepsKey` (PS OK →
  fallback того же подключения → тот же ключ и полный PS-снимок; другой шлюз/
  индекс → ключ меняется; fallback до первого PS-снимка работает),
  `TestWindowsNetInfoFallbackExternalNoRebuild` (деградация источника → 0
  пересборок/поколений, реальная смена → пересборка), `TestNetworkSourceDegradationKeepsKey`
  (daemon: epoch/networks.changed не растут), `TestNetworkTickAfterStopNoop`
  (после stopCh снимок не читается), `TestExternalWatchCancelOnChildDone`
  (watchCtx отменяется при выходе по childDone). До фикса: fallback менял ключ
  (`net-cd79…` ≠ `net-c565…`) и запускал пересборку (`attempts=1 gen=1`), childDone
  оставлял `watchCtx` живым, ранняя ошибка `launchRun` оставляла adaptive armed
  (`reason="default_path"` вместо `not_ready`); после — PASS.
  Регрессии закрытого канала событий:
  `TestNetworkEventLoopClosedChannelNoSpin` (2 подтеста: событие+закрытие — пересмотр
  в тихое окно 25 мс, не в max 400 мс; канал закрыт сразу — нет пересмотров, резервный
  опрос работает), `TestExternalClosedEventChannelNoSpin` (2 подтеста: закрытый канал
  без событий — ровно одно чтение ключа, stop без зависания; poll при закрытом канале
  ловит смену/offline/возврат). До фикса: daemon — «пересмотр не выполнен в тихое окно»
  и «samples=1» при немедленно закрытом канале; external — «чтений ключа 7, хотим 1».

### Проверки §5 (локально, Windows, Go 1.27.4, без админа, gcc/cgo нет)

- `gofmt -l` по всем изменённым/новым `.go` (29 файлов, включая правку стенда
  `tests/integration/split_windows_lab_test.go` и новые linux/lab-тесты) → пусто.
- `go build ./...`; `GOOS=windows|linux|darwin GOARCH=amd64 go build ./...` → exit 0.
- `go vet -tags 'integration components' ./...` → exit 0.
- `go test -count=3 -timeout 600s ./internal/daemon -run 'Network|Quality|Rank|V[345]|NodeRouter|Adaptive'`
  → `ok github.com/Blazeeers/bypass-manager/internal/daemon 36.978s`.
- `go test -count=1 -timeout 600s ./internal/daemon` → `ok ... 51.716s`.
- `go test -count=1 ./cmd/bypass-manager ./internal/domain/routing ./internal/domain/quality`
  → все `ok` (cmd — 4.571s); `go test -count=1 -tags lab ./cmd/bypass-manager -run
  TestLaunchRunRetiresAdaptiveOnEarlyFailure` → `ok ... 0.147s`.
- `go test -c -tags integration ./cmd/bypass-manager` (windows) → exit 0;
  `go test -c -tags 'integration components' ./tests/integration` (windows и
  `GOOS=linux GOARCH=amd64`) → exit 0; `GOOS=linux go test -c -tags components
  ./cmd/bypass-manager` → exit 0.
- `go run ./cmd/devcheck arch` → `рёбер проекта: 238, нарушений: 0`, pass;
  `naming` → `совпадений: 0`, pass; `git diff --check` → exit 0.
- `TestWindowsSnapshotLive` → `snapshot: iface="Ethernet" ifIndex=15 gw="192.168.0.1"
  routes=1 addrs=[192.168.0.151/24] dns=[192.168.0.1 fe80::...] key="net-4fb0ab4e1c6272aa"`,
  PASS (реальный снимок этой машины, PowerShell 5.1/7 без админа).
- `TestWindowsNetworkWatchCancel` → PASS (подписка iphlpapi отменяется, канал
  закрывается за <1 с).
- Воспроизведение до фикса: копия `network_legacy_test.go` в worktree HEAD `d2f7677` →
  `--- FAIL: TestNetworkChangeLegacyDetectorResetsEstimates ... трекер сохранил оценки
  прежней сети`; в рабочем дереве — PASS.

### Статусы §5

- **PASS (unit/симуляция, локально):** Wi-Fi→Ethernet при обоих активных (маршрут/
  индекс, тот же шлюз), исчезновение и возврат сети (offline-ключ), новый адрес при том
  же имени, смена DNS, игнор `bypass-tun-*` (маршрут/адрес/DNS), дебаунс серии
  уведомлений → один пересмотр, отмена устаревшей пробы и увеличение поколения,
  устаревший ответ не возвращает старый маршрут и не публикует выбор, сброс оценок
  quality.Tracker/классификатора/nodeRouter, фильтр чужой сети, backoff
  `[10ms,20ms,40ms]` (тестовая шкала; боевая `[1,2,4,8,16,30]s`) и отсутствие попыток
  после исчерпания, Stop во время backoff и во время блокирующей пересборки (наблюдатель
  выходит, процессов/run нет, повторный Stop идемпотентен), сохранение политики и TUN
  при пересборке, симуляция сна/пробуждения скачком инъецированного времени + события
  (мёртвый путь → пересборка, живой → Running без пересборки), закрытие канала
  событий ОС раньше ctx (daemon и внешний watch: без spin/лишних пересмотров,
  debounce в тихое окно, резервный опрос и Stop работают).
- **PASS (live-детектор, локально):** реальный снимок сети Windows и отмена подписки
  iphlpapi (см. выше).
- **WILL RUN CI/вручную (реальная смена сети):** `TestNetChangeLabWiFiEthernet`,
  `TestNetChangeLabNewAddressSameInterface`, `TestNetChangeLabSleepWake` в
  `cmd/bypass-manager/netchange_integration_windows_test.go` (тег `windows && integration`)
  и скрипт `tools/lab/netchange-windows.ps1`. Запуск на одноразовой Windows VM/стенде с
  админом и двумя активными физическими адаптерами:
  ```
  $env:BM_NETCHANGE_LAB='1'
  go test -tags integration -run 'TestNetChangeLabWiFiEthernet' -v -timeout 10m ./cmd/bypass-manager
  $env:BM_NETCHANGE_ADDRESS='1'   # временный 192.0.2.254/32 на интерфейсе стенда
  go test -tags integration -run 'TestNetChangeLabNewAddressSameInterface' -v ./cmd/bypass-manager
  $env:BM_NETCHANGE_SLEEP='1'     # реальный сон S3/S4
  go test -tags integration -run 'TestNetChangeLabSleepWake' -v -timeout 8m ./cmd/bypass-manager
  # или: pwsh -File tools/lab/netchange-windows.ps1 -Mode switch -AllowNetworkChange
  ```
  Локально НЕ запускались (не PASS): нет прав администратора и второго физического
  адаптера с маршрутом по умолчанию; сон на рабочей машине недопустим.
- **BLOCKED (реальный сон и реальная смена Wi-Fi→Ethernet на этой машине):** одна
  активная сетевая карта (Ethernet, `ifIndex=15`), процесс без прав администратора
  (`IsInRole(Administrator)=False`), нет одноразовой Windows VM/Linux netns под рукой;
  реальный сон прервал бы сессию на рабочей машине. Симуляция и реальный сон проверяются
  раздельно: симуляция — PASS (выше), реальный сон — WILL RUN на VM, не PASS.
- **BLOCKED (локально `-race`):** нет gcc/cgo; код писался race-safe (поля сессии под
  `mu`, `netGen` atomic; `qualityMu`/`sampleMu`/`alt.mu`/`nr.mu`; `networkReviewMu`
  сериализует пересмотр), `-race` — только в Linux CI.
- **Осталось:** прогнать `TestNetChangeLab*` на одноразовой Windows VM (Wi-Fi→Ethernet
  метриками, новый адрес, реальный сон) и Linux netns CI (netlink-события + смена
  интерфейса) — после пуша; проверить пересборку реального движка при смене сети под
  нагрузкой (сейчас покрыта логика пересборки/подтверждения пути и данных, но не живой
  Xray/sing-box с реальным Wi-Fi→Ethernet).

### CI 8e0ac90: падения §5 и исправления (22.12.2026, рабочие правки без коммита)

HEAD `8e0ac90` запушен; push/PR-джобы зелёные, кроме двух: Go CI push (run
`51092665480`, ubuntu, job «Тесты ядра и интеграции») и opt-in split job
(run `51092720525`, Windows Wintun live).

1. **FAIL Go CI: `TestQualityTestRedirectAndStatuses`** (`internal/daemon`,
   `TempDir RemoveAll cleanup: unlinkat ...: directory not empty`).
   Причина: `runQualityTest` публиковал терминальное состояние задачи
   (`done`/`failed`/`cancelled`) под `m.mu`, отпускал мьютекс и только потом
   вызывал `m.persistBudget()` — запись `quality_budget.json` в data-dir шла
   ПОСЛЕ того, как `status` уже отдавал завершение. Тест/вызывающий считал
   задачу завершённой, `t.TempDir` удалял каталог, а фоновая горутина ещё
   писала файл → гонка очистки. Это не §5-горутина, а латентная гонка
   публикации статуса и записи бюджета, проявившаяся на CI.
   Исправление (`internal/daemon/quality_test_rpc.go`): бюджет фиксируется
   на диске (`persistBudgetFile` под `persistMu`) ДО публикации
   терминального состояния, `m.mu` удерживается на время записи — статус и
   файл становятся видимыми согласованно; ошибка записи по-прежнему не
   отменяет измерение.
   Детерминированный тест: `TestQualityTestTerminalStateAfterBudgetPersist`
   (держит `persistMu`, проверяет, что `status` не отдаёт терминальное
   состояние до записи файла, и что файл существует сразу после).
   Локально: PASS, `-count=30` (и `TestQualityTestRedirectAndStatuses`
   вместе с ним), полный `go test -count=1 ./internal/daemon` — ok (50 с).

2. **FAIL opt-in split job `51092720525`: `TestWindowsSplitLab`** — оба
   движка (sing-box, xray) упали на первом `start("original")`:
   `bypass-ctl: connection.start: исполнитель не подтвердил запуск`
   (exit 5). Журнал стенда: движок стартовал, VPN-выход `203.0.113.21:80`
   запрашивался (`launchRun`/`waitPathWith` прошёл), но `health()` вернул
   `Running=false` (watch → reviewNetwork → recoverNetwork → старый run
   остановлен).
   Причина: `windowsNetInfo` хранил только последний удачный PowerShell-снимок
   (`lastPS`), а резервный снимок возвращался как есть. В цепочке
   fallback→PowerShell (первый снимок при старте был резервным: PowerShell
   не ответил/не разобрался, затем событие ОС `NotifyAddrChange` →
   debounce → повторный снимок уже из PowerShell) ключ того же физического
   подключения менялся, потому что источники описывают его разными полями
   (fallback без IPv6/DNS/метрики). `reviewNetwork` видел смену ключа →
   `recoverNetwork` останавливал только что запущенный run → `Running=false`
   → `confirmSessionExecutor` отдавал «исполнитель не подтвердил запуск».
   Прежний фикс закрывал только PS→fallback.
   Исправление (`cmd/bypass-manager/netinfo_windows.go`): хранится последний
   принятый снимок ЛЮБОГО источника (`lastSnap`) и признак источника
   (`lastFromPS`); снимок другого источника сравнивается
   `samePhysicalConnection` (IPv4 default route: шлюз, ifIndex/имя; адреса v4;
   MAC) — то же физическое подключение → возвращается прежний снимок
   (ключ/epoch/оценки/движок не трогаются), другое подключение → новый
   снимок становится последним. Снимок того же источника (PowerShell→
   PowerShell) всегда обновляет `lastSnap` — реальная смена (DNS/IPv6/шлюз)
   обнаруживается. Резервный снимок и SSID получают собственный короткий
   контекст (3 с/2 с), чтобы таймаут PowerShell не оставлял fallback без
   маршрута/шлюза (иначе `samePhysicalConnection` не мог бы его сопоставить).
   Ключ `StableKey` не зависит от собственного TUN: `buildNetworkSnapshot`
   и `NetworkSnapshot.Key/bestRoute` отбрасывают `bypass-tun-*` (маршруты,
   адреса, DNS, интерфейс), а снимок в `startExternal` берётся после
   `launchRun`; резервный снимок также исключает `bypass-tun-*`.
   Тесты (`cmd/bypass-manager/netinfo_windows_test.go`):
   `TestWindowsNetInfoFallbackKeepsKey` расширен сценариями fallback→PS
   (тот же ключ/снимок) и реальной смены при PS; новый
   `TestWindowsNetInfoFallbackToPSExternalNoRebuild` — на уровне внешнего
   наблюдателя: fallback→PS на том же подключении не даёт пересборки,
   epoch/события не растут, реальная смена (другой шлюз) → пересборка.
   Локально: PASS, `-count=5`.
   Диагностика стенда (`tests/integration/split_windows_lab_test.go`):
   `labStartSession` при отказе `start` печатает ответ bypass-ctl и
   безопасный срез `status`/`health.executor`/`state` демона (без изменения
   production-контракта).

3. **Локальные проверки исправлений (22.12.2026, Windows amd64, Go 1.27.4):**
   `gofmt` — чисто; `go build ./...`, `GOOS=windows|linux|darwin go build ./...` — ok;
   `go vet -tags 'integration components' ./...` — exit 0;
   `go test -count=1 ./internal/daemon` — ok (50.077 с);
   `go test -count=3 -run 'Network|Quality|Rank|V[345]|NodeRouter|Adaptive' ./internal/daemon` — ok (38.710 с);
   `go test -count=1 ./cmd/bypass-manager ./internal/domain/routing ./internal/domain/quality` — ok;
   `GOOS=windows go test -c -tags 'integration components' ./tests/integration` — ok;
   `GOOS=linux go test -c -tags components ./cmd/bypass-manager` — ok;
   `go run ./cmd/devcheck arch` — pass (рёбер 238, нарушений 0); `naming` — pass;
   `git diff --check` — exit 0.
   **Не проверено локально:** повторный живой прогон opt-in split lab и Go CI
   на GitHub (нужен пуш/одноразовая Windows VM с админом); `-race` локально
   недоступен (нет gcc/cgo) — только Linux CI.

## §6. Нагрузка и длительная работа — 22.12.2026

Подробный отчёт: [section6-load-long.md](section6-load-long.md). Артефакты прогонов —
в `%TEMP%\opencode` (`bm-load-s6-{idle,mixed,long}[-repeat].json/.md`, логи, `bm-s6-steady-summary.txt`),
в репозиторий JSON не кладётся.

### Что сделано

- `tools/lab/bench`: новые варианты **F** (existing_proxy, автоматический режим: flowproxy +
  реальная `AdaptiveSession.PlanFlow`, automation automatic, `default_path=proxy`) и **G**
  (тот же путь, ручной режим: automation manual, активные пробы запрещены). Выход proxy —
  **отдельный процесс реального движка** xray/sing-box на свободном loopback-порту (SOCKS5 с
  логином/паролем), с проверкой реального обмена до замера. Клиент-генератор запускается без
  proxy-переменных окружения и ходит только на явный локальный SOCKS.
- Сценарий **`mixed`** (§6): смешанный TCP (10 соединений/с × 16 КиБ) + UDP (60 датаграмм/с ×
  256 Б) одновременно.
- Флаги: `-steady` (idle 600 с, mixed 900 с, long 3600 с), `-long-dur`, `-rest` (60 с),
  `-sample` (5 с), `-engine xray|sing-box|auto`, `-engine-bin`. Значения по умолчанию и
  сценарии/тракты A/B/C/D/E не изменены (`mixed` только с F/G; `long` с `-long`/`-steady`);
  единственная общая правка в их пути — очистка proxy-переменных окружения генератора в
  `runGenProc` (`filterProxyEnv`), на поведение A/B/C/D/E не влияет (A ходит напрямую,
  B/C/D/E — на явный SOCKS-адрес; proxy-переменные не использовались).
- Сэмплинг раз в 5 с через `internal/labstat` (PID-независимо): ядро (process CPU в долях
  ядра, RSS, heap HeapAlloc/HeapSys/Sys, goroutines, handles, OS threads, flows/active/keys,
  пробы/служебные байты), helper (echo-приёмник стенда), движок (xray/sing-box). Потоки —
  `NtGetNextThread` (~0,01 мс/процесс) вместо Toolhelp-снимка всех потоков (~40 мс, который
  сам давал ~20 п.п. CPU в «простое»; заменено до длинных замеров).
- Задержка решения: `DCollector.Decide` измеряет длительность `PlanFlow`+фильтра → p50/p95/p99
  (мс); задержки генератора — TCP-соединение/UDP RTT.
- Окна покоя одинаковой длины (60 с) до и после нагрузки; рост >10% при значимой абсолютной
  дельте (полы: RSS 1 МиБ, handles 8, threads/goroutines 2) → «нет»; зависшие потоки/аренда в
  покое или после Close → FAIL. Бюджеты: ориентиры GO-PLAN (CPU простоя ≤0,1 п.п., RSS ≤15 МиБ
  — гипотезы для daemon, применены к процессу стенда с подписью), лимит проб
  `automation.Budget` (balanced 10 МиБ/час), manual — 0 проб/0 байт.
- Unit-тесты F (`tools/lab/bench/f_test.go`, 12 тестов: включая ограничение F/G только
  idle/mixed/long, genErrors, пустые/перекрывающиеся окна покоя, output движка после done) +
  `internal/labstat` (TestReadSelf, TestReadMany, TestCountThreadHandlesClosesOnce,
  TestCountThreadHandlesEmptyAndFailure); A/B/C/D/E-тесты не менялись и проходят.
- Ограничения запуска: F/G допустимы только со сценариями idle/mixed/long (browser/game/video/
  bulk/massConnect/throttle и `all` с ними отклоняются валидацией; `all` с F/G = idle,mixed
  (+long с `-long`/`-steady`)); смешивание F/G с D или E запрещено. Ошибка запуска генератора
  (`genErrors`) входит в суммарные ошибки обмена и в отдельную проверку «генератор без ошибок
  запуска». D использует `rc.duration` (учитывает `-long-dur`/`-steady`, как EffectiveSec).
  `runGenProc` очищает proxy-переменные окружения генератора и для A/B/C/D/E (на поведение не
  влияет).
- **WILL RUN для реальных split/full**: `tests/integration/section6_tun_steady_windows_test.go`,
  `TestSection6TunSteady` (тег `windows && integration && components`, `BM_SECTION6_TUN=1`,
  `BM_SECTION6_PRESET=steady`, `BM_COMPONENTS`, modes split/full, engines xray/sing-box) — те же
  сценарии idle/mixed/long, seed 20261221, сэмплинг 5 с по PID daemon/helper/движок/TUN-мост,
  окна и пороги >10%. **Нагрузка §6-TUN не идентична стендовой `mixed`**: TCP — те же 10/с, но
  короткие HTTP GET к цели стенда `203.0.113.20` (ответ-маркер `BM-LAB-VPN`, без 16 КиБ тела);
  UDP — 50/с (интервал 20 мс) короткими нумерованными пакетами `BM-S6-<n>` вместо 60/с × 256 Б;
  совпадают seed, сэмплинг, окна покоя, роли и пороги. Локально скомпилирован, **не запускался**
  (BLOCKED: нет прав администратора, Wintun/TUN и смена маршрутов основной машины недопустимы).
  Готовность TUN mode-aware (`labWaitTunForMode`): split — `bypass-tun-<4hex>` + IPv4 198.18.0.1
  и IPv6 fdfe:dcba:9876::1; full — `bypass-tun-<hex>` (Windows: 12 hex) + только IPv4
  198.18.0.1/30 (FullBridgeConfig), без split-IPv6; после остановки — общая проверка отсутствия
  адаптеров. Pure-тест `TestLabTunModeMatch` (без админа/TUN) проверяет соответствие имён и
  адресов режимам.

### Прогоны и факты (Windows 11 10.0.26300 amd64, 16 лог. ядер, Go 1.27.4, без админа, seed 20261221, xray 26.11.9)

| Прогон | Команда (флаги) | Факт. длительность | EXIT | Итог проверок |
|---|---|---:|---:|---|
| idle F+G | `-variants F,G -scenarios idle -steady -warmup 10s -rest 60s -sample 5s -engine xray -repeats 1` | F 600,000 с; G 600,000 с (процесс 1220,3 с) | 0 | **22/22 PASS** у F и у G |
| mixed F+G | `-variants F,G -scenarios mixed -steady -warmup 60s -rest 60s -sample 5s -engine xray -repeats 1` | нагрузка 900,000 с ×2; замер 1020,9 с ×2 (процесс 2164,0 с) | 0 | F **16 да / 3 нет**; G **17 да / 2 нет** |
| long F | `-variants F -scenarios long -long -long-dur 3600s -warmup 60s -rest 60s -sample 5s -engine xray -repeats 1` | окно 3600,0 с: 56 порций (55×60 с + 25 с) = активная нагрузка 3325,0 с + 55 пауз ×5 с = 275 с; замер 3749,0 с (процесс 3810,2 с) | 0 | **16 да / 3 нет** |
| mixed/F повтор | те же флаги, что mixed F | нагрузка 900,0 с; замер 1020,9 с (процесс 1082,1 с) | 0 | **14 да / 5 нет** (handles/threads ядра, helper, handles движка) |

Ключевые числа:

- **idle** (10 мин): CPU ядра F 0,0026 п.п. / G 0,0000 (бюджет 0,1 — PASS); RSS медиана окна
  «конец» F 12,47 / G 9,02 МиБ (≤15 — PASS; пик 15,41/14,16); goroutines 8/6; handles 178/190;
  threads 13/14; helper (echo) и движок xray в простое — CPU 0, RSS движка ~22,6 МиБ;
  пробы/служебные байты 0; tracker keys 0; flows/active 0; Released да. Рост начала→конца
  отрицательный/нулевой (RSS −16%..−52%).
- **mixed** (15 мин, 9000 TCP + 54000 UDP, 0 ошибок, 161,28 МБ, 179 200 Б/с): решения PlanFlow
  F 9001 (9000 TCP/1 UDP), G 9001 — все primary=proxy, reason=default_path; задержка решения
  p50/p95/p99 F 0,0196/0,0269/0,0347 мс, G 0,0193/0,0240/0,0279 мс; задержка генератора
  F 0,260/1,595/1,788, G 0,252/1,612/1,784 мс; пробы 0/0 байт (бюджет 10 485 760); tracker keys 5;
  Released да. **FAIL роста**: F — ядро RSS 18,70→22,09 МиБ (+18,1%), handles 234→280 (+19,7%),
  threads 19→24 (+26,3%); G — ядро RSS 18,40→20,59 (+11,9%), движок RSS 27,62→30,79 (+11,5%).
- **long** (окно 60 мин = активная нагрузка 3325 с: 56 порций mixed — 55×60 с + 25 с, 55 пауз
  ×5 с = 275 с; 33 250 TCP = 10/с × 3325 с + 199 500 UDP = 60/с × 3325 с, 0 ошибок, 595,84 МБ,
  165 511 Б/с): решения 33 306
  (33 250 TCP/56 UDP), все proxy/default_path; задержка решения p50/p95/p99 0,0221/0,0327/0,0475 мс;
  генератор 0,370/1,911/2,405 мс; пробы 0; keys 5; flows/active 0; Released да. **FAIL роста**:
  ядро RSS 18,94→23,06 МиБ (+21,8%), handles 242→281 (+16,1%), threads 20→24 (+20,0%); helper и
  движок — RSS/прочие проверки «да».
- **Повтор mixed/F** (20:46:15→21:04:17, 1082,1 с, EXIT 0, `bm-load-s6-mixed-F-repeat.json/.md`):
  9000 TCP+54000 UDP, 0 ошибок, решения 9001 (все proxy), p50/p95/p99 решения
  0,0229/0,0325/0,0417 мс, генератора 0,397/1,941/2,414 мс, CPU ядра 2,9156 п.п., пробы 0,
  Released да; **14 «да» / 5 «нет»**: ядро handles 234→279 (+19,2%), threads 19→24 (+26,3%),
  helper handles 181→207 (+14,4%), helper threads 13→16 (+23,1%), движок handles 214→240
  (+12,1%); RSS ядра в повторе 18,53→17,23 МиБ (−7,0%) — порог не сработал.
- **Анализ повтора >10%**: **формальный FAIL роста** между окнами покоя; **зависшей
  аренды/потоков нет** (flows/active=0 в покое и после Close, Released да). Для xray (F/G)
  handles ядра выходят на плато 307 за 4–10 мин (mixed) и остаются 307–308 до 60-й минуты;
  threads 24, после Close горутины 1; end-state окна покоя за 15 мин (оба прогона) и 60 мин:
  handles 280/279/281, threads 24/24/24, RSS 22,09 (первый mixed) vs 23,06 (long) МиБ, в
  повторе RSS 17,23 МиБ. Повтор подтвердил воспроизводимость регрессии handles/threads (+45
  handles/+5 threads ядра, +26/+3 helper, +26 handles движка) и нестабильность RSS-порога
  (GC-пила: +18,1%, +11,9%, +21,8%, −7,0%). **RSS/heap не доказаны**: один 60-минутный прогон,
  медиана HeapAlloc в окне покоя long ≈10,8 МиБ против 4,94/5,30 у mixed/F,G, live-heap после
  GC не снимался, RSS конца 23,06 против 22,09 МиБ — нужны повтор ≥60 мин и live-heap/профиль.
  На sing-box и ручной G-движок вывод о плато не обобщается. Подгонки/оптимизации под порог
  не было.
- Второй движок: sing-box 1.14.9 — короткий mixed smoke (`bm-s6-quick-singbox.json`, 18 с):
  механика/трафик PASS — 181 решение (180 TCP/1 UDP), 0 ошибок, задержка решения p50/p95/p99
  0,0203/0,0295/0,0409 мс, генератор 0,298/1,790/2,136 мс; но **growth 14/19 FAIL на коротком
  scale** (5 «нет»: ядро handles 203→243 +19,7%, threads 17→21 +23,5%, helper RSS 11,38→15,58
  МиБ +36,9%, helper handles 127→165 +29,9%, helper threads 7→12 +71,4%). Длинных прогонов с
  sing-box не было; на sing-box выводы о плато xray не обобщаются.
- Проверки стенда: `gofmt` чисто, `go build ./...` ok, `go vet -tags lab ./tools/lab/bench` ok,
  `go test -tags lab ./tools/lab/bench -count=1` ok (A/B/C/D/E + новые F-тесты),
  `go test ./internal/labstat` ok, `go vet -tags 'integration components' ./...` ok,
  `GOOS=windows go test -c -tags 'integration components' ./tests/integration` ok,
  `git diff --check` exit 0. Во время длинных прогонов сборки/тесты/`-race` не запускались.

### Статусы §6

- **PASS (локально, loopback, реальный движок xray):** 10-минутный простой F и G (22/22),
  механика existing_proxy в ручном и автоматическом режимах (9001/9001 решений proxy, 0 ошибок,
  клиент без proxy-переменных), сэмплинг раз в 5 с по ядру/helper/движку, p50/p95/p99 задержки
  решения, отсутствие зависшей аренды/потоков в покое и после Close, освобождение ресурсов,
  бюджеты простоя (CPU ≤0,1 п.п., RSS ≤15 МиБ) и проб (0 байт ≤ 10 МиБ), `long` с окном
  сессии 3600 с (активная нагрузка 3325 с: 56 порций) по длительности и трафику.
- **Механика/трафик sing-box (короткий mixed 18 с): PASS; growth 14/19 FAIL на коротком
  scale** (5 «нет» — см. выше); длинных прогонов с sing-box нет, в PASS-блок он не входит.
- **FAIL (повторяемая регрессия >10% между окнами покоя):** handles/threads — повторяются
  в mixed/F (оба прогона), mixed/G (частично), long/F (ядро) и в повторе mixed/F
  (ядро/helper/движок); RSS ядра — в 3 из 4 длинных замеров (mixed/F, mixed/G, long/F) и НЕ
  воспроизвёлся в повторе mixed/F (−7%), т.е. RSS-порог ловит GC-пилу; движок RSS в mixed/F
  при повторе −42% (для mixed/G повтор не делался, +11,5% не перепроверялся). Формальный FAIL
  роста; зависшей аренды/потоков нет; для xray F/G handles/threads — ограниченный выход в
  плато (307–308/24 под нагрузкой, 279–281/24 в покое), end-state 15 мин ≈ 60 мин; **RSS/heap
  не доказаны**: один 60-мин прогон, медиана HeapAlloc в покое long ≈10,8 МиБ против 4,94/5,30
  у mixed/F,G, live-heap после GC не снимался, RSS конца 23,06 против 22,09 МиБ — нужен повтор
  ≥60 мин и live-heap/профиль. Абсолютные значения и ряды — выше и в section6-load-long.md.
- **BLOCKED локально + WILL RUN (реальные split/full с Wintun/TUN):**
  `TestSection6TunSteady` написан и компилируется; локально не запускался — нет прав
  администратора (`IsInRole(Administrator)=False`), TUN/Wintun и изменение маршрутов основной
  машины недопустимы. Запуск — на одноразовой Windows VM с админом
  (`BM_SECTION6_TUN=1 BM_COMPONENTS=... BM_SECTION6_PRESET=steady`). Реальные split/full не
  заявляются как PASS; симуляция за них не выдавалась.
- **SKIP/не проверено:** длинные прогоны с sing-box; long 60 мин в ручном G; реальные внешние
  цели/поле РФ; Linux-ветки §6; `-race` локально (нет gcc/cgo); `gcCount` в F-замерах не
  заполнялся (heap оценивался по HeapAlloc сэмплов).

## §7. Адаптер совместимости UDP ASSOCIATE и Engine Capabilities — 23.12.2026

HEAD `4291a99` (реализация — `f8d94ac`, снятие SKIP для xray в split-lab — `4291a99`):
ограничение Xray 26.11.9 (п. 6 «Ограничений» выше) обойдено в продукте и не
является открытым ограничением.

### Что сделано

- `internal/component/flowproxy/adapter.go` — прозрачный адаптер совместимости
  в процессе демона: SOCKS5-сервер без аутентификации на `127.0.0.1:0`
  (порт выдаёт ОС). TUN-мост sing-box → loopback SOCKS5-адаптер → socks-inbound
  Xray; пробы пути/health по-прежнему идут на порт Xray (`listen`), а мост
  получает порт адаптера (`udp_adapter_port`). Для TCP CONNECT адаптер
  проксирует через noauth-вход Xray; для UDP ASSOCIATE сам открывает
  ассоциацию к Xray с DST `0.0.0.0:0` (`upstream_associate.go`) и гоняет
  датаграммы клиента дословно с заголовками ATYP 1/3/4 (настоящий IPv6-адрес
  назначения сохраняется), FRAG≠0/битые/короткие/oversize/чужие источники
  отбрасываются со счётчиками; лимит 64 ассоциаций, idle 120 с, закрытие
  control завершает ассоциацию. Маршрутизация остаётся на стороне Xray.
- `internal/component/capabilities.go` — Engine Capabilities: Transport
  (`socks`/`tun_host`/`tun_split`/`tun_full`), Capability
  (`tcp_v4`/`udp_v4`/`socks_udp_v6`/`tun_udp_v6_bridge`), SupportState
  (`supported`/`compatibility`/`unsupported`/`unknown`), запись
  `CapabilityRecord`, встроенная таблица и `Evaluate`/`NeedsUDPCompatibilityAdapter`.
  xray 26.11.9 (windows/linux) для `tun_host`/`tun_split`/`tun_full` +
  `tun_udp_v6_bridge` = `compatibility`, sing-box 1.14.9 = `supported`
  (socks-возможности обоих движков — `supported`, остальное — `unknown`).
  `supported` → адаптер не нужен, `compatibility`/`unknown` → включается,
  `unsupported` → адаптер не поможет. Overrides —
  `<data-dir>/engine-capabilities.json`, учитываются только записи
  `source=selfcheck` с совпадением всех ключей (самый свежий `checked_at`;
  нулевой `checked_at` игнорируется). Версии закреплены рядом с SHA-256 в
  `internal/component/process.go` (`EngineVersion`).
- `cmd/bypass-manager/external.go`, `internal/daemon/executor.go` — адаптер
  включается только для `engine=="xray"` в TUN-транспорте, когда capabilities
  требуют адаптер; `health.executor` отдаёт `engine_version`, `udp_transport`,
  `udp_adapter_port` (у sing-box адаптера нет — поля порта нет). Лог:
  `udp adapter: engine=... transport=... state=... listen=127.0.0.1:<p> upstream=...`.

### Opt-in CI run 51254307372 (23.12.2026, head 4291a99)

Workflow **Windows Wintun live** (`workflow_dispatch`), run
<https://github.com/Blazeeers/bypass-manager/actions/runs/51254307372>,
создан 23.12.2026 05:14 UTC, завершён 05:21 UTC, conclusion `success`.
Jobs `linux` (id `158320931972`), `driver` (id `158320932380`) и
`split` (id `158320932389`) — `success`; `lowrate`/`resource-sample` —
`skipped`. Артефакт локально: `%TEMP%\opencode\split-art-51254307372\go-test.log`
(`test_exit=0`, `snapshot_diff=[]`, `diff_after_restore=[]`).

Дословные строки job `split` (`TestWindowsSplitLab`, 343.33s; подтесты
`sing-box` 159.78s, `xray` 167.40s):

```
--- PASS: TestWindowsSplitLab (343.33s)
    --- PASS: TestWindowsSplitLab/sing-box (159.78s)
    --- PASS: TestWindowsSplitLab/xray (167.40s)
PASS xray original capture alive: tun=bypass-tun-c9e9 executor=map[engine:xray engine_version:26.11.9 ... listen:127.0.0.1:53763 ... tun:true udp_adapter_port:53764 udp_transport:tun_split]
PASS xray UDP TUN IPv6 VPN: warm-up 1 + серия 3 нумерованных пакетов, payload=точно, без дублей, exit=vpn
PASS xray UDP TUN IPv6 block: ответа нет и записи на выходах
PASS xray UDP TUN IPv4 VPN: 5 нумерованных пакетов, payload=точно, exit=vpn, target=203.0.113.20:19120, direct-udp без изменений
PASS xray UDP TUN IPv4 block: 203.0.113.22:19122 не получил ответа и записи на выходах
PASS sing-box original capture alive: tun=bypass-tun-5205 executor=map[engine:sing-box engine_version:1.14.9 ... listen:127.0.0.1:60834 ... tun:true udp_transport:tun_split]
PASS sing-box UDP TUN IPv4 VPN: 5 нумерованных пакетов, payload=точно, exit=vpn, target=203.0.113.20:19120, direct-udp без изменений
PASS sing-box UDP TUN IPv4 block: 203.0.113.22:19122 не получил ответа и записи на выходах
PASS sing-box UDP TUN IPv6 VPN: warm-up 1 + серия 3 нумерованных пакетов, payload=точно, без дублей, exit=vpn
PASS sing-box UDP TUN IPv6 block: ответа нет и записи на выходах
PASS xray 20 start/stop cycles: host snapshot (adapters/routes/ipinterfaces/DNS/processes) matches baseline after every cycle
PASS sing-box 20 start/stop cycles: host snapshot (adapters/routes/ipinterfaces/DNS/processes) matches baseline after every cycle
PASS Windows tun_split lab: sing-box+xray, A/B direct<->VPN swap, forced VPN/no fallback, helper/engine stop, profile change, 20 cycles each
```

Итог: xray 26.11.9 в `tun_split` получил отдельный порт адаптера `53764`
(порт Xray `listen=127.0.0.1:53763`), IPv6 UDP VPN/block и IPv4 UDP
VPN/block через TUN прошли; sing-box 1.14.9 работает без адаптера
(`udp_adapter_port` отсутствует), IPv4/IPv6 UDP VPN/block также PASS;
20 циклов start/stop на движок — снимки ОС совпадают с baseline.

Push-triggered проверки на `4291a99`: Go CI (push 51254308387, PR
51254317059) — `success`; Process tests (push 51254308223, PR 51254316987) —
`success`; Windows Wintun live push (51254308366) — `success`.

### Замеры адаптера (этап 7, 23.12.2026, Windows loopback)

Замеры coder/tester на этой машине (Windows 11, AMD Ryzen 7 3700X, Go
1.27.4, loopback, без реального TUN; числа — диапазон нескольких прогонов):

- `BenchmarkAdapterUDP` против `BenchmarkDirectSocksUDP`
  (`go test -bench 'Adapter|DirectSocksUDP' -benchmem -run '^$' ./internal/component/flowproxy`):
  адаптер **71 470–87 319 ns/op, 156 B/op, 6 allocs/op**; прямой SOCKS5-UDP
  **23 847–26 257 ns/op, 52 B/op, 2 allocs/op**.
- `TestAdapterLoad`: 64 ассоциации × 2000 датаграмм = **128 000**, `lost=0`,
  `bad=0`, p50 ≈ 999 µs, p99 ≈ 2.00 ms, max ≈ 17 ms, длительность 1.36–1.44 с.
- Это loopback-замеры на этой машине, не пропускная способность реальной
  сети; `-race` локально недоступен (нет gcc, `CGO_ENABLED=0`).

### Изолированный IPv6-direct стенд

`tests/integration/udp6_direct_lab_test.go` (`TestUDP6DirectLab`, теги
`integration && components`, гейт `BM_UDP6_LAB=1`): реальный Xray 26.11.9 из
`BM_COMPONENTS`, socks-inbound noauth `udp:true` на `127.0.0.1`, outbounds
`direct` (freedom) и `block` (blackhole), routing `[::1] → direct`,
`2001:db8::22 → block`; клиент SOCKS5 → адаптер с ASSOCIATE DST `[::1]:<echo>`
(как sing-box) и датаграммой ATYP=4 на `[::1]:<echo>`. Прогон 23.12.2026:
**PASS 1.64s** — `[::1]` direct echo ровно 1 запись, block `2001:db8::22` —
тишина и 0 записей, IPv4 direct — ok (без TUN, только loopback-сокеты).

### Остаточные замечания

- Сам Xray 26.11.9 не исправлен; обход — адаптер совместимости, включаемый
  по Engine Capabilities для xray в TUN-транспортах.
- IPv6 direct через TUN в split-стенде Windows по-прежнему не проверяется
  (нет управляемого IPv6 direct-ответчика через TUN); direct IPv6 проверен
  изолированным стендом выше.
- Замеры адаптера — loopback и без `-race` (локально нет gcc/cgo).
