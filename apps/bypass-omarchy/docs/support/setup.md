# Установка и настройка bypass-omarchy: сценарий для ИИ-агента

Этот файл — пошаговая инструкция для стороннего ИИ-агента: как довести чистую
машину до работающего VPN, не читая исходники. Машинная копия шагов —
`contract.json` → `setup`, состояние текущей машины — `omavpnctl setup-plan`.
Расшифровка проблем после установки — `runbook.md`.

## Правила, которые не обсуждаются

1. **Один шаг за раз.** Следующий шаг — только после того, как `verification`
   предыдущего выполнен.
2. **Вопрос → команда → impact → обратимость.** Каждый шаг с
   `needs_confirmation: true` начинается с вопроса человеку. Пока нет явного
   «да» на конкретный шаг, команда не запускается.
3. **Ничего «на всякий случай».** Не перезапускать, не обновлять, не менять
   маршруты, если шаг этого не требует.
4. **Подписка — только человек.** Агент не читает файл `~/.config/omavpn/subscription`,
   не печатает URL в чат, логи и команды. Шаг `subscription` имеет уровень
   `human_only`: его выполняет человек.
5. **Секреты не логируются.** Вывод команд с URL, UUID и ключами не
   пересказывать; отчёт `omavpnctl report` уже вычищен.
6. **Стоп-точка важнее плана.** Если сработал `human_if` — остановиться,
   объяснить человеку, что видно, и ждать. Не обходить права и не
   «догадываться» за человека.

Начать всегда с плана — он read-only, работает без агента и без сети:

```bash
omavpnctl setup-plan
```

В JSON смотреть:

- `next` — id шага, который делать сейчас (`null` — всё готово);
- `steps[].status` — `done` или `missing`, `note` — на каком факте основан статус;
- `facts` — что найдено (инструменты, библиотека, сокет, подписка, кэш, сценарий);
- `state.status` — свежесть `state.json`; при `stale`/`missing` статус VPN
  считается неподтверждённым.

`omavpnctl setup-plan --output /tmp/omavpn-setup-plan.json` пишет тот же JSON в
файл. План ничего не устанавливает и не запускает.

## Порядок шагов

| # | id | Что делает | Подтверждение |
|---|---|---|---|
| 1 | `preflight` | проверяет python3, curl, jq, user-systemd, Omarchy | не нужно (read-only) |
| 2 | `install` | ставит библиотеку, бинари, агент, панель | да, root |
| 3 | `agent` | запускает `omavpn-agent.service` | да |
| 4 | `subscription` | URL подписки вводит человек | да, `human_only` |
| 5 | `scenario` | «Просто работает» или «Максимум» | да |
| 6 | `profile` | скачивает подписку, выбирает страну | да, сеть |
| 7 | `vpn` | включает туннель | да |
| 8 | `internet` | проверяет внешний IP и health | да, сеть |
| 9 | `discord` | проверяет Discord по health | не нужно (read-only) |

---

## 1. preflight — проверить систему

**Что видно:** `setup-plan.facts.tools`, `facts.systemd_user`, `facts.omarchy`.

**Спроси человека:** не требуется, шаг read-only. Если чего-то нет — скажи,
чего именно.

**Команда:**

```bash
command -v python3 curl jq && systemctl --user is-system-running \
  && test -d "$HOME/.config/omarchy"
```

**Impact:** ничего не меняет. **Обратимость:** действий нет.

**Verification:** `report.setup.steps[id=preflight].status == "done"`.

**Если сбой:**

- нет `jq`/`curl` — попроси человека поставить пакеты (`sudo pacman -S jq curl`),
  сам пакеты не ставь;
- `systemctl --user` не отвечает — нет user-сессии systemd; дальше не идти;
- нет `~/.config/omarchy` — это не Omarchy; установка панели бессмысленна.

**Зови человека:** systemd-сессия сломана или Omarchy стоит не так, как ожидает
установщик.

