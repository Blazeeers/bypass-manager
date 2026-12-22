# TUN readiness — журнал готовности (§1 и далее)

Дата: 22.12.2026. Ветка: `Go-migration`, HEAD `3646d55`. Документ описывает
незакоммиченную правку §1 в рабочем дереве; факты ниже — только то, что реально
проверено локально (Windows) или ожидает прогона в ubuntu CI.

Статусы:

- **PASS** — проверено локально командой, вывод есть в разделе «Проверки».
- **WILL RUN** — тест/сценарий написан, но локально не запускался: нужен
  Linux/TUN, прогон в CI (`ubuntu-latest`, `tools/lab/linux-guard.sh`) ещё не
  выполнялся.
- **BLOCKED** — проверить нельзя по указанной причине.
- **ОГРАНИЧЕНИЕ** — поведение осознанно не реализовано и описано в «Ограничениях».

## §0. Таблица

| ID | Исходное поведение | Тест | Ожидаемый результат | Факт | Среда | Статус | Причина |
| --- | --- | --- | --- | --- | --- | --- | --- |
| §1.0 | `linuxBridgeSpec` передаёт `mode/dir/registry/name/iface/managed/leased`; `net.Interface.Index` не передаётся — интерфейс ищется по имени (`net.InterfaceByName`) | чтение `cmd/bypass-manager/tunnel_linux.go`, `TestLinuxFullBridgeConfig` | контракт общий для full и split; имя TUN — отдельное поле `name` | unit PASS | Windows локально | PASS | живой netns проверяет имя в CI (WILL RUN) |
| §1.1 | Linux full bridge: TUN `bypass-tun-<4hex>`, `198.18.0.0/30`, mtu 1400, gvisor, `auto_route`, `route_exclude_address=[127.0.0.0/8, 198.18.0.0/30]`, SOCKS на `127.0.0.1:port`, IPv4-only | `TestLinuxFullBridgeConfig` | только loopback и подсеть моста исключены; приватные сети/DNS/адрес сервера не исключены; IPv6 адресов нет | unit PASS | Windows локально | PASS | — |
| §1.2 | Preflight: non-root, нет `/dev/net/tun`, включён IPv6, нет iface, занято имя моста, занят `198.18.0.1` — отказ `capability_missing` до изменения сети | `TestLinuxFullPreflightRefusals`, live-подтесты `TestFullTunnelIsolated` | отказы без маршрутов/TUN и без утечки | unit PASS; live WILL RUN | Windows локально / ubuntu CI | PASS (unit), WILL RUN (live) | локально нет Linux/TUN |
| §1.3 | Реальный трафик через мост: TCP/UDP/DNS через мост, DNS re-resolution, недоступный VPN-выход не даёт direct-утечки, IPv6-egress закрыт | `TestFullTunnelIsolated` (`TestFullTunnelIsolated` в двух netns) | TCP/UDP/DNS — `PROXIED`, direct-счётчики 0; при down proxy трафик не уходит напрямую | не запускалось | ubuntu CI (`linux-guard.sh`) | WILL RUN | локально Windows, нет Linux/TUN |
| §1.4 | Остановка/повтор: SIGTERM моста, SIGKILL моста, падение main engine, отмена ctx до готовности, busy address/name, IPv6 refusal, идемпотентный повторный stop, 20 циклов start/stop | `TestFullTunnelIsolated` | сессия замечает выход, lease свободен, TUN/процессов нет, снимки netns совпадают с baseline | не запускалось | ubuntu CI | WILL RUN | локально нет Linux/TUN |
| §1.5 | При SIGKILL/панике моста `Child.StopBridge()` видит `!Alive()` и ничего не делает: `ip rule` с `lookup 2022` (и остальные правила блока auto_route) остаются | `TestBridgeRuleParserAndDiff`, `TestWaitBridgeContextCancelled` (unit); SIGKILL-подтест `TestFullTunnelIsolated` (live) | release после `waitInterfaceGone` удаляет только появившиеся за сессию правила блока sing-box (`pref 9000..9010`) и таблицы `2022`, не трогая чужие/базовые; при ошибке удаления release возвращает ошибку | unit PASS; live SIGKILL WILL RUN | Windows локально / ubuntu CI | PASS (unit), WILL RUN (live) | по коду `sing-tun v0.9.7-0.20261210153310-9920e8469dfc`: `unsetRules` вызывается только в `Close()`; при SIGKILL правила остаются, маршруты table 2022 уходят вместе с TUN |
| §1.6 | DNS движка не закреплён: `pinFullExits` правил только outbounds; DNS-серверы без `detour` и системный резолвер после установки TUN ушли бы в мост | `TestFullTunnelPinSingBoxDNS`, `TestParseResolvNameservers` (unit); доменный адрес VPN-сервера в `TestFullTunnelIsolated` (live) | sing-box: серверы `dns.servers` без `detour` получают `detour=bypass-pin-dns` (direct-outbound с `bind_interface`); чужие `detour` не меняются; при отсутствии `dns` и доменном `server` у outbound добавляются IPv4 nameserver-ы из `/etc/resolv.conf` с `domain_resolver` | unit PASS; сгенерированный конфиг проходит `sing-box 1.14.9 check`; live доменный сценарий WILL RUN | Windows локально / ubuntu CI | PASS (unit), WILL RUN (live) | локально нет Linux/TUN; `/etc/resolv.conf` в тесте подменяется путём-переменной, сам файл не меняется |
| §1.7 | Снимки netns ловили DAD-флаги (`tentative`/`optimistic`/`dadfailed`) и не видели таблицу 2022; cleanup оставлял хост-имена veth | `tools/lab/linux-guard.sh`, `labStripVolatile`, `labNetnsSnapshot`, `TestFullTunnelIsolated` | `accept_dad=0` на veth-c/veth-x до `link set up`; волатильные ключи вычищаются; route-снимки с `table all`; cleanup удаляет veth-c/veth-x | `bash -n` PASS; live WILL RUN | ubuntu CI | WILL RUN | локально нет Linux/TUN |
| §1.8 | Системный kill switch отсутствует: удержание — только `auto_route` sing-box (TUN default route + правила); firewall-блокировки после выхода моста нет | анализ `linux_fulltunnel.go`, `tunnel_linux.go`, `sing-tun` | при штатной остановке правила снимает sing-box; при SIGKILL моста — release; при SIGKILL демона правила могут остаться | зафиксировано как ограничение | — | ОГРАНИЧЕНИЕ | системный kill switch вне §1, не реализован |
| §2 | Windows full tunnel (Wintun) live-стенд | — | — | не запускалось | Windows VM | BLOCKED | нет Windows VM для выделенного стенда |
| §3 | Windows split TUN live-стенд | — | — | не запускалось | Windows VM | BLOCKED | нет Windows VM |
| §4 | Linux split/full netns на локальной машине | — | — | невозможно | локальная машина | BLOCKED | локально Windows, нет Linux/TUN локально |
| §5 | Проверка на реальной сети из РФ | — | — | невозможно | — | BLOCKED | нет доступа из РФ |
| §6 | Остальные пункты §6 плана | — | — | не выполнялись | — | BLOCKED | нет Linux/TUN локально и Windows VM |
| §7 | Остальные пункты §7 плана | — | — | не выполнялись | — | BLOCKED | нет доступа из РФ и Windows VM |

