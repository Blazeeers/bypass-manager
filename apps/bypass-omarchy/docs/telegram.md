# Telegram: Desktop, tg-ws-proxy и бот

## Telegram Desktop через tg-ws-proxy

[tg-ws-proxy](https://github.com/Flowseal/tg-ws-proxy) — локальный MTProto-прокси,
который принимает подключения Telegram Desktop и пересылает их в дата-центры
Telegram по **WebSocket (TLS)**, что ускоряет и стабилизирует Telegram без VPN.

```
Telegram Desktop → MTProto 127.0.0.1:1443 → WebSocket(TLS) → Telegram DC
```

### Установка

```bash
bash tgwsproxy/install.sh
```

Скрипт (без root):

- на `x86_64` скачивает релизный `TgWsProxy_linux_amd64` в
  `~/.local/bin/tg-ws-proxy`;
- на других архитектурах (aarch64/Asahi, armv7, armv6) релизного бинаря нет —
  собирает консольный прокси из исходников в `~/.local/share/tgwsproxy/venv`
  (нужны `git`, `python3` с `venv` и доступ к PyPI; трея в такой сборке нет);
- кладёт иконку и `.desktop`, включает автозапуск в `~/.config/autostart/`;
- запускает и печатает ссылку `tg://proxy?...`.

Альтернатива для Arch — AUR-пакет `tg-ws-proxy-bin` (системный, требует sudo;
только amd64).

### Настройка Telegram Desktop

В Telegram Desktop настраиваются **два прокси сразу**, и включается штатное
автопереключение (Настройки → Продвинутые → Тип подключения → Автопереключение):

1. **MTProto `127.0.0.1:1443`** — первым, основным. Секрет (64 hex) лежит в
   `~/.config/TgWsProxy/config.json`; готовая ссылка и кнопка копирования —
   в карточке «Telegram» панели.
2. **SOCKS5 `127.0.0.1:10808`** — вторым, запасным. Это вход Xray, он живёт,
   только пока поднят VPN; логин и пароль не нужны.

Если мост лежит или недоступен, Telegram сам уйдёт на SOCKS5 через VPN —
руками ничего переключать не нужно. Правый клик по иконке в трее → «Открыть в
Telegram» заносит MTProto-прокси автоматически, но второй прокси и
автопереключение всё равно добавляются вручную.

Если фото/видео не грузятся (аккаунты без Premium): в настройках прокси в
Telegram оставить в DC→IP только `4:149.154.167.220` или очистить поле.

### Конфиг

`~/.config/TgWsProxy/config.json` — порт, host, secret, список DC IP, флаги
`cfproxy`. `secret` генерируется автоматически, в репозиторий не попадает.

## Почему Telegram Desktop идёт мимо VPN

В `bin/omavpn` есть правило:

```python
{"process_name": ["tg-ws-proxy", "TgWsProxy", "Telegram", "telegram-desktop"],
 "outbound": "direct"}
```

Оно выводит процесс tg-ws-proxy и Telegram Desktop из туннеля: WS-прокси сам
устанавливает соединение с Telegram по WebSocket, и это соединение должно идти
напрямую. Если бы оно уходило в VPN, смысл ускорения/обхода терялся бы.

Процессная фильтрация выбрана **намеренно** вместо широкого исключения по
доменам/подсетям Telegram. Причина — бот (ниже).

## Бот-инбокс и Bot API

`telegram-inbox-bot` (`~/.local/bin/telegram-inbox-bot`, systemd user service)
принимает файлы/текст через **Bot API** (`https://api.telegram.org`) и складывает
их в `~/Inbox/telegram/<дата>/`.

Bot API через `tg-ws-proxy` **не идёт**: мост обслуживает только MTProto, а
прямой доступ к `api.telegram.org` у провайдера режется (DNS отдаёт
недоступный IP). Поэтому у Bot API свой путь — встроенный профиль в том же
Xray:

```
Bot API-клиент → HTTPS_PROXY http://127.0.0.1:10810 → Xray (вход telegram-api)
              → api.telegram.org через выбранный выход VPN
```

- вход `127.0.0.1:10810` (HTTP CONNECT) существует **только при поднятом VPN**
  — при `off` и панике порт закрывается вместе с Xray;
- через него разрешён ровно `api.telegram.org`, остальные адреса блокируются
  (blackhole), чтобы порт не стал открытым прокси;
- в Xray и sing-box есть явное правило `api.telegram.org → VPN`, оно стоит до
  `Re:filter`, чтобы блок-лист не переиграл маршрут;
- **fail-closed:** если 10810 занимает посторонний процесс, VPN не поднимается
  с отказом `порт 10810 занят посторонним процессом — освободите его`.
  Проверка: `ss -ltnp | grep :10810`. Если SOCKS Xray открылся, а вход API —
  нет, Xray гасится: «VPN включён без API» не бывает.

Проверка вручную:

```bash
curl --proxy http://127.0.0.1:10810 https://api.telegram.org/
# или для скрипта/бота:
export HTTPS_PROXY=http://127.0.0.1:10810
```

`omavpn telegram status` печатает эту же строку
`api.telegram.org → http://127.0.0.1:10810 (HTTPS_PROXY=…)`, а health-строка
**«Telegram API (VPN)»** показывает `idle` (VPN выключен), `ok` (ответ через
порт), `bad` (порт закрыт, нет ответа или HTTP 5xx) и `warn` («профиль старого
образца — перезапустите VPN»: Xray работает на конфиге, собранном до появления
входа `telegram-api`, — вход поднимется после перезапуска VPN).

Вывод: если бот молчит (ошибки `name resolution` / `Network is unreachable` в
`journalctl --user -u telegram-inbox-bot`), вероятнее всего выключен или нерабочий
VPN — см. [troubleshooting.md](troubleshooting.md). Если VPN поднят, а health
пишет `warn` с «перезапустите VPN» — выполните `omavpn restart`;
если после перезапуска `bad` для «Telegram API (VPN)» — смотри
`ss -ltnp | grep :10810` и хвост `~/.local/state/omavpn/xray.log`.

## Связка с автотюном

`tg-ws-proxy` не зависит от zapret: он работает всегда, независимо от выбранного
режима сети (Discord/YouTube). `direct_domains.txt` управляет только
Discord/YouTube/MAX, Telegram не трогает.

---

Автор **tg-ws-proxy** — [Flowseal](https://github.com/Flowseal/tg-ws-proxy) (MIT);
формат подписки — [Happ-proxy](https://github.com/Happ-proxy/happ-desktop).
См. [THIRD_PARTY.md](../THIRD_PARTY.md).