---

## 2. install — установить bypass-omarchy

**Что видно:** `facts.installed_lib`, `facts.installed_bins`, `facts.plugin`.

**Спроси человека:**

> «Установить bypass-omarchy из этого репозитория? Установщик попросит пароль
> sudo один раз: скопирует `omavpn` и `sing-box` в
> `/usr/local/libexec/omavpn` (root-owned), поставит `setcap` на root-owned
> `sing-box`, два системных хука и polkit-правило; файлы появятся в `~/.local`
> и `~/.config/omarchy/plugins`. Ядро Xray ставится только в
> `~/.local/share/omavpn/bin` (вместе с `geosite.dat` и `geoip.dat`), legacy
> root-копия `/usr/local/libexec/omavpn/xray` при этом удаляется.»

**Команда** (из корня репозитория, человек вводит пароль сам):

```bash
./install.sh
```

`install.sh` сам выбирает способ получить root: `sudo` без пароля, `sudo` с
вводом пароля в терминале или `pkexec`. Агент пароль не вводит и `sudo` не
подставляет.

**Impact:** копируются `lib`, CLI, агент, юниты и панель; Xray и его гео-базы
живут в `~/.local/share/omavpn/bin`; включаются таймеры; root нужен только для
root-owned CLI и sing-box, `setcap`, хуков NetworkManager/sleep и
polkit-правила.

**Обратимость:** `uninstall.sh` из того же репозитория.

**Verification:**
`report.program.installed_present == true` и `report.paths.plugin.exists == true`.

**Если сбой:**

- установщик вернул 1 — покажи человеку его итог (`AGENT_FAIL`/`PANEL_FAIL`) и
  переходи к шагу `agent`;
- не удалось получить root — предложи **только** установку панели:

  ```bash
  ./install.sh --plugin-only
  ```

  Это панель без VPN, агента и CLI. Рабочего VPN такой вариант не даёт —
  честно скажи это человеку.

**Зови человека:** root недоступен и человек не готов его дать; установщик
падает на скачивании бинарей.

---

## 3. agent — запустить агент и проверить сокет

**Что видно:** `facts.agent_socket`, в отчёте — `socket.exists`,
`socket.is_socket`, `services.units["omavpn-agent.service"].active`.

**Спроси человека:**

> «Запустить `omavpn-agent.service` и включить автозапуск? VPN от этого не
> поднимется.»

**Команда:**

```bash
systemctl --user enable --now omavpn-agent.service
```

**Impact:** агент начнёт писать `state.json` и держать unix-сокет; VPN останется
как был. **Обратимость:** `systemctl --user disable --now omavpn-agent.service`.

**Verification:** `report.socket.exists == true` и `report.socket.is_socket == true`
и `report.services.units["omavpn-agent.service"].active == "active"`.

**Если сбой:**

```bash
systemctl --user status omavpn-agent.service
journalctl --user -u omavpn-agent.service -n 50 --no-pager
```

Юнит `failed` — после «да» перезапустить только агент:

```bash
omavpnctl restart-agent
```

**Зови человека:** юнит снова `failed` или в логе traceback.

---

## 4. subscription — задать подписку (делает человек)

**Что видно:** `facts.subscription` — только факт «файл есть/нет». Содержимое
не читается, URL в отчёт и логи не попадает.

**Спроси человека:**

> «Есть ссылка подписки от провайдера? Вставьте её сами в команду — агенту её
> знать не нужно. Без подписки VPN не поднять.»

**Команда** (выполняет человек, URL не пересказывать и не сохранять в истории
агента):

```bash
omavpn subscription set '<URL>'
```

**Impact:** в `~/.config/omavpn/subscription` появится URL (файл `0600`);
серверы ещё не скачаны. **Обратимость:** заменить URL другой подпиской;
удаление файла — только человек.

**Verification:** `report.setup.steps[id=subscription].status == "done"` (файл
существует; URL в отчёт не попадает).

