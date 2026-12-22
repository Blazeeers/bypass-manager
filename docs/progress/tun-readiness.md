# TUN readiness — журнал готовности (§1, §2 и далее)

Дата: 22.12.2026. Ветка: `Go-migration`, HEAD `2b2a7ca3c68fcb76f08147f25624eede3d0ba84f`.
Правки §2 (Windows tun_split стенд) — в рабочем дереве, не закоммичены.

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
| §2 | Windows `tun_split` (Wintun) live-стенд: реальный исполнитель через обычный контракт и штатный helper, два движка, правила целей A/B direct↔VPN, принудительный VPN и запрет fallback, локальный direct-ответчик с журналом, остановка helper и движка, смена профиля, 20 циклов; белый список служб elevated-helper (`bypass-manager`); отдельно — драйвер Wintun и два host-маршрута | `TestWindowsSplitLab` (`windows && integration && components`, `BM_SPLIT_LAB=1`), `tools/lab/live-wintun-split.ps1`, job `split` (только `workflow_dispatch`, input `run_split_lab=true`); unit: `internal/helper` (строгая схема + `TestServiceAllowlist`/`TestExecuteRejectsForeignSchema`), `internal/platform/windows` (UAC/делегирование), `TestSystemElevatedTrigger` (зеркальный белый список служб/TUN-имён); отдельно driver job: `live-wintun.ps1` + `TestExternalComponents/WindowsTUN` | снимки Get-NetAdapter/Get-NetRoute/Get-NetIPInterface/Get-DnsClientServerAddress до/после; после каждого цикла состояние совпадает с baseline; helper не принимает произвольные команды/поля/конфиг и службы ОС (`mpssvc`, `Dnscache` и др.) — только `bypass-manager`; нет компонента/занято имя — отказ до захвата; журнал стенда фиксирует фактический выход A/B (VPN-выход и direct-ответчик); loopback relay доступен; UAC отказ даёт типизированную ошибку | unit/compile PASS: `go test ./internal/helper ./internal/platform/windows ./cmd/bypass-manager` ok, `go test ./internal/daemon` ok (48.951s), `go test -c -tags "integration components" ./tests/integration` ok, `go vet -tags "integration components" ./...` ok, PS-синтаксис ok в pwsh 7 и 5.1, исполнение требует pwsh 7 (`#requires -Version 7.0`), реальный `helper` отвергает `service_start mpssvc`/`service_stop Dnscache`; live-стенд `TestWindowsSplitLab` в этом сеансе НЕ запускался (локально нет прав администратора). Драйвер/два маршрута в CI (2b2a7ca, run 51047842043, job driver) PASS: `PASS Wintun: create, session, adapter visible after reply, remove`, `--- PASS: TestExternalComponents/WindowsTUN (4.22s)`, `PASS default routes preserved; test routes removed` | Windows локально (unit/compile) / windows-2022 opt-in job `split` | PASS (unit/compile), WILL RUN CI (live E2E), BLOCKED локально | локально процесс без прав администратора (`IsInRole(Administrator)=False`), UAC-запуск helper не управляется неинтерактивно; live split-стенд ещё не выполнялся в CI |
| §3 | Windows split TUN live-стенд (UDP/игровые регрессии, §3) | — | — | не запускалось | Windows VM | BLOCKED | нет Windows VM с админом локально; опора — стенд §2 и Linux-тесты |
| §4 | Linux split/full netns на локальной машине | — | — | невозможно | локальная машина | BLOCKED | локально Windows, нет Linux/TUN локально |
| §5 | Проверка на реальной сети из РФ | — | — | невозможно | — | BLOCKED | нет доступа из РФ |
| §6 | Остальные пункты §6 плана | — | — | не выполнялись | — | BLOCKED | нет Linux/TUN локально и Windows VM |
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

## §2. Windows tun_split: что добавлено и как запускать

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
    Wintun-адаптер `bypass-tun-conflict` занят → split-мост получает отказ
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

Не выполнялось (WILL RUN/BLOCKED): `TestWindowsSplitLab` в opt-in job `split`,
Windows VM-стенды §2/§3, проверка из РФ.
