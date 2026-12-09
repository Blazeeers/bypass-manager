# Поддержка bypass-omarchy для сторонних ИИ-агентов

Пакет из трёх частей: машинный контракт, read-only отчёт и runbook. Агент
(любой внешний ИИ) может собрать отчёт и предложить починку; выполнять что-либо
он вправе только после явного согласия человека — и только действия уровня
`needs_confirmation`. Никаких «полечим на всякий случай».

| Файл | Зачем |
|---|---|
| `contract.json` | схема state, RPC, компоненты, классификация действий, схема отчёта |
| `setup.md` | пошаговая установка с нуля: система → install → агент → подписка → сценарий → профиль → VPN → проверки |
| `runbook.md` | сценарии: что видно в отчёте → вопрос человеку → команда → если нет |
| `../../lib/omavpn_core/support.py` | сборка отчёта и `restart_agent` |
| `../../bin/omavpnctl` | команды `report` и `restart-agent` |

## Что разрешено агенту

1. `omavpnctl report [--live] [--output FILE]` — read-only, работает без
   запущенного агента. `--live` ходит в сеть по своим проверкам и только с
   согласия человека.
2. `omavpnctl setup-plan [--output FILE]` — read-only план установки для
   текущего состояния: что сделано, какой шаг следующий, какие команды
   потребуют подтверждения. Работает без агента и без сети.
3. `omavpnctl restart-agent` — **только после подтверждения**: перезапускает
   ровно `omavpn-agent.service`, VPN/zapret/tg-ws-proxy не трогает. Панель
   пропадёт на 1–3 секунды.

Всё остальное — через `suggestions[]` в отчёте: агент показывает человеку
`action`, `command`, `why`, `impact`, `reversible` и ждёт «да». Действия уровня
`forbidden` не выполняются даже с согласия.

## Уровни действий

- **read_only** — можно всегда: `status.get`, `diagnose.get`, `history.get`,
  `updates.get`, `report` и другие чтения.
- **needs_confirmation** — можно только после явного согласия на конкретное
  действие: `vpn.on/off/restart`, `route.set`, `zapret.*`, `tgws.*`,
  `refilter.update`, `updates.update_all`, `panic.disable_all`,
  `restart_agent` и т. п. В отчёте для них есть `suggestions[]`.
- **forbidden** — нельзя даже с согласия: `app.uninstall`, чтение/замена
  подписки (`vpn.subscription.get/set`), `telegram.secret`,
  `transfer.export?include_secrets=true`, произвольные команды из state,
  запись в чужие юниты, удаление настроек/подписки, постоянное отключение
  защиты.

Полная классификация — `actions.classification` в `contract.json`, у каждого
пункта короткое `note` с обоснованием.

## Отчёт: как выглядит

```bash
omavpnctl report --output ~/omavpn-support-report.json
echo $?   # 0 — state свежий; 2 — отчёт записан, но state отсутствует,
          #     устарел, битый или старой схемы (смотри report.state.status)
```

Поля верхнего уровня:

- `meta` — `generated_at`, `read_only: true`, `live`, `collect`, `source`
  (`repo`/`installed`), `root`, `contract`;
- `program` — версия репозитория и установленная, `stale`;
- `paths` — config/state/cache/runtime/socket/plugin/log и их наличие;
- `state` — `status` (`fresh`/`stale`/`missing`/`corrupt`/`stale_schema`),
  `schema`, `rev`, `updated`, `age_seconds`, `missing_sections`, `snapshot`;
- `settings` — намерение и счётчики, без профилей и подписки;
- `services` — read-only `systemctl --user show` по юнитам из контракта;
- `socket` — путь, наличие, признак unix-сокета, возраст;
- `versions` — версии компонентов и расхождение repo/installed;
- `updates` — кэш проверки и устаревшие компоненты;
- `history` — сводка за окно;
- `diagnose` — `level` и `items` с `severity`/`fix_action`;
- `checks` — результаты своих проверок (только при `--live`);
- `log_tail` — последние 40 строк `agent.log` после маскирования;
- `suggestions` — предложения починки, может быть пустым;
- `permissions` — что не читалось и ходил ли отчёт в сеть.

Пример `suggestions[]`:

```json
{
  "action": "restart_agent",
  "command": "systemctl --user restart omavpn-agent.service",
  "why": "state.json: stale",
  "impact": "связь панели с агентом прервётся на 1-3 с; VPN, zapret, tg-ws-proxy и маршруты не затрагиваются",
  "needs_confirmation": true,
  "reversible": true
}
```

`suggestions` — это не очередь задач. Ничего не выполняется: агент обязан
задать человеку вопрос и дождаться ответа.

## Чего в отчёте нет

- URL подписки и файла `~/.config/omavpn/subscription`;
- `~/.config/tg-ws-proxy/config.json`;
- ссылок `vless://`/`vmess://`/`trojan://`/`ss://` целиком;
- UUID, `publicKey`, `privateKey`, `shortId`, паролей и токенов;
- содержимого `*.env`, `*.key`, `*.secret`.

Файл `subscription` и конфиг TgWsProxy не открываются вообще — это записано в
`permissions` отчёта. Битый JSON не роняет отчёт: статус `corrupt`, остальные
секции собираются.

## Как проверить сам контракт

```bash
python3 -m json.tool docs/support/contract.json >/dev/null
python3 -m pytest tests/test_support.py tests/test_support_manifest.py -q
```

Тесты держат контракт и `initial_state()` вместе, проверяют отсутствие
секретов, read-only поведение и то, что `forbidden` не попадает в
`suggestions`.