**Если сбой:** `omavpn update` (следующий шаг) возвращает ошибку — проверь у
человека срок действия подписки и сеть. Файл есть, но профилей нет — шаг
`profile`.

**Зови человека:** ссылки нет или провайдер её отозвал — дальше идти нельзя.

---

## 5. scenario — выбрать сценарий

**Что видно:** `facts.scenario` (`just`, `max` или пусто), в отчёте —
`setup.steps[id=scenario].status`.

**Спроси человека:**

> «Какой сценарий? «Просто работает» (just): обычный трафик напрямую,
> проблемное — через обход DPI, VPN как запасной путь. «Максимум» (max): весь
> трафик через VPN, Discord через VPN, kill switch.»

**Команда** (одна из двух, по ответу):

```bash
omavpnctl action preset.apply '{"id":"just"}'
omavpnctl action preset.apply '{"id":"max"}'
```

**Impact:** меняются только `routing_mode`, `youtube_via_vpn`,
`blocked_list_enabled`, `discord_via`, `strict_route` в `settings.json`;
профили и подписка не трогаются. **Обратимость:** повторный `preset.apply` с
другим id или ручная правка настроек.

**Verification:** `report.setup.steps[id=scenario].status == "done"`.

**Если сбой:** агент не отвечает — вернись к шагу `agent`; неизвестный id —
команда вернёт ошибку, переспроси человека (допустимы только `just` и `max`).

**Зови человека:** человек не может выбрать — объясни разницу и остановись.

---

## 6. profile — загрузить подписку и выбрать профиль/страну

**Что видно:** `facts.profiles_cached` (кэш `~/.cache/omavpn/sub.json` есть и не
пуст; содержимое не читается), `state.vpn.profile_name` после включения VPN.

**Спроси человека:**

> «Скачать подписку и показать профили? Это запрос к серверу провайдера.
> Затем выбери страну/регион из списка (по умолчанию первый).»

**Команда:**

```bash
omavpn update && omavpn profiles
```

Выбор региона (после ответа человека, `N` — номер из списка):

```bash
omavpnctl action vpn.select '{"profile_index":N}'
```

**Impact:** кэш подписки в `~/.cache/omavpn/sub.json` обновится; выбранный
профиль применится при следующем включении VPN. **Обратимость:** выбрать другой
`profile_index` или оставить авто (первый).

**Verification:** `report.setup.steps[id=profile].status == "done"`.

**Если сбой:** `omavpn update` падает — проверь сеть и URL (шаг `subscription`);
список профилей пуст — подписка пустая.

**Зови человека:** провайдер отдаёт пустой список профилей или все серверы
недоступны.

---

## 7. vpn — включить VPN

**Что видно:** `state.vpn.state`, `state.status`, `vpn.caps_ok`,
`vpn.needs_privileges`, `vpn.last_error`.

**Спроси человека:**

> «Включить VPN? Трафик пойдёт через выбранный сервер; текущие соединения через
> туннель перезапустятся.»

**Команда:**

```bash
omavpnctl action vpn.on
```

**Impact:** поднимется туннель (TUN) на выбранном профиле; маршруты изменятся
согласно сценарию. **Обратимость:** `omavpnctl action vpn.off`.

**Verification:** `report.state.snapshot.vpn.state == "on"` и
`report.state.status == "fresh"`.

**Если сбой:**

- в `report.suggestions` есть `vpn.restart` — после «да»:

  ```bash
  omavpnctl action vpn.restart
  ```

- `vpn.caps_ok == false` или `vpn.needs_privileges == true` — это права TUN
  (`setcap`), агенту туда нельзя;
- `vpn.last_error` непустой — покажи человеку и остановись.

**Зови человека:** права TUN, ошибка повторяется после перезапуска.

---

## 8. internet — проверить интернет

**Что видно:** `state.health.stale`, `state.health.level`, `state.health.items`.