## Ограничения (осознанные)

1. **Системный kill switch.** Linux full tunnel не ставит firewall-правил: изоляция
   только за счёт маршрутов/правил `auto_route`, принадлежащих мосту. После
   исчезновения TUN маршруты table 2022 уходят с устройством; правила блока
   sing-box снимает сам sing-box при SIGTERM, а при SIGKILL моста — release
   сессии (`removeAddedBridgeRules`). Если SIGKILL получает весь демон
   bypass-manager, release не выполняется и правила `9000..9010` могут остаться
   в netns до следующего запуска/ручной очистки.
2. **DNS pinning — только sing-box.** У Xray секция `dns` не имеет привязки к
   интерфейсу (`sockopt`), внутренний резолвер конфигом не закрепить; для Xray
   закреплены только outbound-ы, DNS остаётся непокрытым (см. комментарии в
   `split.go`, `exits_dns.go`).
3. **Системный резолвер sing-box.** Если в конфиге нет `dns`, а адрес сервера
   узла — домен, используются только IPv4 `nameserver` из `/etc/resolv.conf`.
   Loopback-стабы (`127.0.0.53`), IPv6 nameserver-ы и legacy-формат DNS-серверов
   (удалён в sing-box 1.14) не обрабатываются; при отсутствии пригодных
   nameserver-ов конфиг остаётся без изменений (системный резолвер не закреплён).
4. **Правила моста.** Удаляются только правила, появившиеся после снимка старта
   в блоке sing-box (`pref 9000..9010`) или с таблицей `2022`. Если другой
   процесс одновременно добавит своё правило в этот же блок, оно будет принято
   за правило моста; при наличии базового правила с тем же `pref` откат
   «только по pref» не выполняется.
5. **Окружение проверки.** Локально (Windows) проверены только сборка, vet и
   unit-тесты; реальный TUN/netns-стенд — только в ubuntu CI и в этом сеансе
   не запускался.

## Проверки

Выполнено локально 22.12.2026 (Windows, PowerShell 7, Go из окружения):

- `gofmt -l` по изменённым файлам → пусто.
- `git diff --check` → exit 0 (только предупреждения Git о LF→CRLF).
- `go build ./...` → exit 0.
- `go vet ./...` → exit 0.
- `GOOS=linux GOARCH=amd64 go build ./...` → exit 0.
- `GOOS=linux go vet -tags 'integration components' ./cmd/... ./internal/...` → exit 0.
- `GOOS=linux GOARCH=amd64 go test -c -tags components -o ... ./cmd/bypass-manager` → exit 0.
- `go test -count=1 -timeout 120s ./cmd/bypass-manager ./internal/component/...` → `ok` по всем пакетам.
- `go test -count=1 -run 'FullTunnel|FullExits|Loopback|IPv6' ./cmd/bypass-manager` → `ok`.
- `bash -n tools/lab/linux-guard.sh` (`C:\Program Files\Git\bin\bash.exe`) → exit 0.
- Сгенерированный `pinFullExits` конфиг с закреплённым DNS и `domain_resolver`
  проверен `sing-box.exe 1.14.9 check` → exit 0.

Не выполнялось (WILL RUN/BLOCKED): `TestFullTunnelIsolated` в ubuntu CI,
Windows VM-стенды, проверка из РФ.
