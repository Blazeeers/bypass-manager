# Runbook поддержки bypass-manager (фаза 6, подшаг 6D)

Формат сценария: **симптом → вопрос человеку → диагностика (read-only) →
действие (уровень из `contract.json`) → если не помогло**. Агент
выполняет только read-only часть сам; остальное — предложения
(`suggestions[]`) после явного согласия человека.

Общие read-only инструменты:
* omarchy: `omavpnctl report`, `status.get`, `status.snapshot`,
  `health.get`, `checks.list`, `diagnose.get`, `history.get`,
  `wizard.status`, `preset.state`, `vpn.profiles`;
* tray: `health_check` (job), `check_target`, `components_status`,
  `scenario_preview`, `wizard.status`, `wizard_transfer_status`,
  `vpn_servers`, журнал activity.

---

## 1. Нет интернета при включённом VPN

**Вопрос:** когда началось; меняли ли сценарий/сервер/маршруты; что
видно в панели (статус VPN, какой сервер).

**Диагностика (read-only):** `status.snapshot` / `health.get` (уровни
проб — `network_read`, с согласия на сетевую активность): пробы доменов
(YouTube/Discord/Deeplink), состояние sing-box/xray, zapret, tg-ws.

**Действия:**
* сервер «мертвый» → `vpn.select` (другой сервер/профиль) —
  needs_confirmation;
* режим TUN/прокси не тот → `vpn.mode` — needs_confirmation;
* маршрут блокирует нужный домен → `route.audit` (read) →
  `route.set`/`route.unset` — needs_confirmation.

**Если не помогло:** собрать `report` + `history.get`; эскалация
человеку (guard/эскалация VPN — доменный механизм 4D: бэкофф 15/30/60,
до 5 серверов, оверрайд).

## 2. VPN не поднимается

**Вопрос:** какая ошибка в панели/журнале; что показывает
`systemctl --user status sing-box` (omarchy) / служба xray (tray).

**Диагностика:** `report`/`diagnose.get`; `checks.list` + `checks.run`
(network_read); конфиг: валидность (xray -test / health-проба bad).

**Действия:**
* юнит failed → `vpn.restart` (omarchy) / `proxy_restart` (tray) —
  needs_confirmation;
* конфиг невалиден → перегенерация из профиля (`profile.apply` /
  `vpn.select`) — needs_confirmation;
* нет прав (needs_privileges в ответе) — human_only: запрос прав
  (UAC/pkexec) вручную.

**Если не помогло:** `panic` НЕ запускать (это гашение обходов, не
починка); report человеку.

## 3. Обход DPI не работает (zapret)

**Вопрос:** какой zapret (zapret2/zapret1/legacy); включён ли; какие
домены не открываются.

**Диагностика:** `zapret.rescan`-аналоги read: статус службы
(`systemctl --user status zapret2` / sc.exe query), `checks.run` по
пробным доменам, `refilter` состояние.

**Действия:** `zapret.start`/`zapret.set` (omarchy), `zapret_set`/
`set_strategy`/`sweep_strategies` (tray) — needs_confirmation; Re:filter
`refilter.on`/`refilter.update` — needs_confirmation (update — сеть).

**Если не помогло:** стратегия может быть устарела — `sweep_strategies`
(tray, job+сеть, с согласия); report человеку.

## 4. Telegram не работает (tg-ws-proxy)

**Вопрос:** какой режим Telegram (tg-ws / xray API); что в
`telegram.mode`.

**Диагностика:** статус tg-ws-proxy (`systemctl --user status
tg-ws-proxy` / служба), `telegram.config` (готовые значения — read в
tray).

**Действия:** `tgws.start`/`tgws.restart` (omarchy), `telegram_mode`
(tray) — needs_confirmation.

## 5. Агент/панель не отвечает

**Вопрос:** юнит активен? сокет есть? панель/иконка живые?

**Диагностика:** `systemctl --user status omavpn-agent.service`
(read), наличие сокета `$XDG_RUNTIME_DIR/omavpn/agent.sock`; tray —
процесс в диспетстере.

**Действия:** `restart-agent` (omarchy: `systemctl --user restart
omavpn-agent.service`) / перезапуск панели (tray, `relaunch_elevated`)
— **только после подтверждения**; затрагивает только агент/панель
(VPN/zapret/tg-ws/настройки — нет; см. `contract.json` →
`actions.restart_mechanisms`).

**Когда НЕ перезапускать:** VPN не поднимается / нет интернета при VPN
/ zapret failed / нет прав — это сценарии 1–3, не перезапуск.

## 6. Обновления компонентов / программы

**Вопрос:** что устарело (панель/компоненты); есть ли права UAC.

**Диагностика:** `components_status` (tray, read), `updates.get`
(omarchy, read — кэш), `updates.check`/`components_check`
(network_read, с согласия).

**Действия:** `updates.update_component`/`updates.update_all` (omarchy),
`components_update`/`update_all`/`update_zapret` (tray, job+UAC) —
needs_confirmation. «Прерванная публикация» (релиз без архива по точному
имени) — честный `outdated=None` с причиной; не «чинить» наобум.

**Ядро устарело** (§13): атом `core_outdated(installed, pinned)` —
платформенный апдейтер сообщает «ядро устарело»; переустановка ядра —
процедура `docs/RELEASE.md` (архивный бутстрап — пункт C2).

## 7. Отказ UAC / прав (Windows)

**Вопрос:** какое действие запросило повышение; была ли отмена UAC.

**Диагностика:** `report`/журнал activity (tray); `needs_privileges` в
ответах (omarchy — обычный ответ, не исключение).

**Действия:** повторить конкретное действие с согласием человека
(needs_confirmation); `relaunch_elevated` (tray) — перезапуск с
повышением, только после подтверждения. Не обходить UAC «на всякий
случай» (forbidden: запись в чужие юниты/реестр).

---

## Общие правила эскалации

1. Сначала read-only диагностика; выводы — из отчёта/снимков, не из
   догадок («latest» — информация, не evidence; устаревший state.json —
   не доказательство поломки).
2. Каждое действие — с уровнем из `contract.json`; `needs_confirmation`
   — только после явного согласия человека на КОНКРЕТНОЕ действие
   (action/command/why/impact/reversible).
3. `panic.disable_all` (tray) / `panic.disable_all` (omarchy) — гашение
   всех обходов (аварийный режим, дедлайн 200 с) — не средство
   диагностики; запуск только по явному решению человека.
4. Не помогло — собрать отчёт + историю, эскалировать человеку.