**Спроси человека:**

> «Проверить внешний IP и свежесть health? Команда ходит в сеть, ничего не
> меняет.»

**Команда:**

```bash
omavpn check && omavpnctl report --output /tmp/omavpn-setup-report.json
```

**Impact:** только сетевой запрос и чтение состояния. **Обратимость:** действий
нет.

**Verification:** `report.state.health.stale == false` и
`report.state.health.level != "down"`.

**Если сбой:** `health.level == "down"` при `vpn.state == "on"` — после «да»
перезапусти туннель (`vpn.restart`) и повтори проверку. Не помогло — отдельным
вопросом предложи аварийное выключение обходов:

```bash
omavpnctl action panic.disable_all
```

`panic` необратим «одной кнопкой»: автостарт выключится, включать придётся
вручную.

**Зови человека:** `down` после перезапуска или паника уже применялась.

---

## 9. discord — проверить Discord

**Что видно:** `state.health.items[id=discord].state`, `settings.discord_via`,
`state.zapret.failed`, `state.zapret.active`.

**Спроси человека:** не требуется, шаг read-only; health обновляется агентом
каждые 10 минут.

**Команда:**

```bash
omavpnctl report --output /tmp/omavpn-setup-report.json
```

**Impact:** ничего не меняет. **Обратимость:** действий нет.

**Verification:** `report.state.health.items[id=discord].state == "ok"`.

**Если сбой:**

- `discord_via == "zapret"` — после «да» запусти обход:

  ```bash
  omavpnctl action zapret.start
  ```

  Если не помогло — отдельный вопрос про перебор стратегий
  (`omavpnctl action zapret.rescan`; служба на время перебора остановится);
- `discord_via == "vpn"` — после «да» `omavpnctl action vpn.restart`;
- health устарел (`state.health.stale == true`) — подожди 10 минут или попроси
  человека обновить панель, не выдавай старые данные за свежие.

**Зови человека:** Discord не работает ни через обход, ни через VPN, или
`zapret.failed == true` после запуска.

---

## Таблица сбоев

| Шаг | Симптом | Что делать | Когда звать человека |
|---|---|---|---|
| preflight | нет jq/curl | человек ставит пакеты | нет systemd --user |
| install | код 1 | смотри AGENT_FAIL/PANEL_FAIL → шаг agent | нет root |
| install | нет root | предложи `--plugin-only` (без VPN) | человек не даёт root |
| agent | сокета нет | `restart-agent` после «да» | юнит failed повторно |
| subscription | файла нет | человек вводит URL сам | ссылки нет |
| profile | `update` падает | проверь сеть/URL | пустой список профилей |
| scenario | ошибка id | только `just`/`max` | человек не выбрал |
| vpn | `caps_ok == false` | ничего не менять | всегда |
| internet | `health down` | `vpn.restart` после «да» | после перезапуска |
| discord | `discord bad` | `zapret.start`/`vpn.restart` | после обеих попыток |

## Стоп-точки «зови человека»

Остановиться и не продолжать, если:

- нет user-сессии systemd или Omarchy не на месте;
- установщик не получил root, а человек не готов дать его или выбрать
  `--plugin-only`;
- нет ссылки подписки или провайдер её отозвал;
- `vpn.caps_ok == false` / `needs_privileges == true` — это `setcap` и polkit;
- `vpn.last_error` повторяется после перезапуска;
- `health down` после `vpn.restart`;
- Discord не работает после `zapret.start`/`zapret.rescan` и `vpn.restart`;
- человек просит действие из `forbidden` (`app.uninstall`, подписка,
  `transfer.export` с секретами, запись в чужие юниты) — отказать и объяснить.

## Где остановиться совсем

`setup-plan.ready == true` — установка и настройка завершены. Дальнейшие
поломки разбираются по `runbook.md`; агент по-прежнему не выполняет действий
без «да» и не трогает секреты.
