# Профили маршрутизации

Сначала выберите способ захвата трафика и разрешённые пути. Затем задайте правила и режим автоматизации. Например, для обязательного VPN закрепите путь `vpn` и исключите прямой резерв. Для игры с разрешённым запасным маршрутом используйте `auto`. Проверьте фактическое решение через `routing.state` и `reachability.explain` на новом подключении.

[Способы захвата](DEVELOPERS.md#tun) · [Внешние узлы](EXTERNAL.md) · [API](api.md)

## Создание профиля

Пример параметров вызова `settings.patch`. Возьмите актуальную ревизию из `settings.get`, задайте новый идентификатор операции и замените демонстрационные адреса и имя игры своими. При обновлении передавайте полные словари профилей и каталога, чтобы сохранить остальные записи.

```json
{
  "operation_id": "create-home-1",
  "expected_config_rev": 0,
  "patch": {
    "routing_catalog": {"arena": ["arena.example", "203.0.113.0/24"]},
    "routing_profiles": {
      "home": {
        "name": "Дом",
        "rules": [
          {"service":"youtube","path":"vpn"},
          {"service":"discord","path":"zapret"},
          {"service":"telegram","path":"tgws"},
          {"service":"arena","path":"auto","process":"arena.exe","game_port":10830},
          {"domains":["blocked.example"],"path":"vpn"}
        ]
      }
    },
    "routing_active": "home"
  }
}
```

Для переключения передайте только поле `routing_active` внутри `patch`. Пустая строка возвращает стандартную политику. В `routing.state` проверьте `routing_active`, `profile_pending`, `profile_routes`, `game_routes` и `effective`.

## Выбор пути

- `vpn` закрепляет маршрут за туннелем. Для конкретного узла добавьте поле `server` с точным именем установленного узла того же движка.
- `direct` задаёт прямой путь. `block` запрещает соединение.
- `zapret` использует локальный обход с резервом через VPN. Для автозапуска установите доверенный модуль Zapret и задайте ему `launch_policy` со значением `on` через `modules.settings.update`.
- `tgws` применяется к Telegram. Включённый локальный tg-ws-proxy используется по умолчанию при отсутствии явного выбора. Активируйте ссылку из `modules.credentials.get` в клиенте Telegram. При остановке прокси резервный VPN обслуживает трафик, попавший в ядро. Если клиент продолжает обращаться только к локальному MTProto-порту, отключите прокси в клиенте.
- `auto` учитывает результаты проверок доступности. Укажите рабочий домен HTTPS в каталоге. Успех проверки сайта не гарантирует доступность игровых UDP-серверов. Для отдельных адресов можно создать явное правило.

Встроенные наборы адресов находятся в [catalog.json](../internal/domain/config/catalog.json). Добавляйте свои сервисы под новыми идентификаторами. Можно также указать список `domains` прямо в правиле.

## Политика профиля (наследуемые умолчания)

Необязательный объект `policy` можно задать в любом профиле `routing_profiles` (включая неактивный: проверяется весь документ). Он применяется к автоматическим правилам `path: "auto"` этого профиля и к подходящим неизвестным назначениям, если это уже разрешено текущим захватом и автоматикой. Явные правила `direct`, `vpn`, `block`, `zapret` сильнее политики и остаются исключениями. Для точечного исключения у правила `auto` или `tgws` можно указать собственный `policy` (у других путей он отклоняется).

Поля политики (неизвестные ключи и неверные типы отклоняются до записи):

- `strategies` — обязательный непустой упорядоченный список до 8 различных шагов: `direct`, `zapret`, `vpn`, `node:<id>` (авторизованный альтернативный узел) и `tgws`. Шаг объявляется независимо от установленных модулей; недоступный или запрещённый шаг пропускается с причиной.
- `failure_threshold` — 1..8, по умолчанию 2: число последовательных сбоев назначения на кандидате до его временного исключения.
- `cooldown_seconds` — 5..600, по умолчанию 30: пауза перед ограниченной повторной попыткой восстановленного кандидата.
- `return` — bool, по умолчанию `true`: разрешает возврат к восстановленному шагу после критериев восстановления.
- `recovery_successes` — 1..8, по умолчанию 2: сколько успешных наблюдений подтверждают восстановление.
- `exhaustion` — `block` (по умолчанию) или `last`: поведение при недоступности всех объявленных шагов. `block` не открывает соединение; `last` повторяет только последний объявленный разрешённый шаг. Не указанный в политике маршрут не добавляется никогда.

Первый пример: сохраните профиль по умолчанию с политикой, добавьте автоматический сервис и активируйте профиль. Правка политики позже не требует менять правило сервиса или другой профиль. Чтобы шаг `node:<id>` был доступен, в примере явно снят `ask_before_switch` (`overrides.ask_before_switch=false`); при значении по умолчанию `true` этот шаг пропускается с причиной `node_selection_disabled`.

```json
{
  "operation_id": "policy-default-1",
  "expected_config_rev": 0,
  "patch": {
    "automation": {
      "version": 1,
      "preset": "automatic",
      "default_path": "direct",
      "overrides": {"ask_before_switch": false}
    },
    "reachability": {
      "mode": "all_captured",
      "persist": true,
      "active_checks": "configured"
    },
    "routing_catalog": {
      "games": ["auth.games.example", "cdn.games.example"]
    },
    "routing_profiles": {
      "default": {
        "name": "По умолчанию",
        "policy": {
          "strategies": ["direct", "zapret", "vpn", "node:backup"],
          "failure_threshold": 2,
          "cooldown_seconds": 30,
          "return": true,
          "recovery_successes": 2,
          "exhaustion": "block"
        },
        "rules": [
          {"service": "games", "path": "auto"},
          {"domains": ["bank.example"], "path": "vpn"},
          {"domains": ["local.example"], "path": "direct"},
          {"service": "telegram", "path": "tgws",
           "policy": {"strategies": ["tgws", "vpn"]}}
        ]
      },
      "vpn-only": {
        "rules": [{"domains": ["work.example"], "path": "auto"}],
        "policy": {"strategies": ["vpn", "node:backup"], "exhaustion": "block"}
      },
      "no-vpn": {
        "rules": [{"domains": ["lan.example"], "path": "auto"}],
        "policy": {"strategies": ["direct", "zapret"], "exhaustion": "block"}
      }
    },
    "routing_active": "default"
  }
}
```

Поменять политику без правки правил можно, передав полный словарь профилей с новым `policy`:

```json
{
  "operation_id": "policy-edit-1",
  "expected_config_rev": 1,
  "patch": {
    "routing_profiles": {
      "default": {
        "name": "По умолчанию",
        "policy": {"strategies": ["vpn", "direct"], "exhaustion": "block"},
        "rules": [
          {"service": "games", "path": "auto"},
          {"domains": ["bank.example"], "path": "vpn"},
          {"domains": ["local.example"], "path": "direct"},
          {"service": "telegram", "path": "tgws",
           "policy": {"strategies": ["tgws", "vpn"]}}
        ]
      },
      "vpn-only": {
        "rules": [{"domains": ["work.example"], "path": "auto"}],
        "policy": {"strategies": ["vpn", "node:backup"], "exhaustion": "block"}
      },
      "no-vpn": {
        "rules": [{"domains": ["lan.example"], "path": "auto"}],
        "policy": {"strategies": ["direct", "zapret"], "exhaustion": "block"}
      }
    }
  }
}
```

Патч заменяет словарь `routing_profiles` целиком, поэтому в примере полностью сохранены все правила `default` (включая VPN-исключение bank, direct для local и Telegram) и оба других профиля `vpn-only`/`no-vpn`; изменена только политика `default`. Для точечной правки через клиент читайте текущий `routing_profiles` из `settings.get`, измените только поле `policy` нужного профиля и передайте полный словарь обратно. Смена `routing_active` переключает профиль; история отказов привязана к активному профилю (digest правил/политики), сети, назначению, транспорту и порту и не переносится на новый профиль или другое назначение. Первый пример с `automation.preset=automatic` и `reachability.mode=all_captured` показывает неизвестные назначения; в других режимах политика не расширяет захват и не обходит `unknown_destinations=default_path` или исключения.

### Границы и диагностика политики

- `direct` и активный `zapret` — один физический прямой транспорт. Второй шаг пропускается с причиной `same_transport_interceptor`, а не считается независимым резервом. Не установленный/не запущенный модуль даёт `module_unavailable`. Глобальный переключатель Zapret для отдельного соединения не меняется.
- `vpn` использует существующий движок. `node:<id>` допустим только для уже авторизованного и настроенного альтернативного выхода (`permitsExit`, пул/разрешения, срок, протокол) и при разрешённых автоматикой `select_node`/`switch_node`/`multi_node`, без `ask_before_switch` и без закрепления узла, при `pool.max_ready > 1`; запрет автоматики даёт `node_selection_disabled`, неизвестный узел — `node_unauthorized`, разрешённый но не настроенный или неподходящий по транспорту — `node_unavailable`.
- `tgws` допустим только для сервиса Telegram в контексте поддерживаемого клиента и запущенного модуля tg-ws-proxy. В общем захваченном потоке relay он пропускается (`tgws_client_scoped` или `tgws_module_unavailable`), а следующий `vpn` применяется только к попавшему в ядро трафику. Произвольная пересылка на MTProto-порт не выполняется.
- Явное VPN-only правило при потере VPN запрещает и прямое соединение, и прямую пробу; политика не возвращает `direct`. Полный TUN также запрещает прямой путь. Ручной режим или профиль без автоматического выбора (`select_path=false`) не применяют политику и не переключают путь, включая статическую сборку движка. `fallback=false` оставляет только первый объявленный шаг (даже недоступный или после cooldown) и не переключается на следующий; `active_checks=off` не создаёт пробы. Для правил `process`/`game_port` с политикой статическая сборка использует безопасный разрешённый путь вместо общего relay, поскольку relay не получает доверенный процесс/игровой контекст. Аудит и health-пробы пропускают прямой путь для VPN-only политики.
- Сбой одного назначения влияет только на новые соединения этого назначения. Уже открытые потоки закреплены и не перемещаются. После `failure_threshold` кандидат получает cooldown; при `return=true` после cooldown разрешена не более чем одна ограниченная пробная попытка на назначение и кандидата (остальные новые потоки остаются на здоровом резерве; по таймауту попытка освобождается), восстановление подтверждается `recovery_successes` успехами. Возврат к `direct` дополнительно требует `restore_direct=true`. Память ограничена (4096 назначений на сессию), синхронизирована и сбрасывается при смене сети/покрытия или `reachability.reset`.
- `reachability.explain` возвращает `effective_policy` (источник `profile`/`rule`, шаги, пороги, `skipped` с причинами, `primary`, `allowed`, `reason`, состояние кандидатов) и `decision_source=profile_policy`. `routing.state.profile_policy` и `reachability.status.effective_policy` показывают действующую политику активного профиля. Диагностика читает те же чистые правила, что и планирование нового потока, без сети и без побочных эффектов.

## Игры и ограничения

Правило `process` зависит от определения процесса движком и применяется к захваченному трафику. Для приложений с поддержкой SOCKS5 можно указать отдельный свободный `game_port` и настроить приложение на 127.0.0.1 с этим портом. Само создание профиля не перехватывает все соединения ОС.

В режиме полного TUN правила профиля direct и zapret ограничены для предотвращения зацикливания. Для примера выше отключите полный TUN или выберите VPN для Discord.

# Маршрутизация по назначениям (reachability)

Адаптивная маршрутизация выбирает путь (direct/proxy) для каждого назначения
отдельно: auth-трафик сервиса, CDN и игровой матч могут идти разными путями в
одном процессе игры. Решение принимает ядро по наблюдениям и пробам; действующий
матч сохраняет свой исходящий адрес при смене предпочтения (соединение не
разрывается, движок не перезапускается).

Функция включается данными через `settings.patch`. Списка exe, привязки к
провайдеру, геолокации и обязательного облака нет.

## Режимы

| Режим | Описание |
|---|---|
| `off` | Прежний контур (статические правила). Значение по умолчанию для старых установок без объекта `reachability`. |
| `profiles` | Маршрутизация по профилям назначений (`routing_profiles` + `routing_active`). |
| `all_captured` | Профили плюс остаточный пользовательский трафик, разрешённый действующей политикой. Не путать с VPN-режимом `all`. |

`active_checks` принимает только `off`/`configured`.

## Включение

Пример патча (учитываются `operation_id` и `expected_config_rev`; остальные
словари сохраняются):

```json
{
  "operation_id": "enable-reachability-1",
  "expected_config_rev": 3,
  "patch": {
    "reachability": {
      "mode": "profiles",
      "persist": true,
      "active_checks": "configured",
      "max_entries": 8192,
      "probe_workers": 2,
      "probes_per_minute": 12,
      "udp_idle_seconds": 120,
      "prefer_direct": true
    },
    "routing_catalog": {"arena": ["auth.arena.example", "cdn.arena.example"]},
    "routing_profiles": {
      "gaming": {
        "name": "Игры",
        "rules": [
          {"service": "arena", "process": "arena.exe", "game_port": 10830, "path": "auto"},
          {"domains": ["billing.arena.example"], "path": "vpn"}
        ]
      }
    },
    "routing_active": "gaming"
  }
}
```

Активация через CLI:

```sh
bypass-ctl set -data-dir <каталог> -patch-file patch.json -expected-rev 3 -operation-id enable-reachability-1
```

Лимиты: `max_entries` 256–16384, `probe_workers` 1–4, `probes_per_minute`
1–60, `udp_idle_seconds` 30–600. Неизвестные ключи, неверные типы, дробные
лимиты отклоняются до записи; проверяется весь будущий документ, включая
неактивные профили.

## Отключение

Режим `off` возвращает прежний контур. Если у правила auto есть только процесс или порт, укажите домен или замените путь в том же патче. Пример для профилей с доменами приведён ниже.

```json
{
  "operation_id": "disable-reachability-1",
  "expected_config_rev": 4,
  "patch": {
    "reachability": {"mode": "off"},
    "routing_active": ""
  }
}
```

При `persist=false` прежний кеш `reachability.v1.json` удаляется после
успешного применения настройки. Выключение не оставляет служебных входов.

## Приоритеты решения

Порядок применения (план §2):

1. Служебные входы, защита от рекурсии, ограничения TUN, kill switch, запрет
   утечки и `block`. Direct для full VPN через auto/DNS/пробу получить нельзя.
2. При обычном изменении доказательств уже открытый поток сохраняет путь.
   Явный stop, аварийное отключение, новый запрет или потеря безопасного пути
   сильнее закрепления.
3. Для новых соединений: строгие правила активного профиля, затем явные
   пользовательские маршруты. Внутри группы — самое длинное совпадение DNS-
   суффикса или IP-префикса, затем игровой вход, затем процесс. Точный IP —
   /32 или /128. Отдельный `block` имеет высший пользовательский приоритет.
4. Специальные политики Zapret, TGWS и закреплённые назначения VPN сохраняются.
   Явный `auto` профиля может заменить встроенную рекомендацию, но не принудительный
   `vpn`.
5. Затем auto по назначению, игровому входу, процессу, общему охвату.
6. Оба компилятора (Xray и sing-box) потребляют один упорядоченный список
   матчеров без пересортировки по типу внутри генераторов.

В режиме profiles можно указать домен, процесс или игровой порт. Пример правила для приложения с SOCKS5 — `{"game_port":10830,"path":"auto"}`. Настройте клиент на 127.0.0.1:10830. В режиме полного туннеля адаптивный прямой выход отключён. Внутренний тестовый исполнитель не обслуживает auto. Перед проверкой соединений убедитесь, что `effective_mode` соответствует запрошенному режиму.

## Наблюдения и ограничения

- Для новых соединений сохраняются раздельные решения по сети, политике, узлу, адресу, порту и протоколу. Одинаковое назначение в одном профиле использует общую историю. Распознавание процесса зависит от ОС и движка.
- Только обращения к явно заданным именам auto по TCP/443 могут вызвать отдельную проверку HTTPS. В режиме `active_checks: off` подсистема работает пассивно. Успех сайта не переносится на игровой UDP. Смена доказательств не изменяет конфигурацию движка. Применение нового профиля, остановка или потеря сети могут оборвать поток.
- Входящий UDP ASSOCIATE закрепляется за локальным источником. Для каждого назначения создаётся отдельный исходящий ASSOCIATE через выбранный служебный SOCKS-вход движка. Ответы идут через тот же сокет до закрытия control или истечения idle. Фрагменты SOCKS отбрасываются.
- Молчание UDP не доказывает блокировку. Для сервера без надёжного сигнала отказа используйте явный путь vpn. Наличие UDP на удалённом узле зависит от транспорта.
- Ядро может повторить TCP CONNECT на резервном выходе до подтверждения входящего подключения. После начала передачи данные не повторяются. Если движок подтвердил CONNECT до ответа сервера, текущее подключение может потребовать повтора клиентом.

## Наблюдение и управление

```sh
bypass-ctl reachability status  -data-dir <каталог>
bypass-ctl reachability explain -data-dir <каталог> -host game.example -port 10830 -transport tcp
bypass-ctl reachability reset   -data-dir <каталог> -operation-id reset-1 -scope all
```

`explain` — чистое чтение: без DNS, записи и сетевого соединения. Для
неизвестного контекста возвращается `unknown` без выдуманной диагностики.
Входные адреса не пишутся в аудит открытым текстом.

## Хранение и приватность

Кеш `reachability.v1.json` живёт в каталоге состояния профиля отдельно от
`state.json`; обновления статистики не двигают `config_rev` и журнал
пользовательских операций. На диск сохраняются только HMAC канонических ключей
(локальный секрет), выбранные пути, состояния и метки времени; активные потоки, пароли, PID, пути к
программам и открытые адреса не сериализуются. При недоступности секрета кеш
работает только в RAM.

## Режимы автоматики (`automation`)

Автоматика ядра описывается одним объектом настроек `automation` (ключ
`settings.get` / `settings.patch`). Три пресета:

| Пресет | Смысл |
| --- | --- |
| `manual` | Каталог не используется, неизвестное назначение идёт по `default_path`; выбор пути/узла/стратегии, самолечение модулей, активные проверки и подтверждение скорости выключены; пассивные наблюдения включены только явными overrides. Закрепления, запреты, `block` и VPN-only соблюдаются всегда. |
| `profile` | Только явные правила профиля (`routing_profiles`) и ручные маршруты; автоматического выбора пути и узла нет. |
| `automatic` | Автоподбор пути, каталог, самолечение только разрешённых модулей, активные проверки в режиме `configured`, подтверждение скорости `on_suspicion`, выбор узла из пула (не более `pool.max_ready`, по умолчанию 2). |

Каждый переключатель имеет `desired`, `effective`, `source`
(`preset` < `global` < `profile` < `rule` < `capability` < `safety`) и
`reason`; запрет более сильного источника важнее включения слабого, а
ограничения среды (`capability`, `safety`) сильнее пользователя.
`settings.get` возвращает нормализованный `automation` и представление
`switches`.

Пример включения полной автоматики (значения `overrides` — только явные
отклонения от пресета):

```json
{
  "automation": {
    "version": 1,
    "preset": "automatic",
    "default_path": "direct",
    "overrides": { "notify_switches": true },
    "budget": "balanced",
    "pool": { "allow": ["node-a", "node-b"], "max_ready": 2 },
    "capture": "existing"
  }
}
```

Запрет автоматической смены пути и узла (ручной режим, ничего не
переключается само):

```json
{ "automation": { "version": 1, "preset": "manual", "default_path": "direct" } }
```

Блокировка автосмены при сохранении остальной автоматики — явные overrides
поверх `automatic`:

```json
{
  "automation": {
    "version": 1,
    "preset": "automatic",
    "default_path": "direct",
    "overrides": { "switch_node": false, "ask_before_switch": true }
  }
}
```

Смена `preset` не стирает `overrides`, пока в патче не передан
`"reset_overrides": true`. Несовместимые значения в одном патче или
противоречие между старым `reachability.mode` и `automation.preset` дают
`INVALID_PARAMS` без сохранения. Старые состояния мигрируют идемпотентно:
`profiles` → `profile`, `all_captured` → `automatic`, `off` без встроенного
резерва → `manual`, `off` с резервом → `automatic` с
`unknown_destinations: "auto"`; исходные `reachability`/`routing_profiles`
сохраняются в `automation_backup`.

Бюджет диагностических загрузок за скользящий час: `passive` — 0,
`economy` — 2 МиБ, `balanced` — 10 МиБ, `extended` — 50 МиБ
(`budget_bytes` в `reachability.status`).

## Каталог сервисов (v1)

Ключ настроек `service_catalog` (`settings.get` / `settings.patch`) задаёт
пользовательский слой поверх встроенного каталога: группы сервисов, matchers,
класс трафика, доверенные механизмы, упорядоченную цепочку `ordered_paths`,
`fallback` и `probe_policy`. Формат версионируется (`version: 1`); ревизия
каталога (первые 16 hex sha256) возвращается в `settings.get`. В каталоге нет
команд и путей запуска: только данные сопоставления и идентификаторы
механизмов из allow-list (`direct`, `proxy`, `vpn`, `zapret`, `tgws`, `xray`).
`settings.patch` принимает объект целиком (пользовательский слой заменяется
новым значением ключа; отсутствие ключа — встроенный каталог).

Встроенные группы: `proxy`, `youtube`, `discord`, `telegram`, `audit` и
демо-группа `demo_media` (домен `demo.invalid`, цепочка `["zapret","vpn"]`,
`fallback: "vpn"`). Планировщик оценивает группы классов `stream` и
`messenger`: для `stream` с первым путём `zapret` при выключенном/упавшем
zapret и включённом `xray_stream_fallback` выбирается `fallback`; цепочка с
первым путём `vpn`/`proxy`/`direct` фиксирована данными. Старые ключи
(`youtube_via_vpn`, `discord_via`, `telegram_mode`, `routing_profiles`)
продолжают работать и управляют встроенными stream/messenger группами; их
цепочку через каталог менять нельзя — только старыми ключами.

Формат (переопределение цепочки демо-группы и добавление новой группы):

```json
{
  "service_catalog": {
    "version": 1,
    "groups": [
      { "id": "demo_media", "ordered_paths": ["vpn"] },
      {
        "id": "custom",
        "name": "Custom",
        "class": "stream",
        "matchers": { "domains": ["custom.example"], "suffixes": ["cdn.custom.example"] },
        "ordered_paths": ["vpn"],
        "fallback": "vpn",
        "probe_policy": { "paths": ["vpn"] }
      }
    ]
  }
}
```

- `groups`: группа с существующим `id` переопределяет переданные поля
  (`ordered_paths`, `fallback`, `matchers`, `class`, `name`, `keywords`,
  `probe_policy`, `requires`); новый `id` добавляет группу (`class` по
  умолчанию `stream`; `matchers` и `ordered_paths` обязательны).
  `mechanisms` выводятся из `ordered_paths`, если не заданы; `fallback` по
  умолчанию — последний путь цепочки.
- `remove`: список `id` удаляемых групп (`demo_media` и пользовательские;
  встроенные `youtube`/`discord`/`telegram`/`proxy`/`audit` удалить нельзя).
- matchers: `domains` (точное имя), `suffixes` (суффикс), `ips` (адрес →
  `/32` или `/128`), `cidrs`, `protocols` (`tcp|udp|any|https|http|tls|mtproto`),
  `ports` (1..65535), `port_ranges` (`"1000-2000"`, `from <= to`, границы
  1..65535), `processes`, `game_ports` (1024..65535); нужен хотя бы один matcher.
- Компиляция в генераторы (не-legacy/пользовательские группы; правила идут в
  тот же outbound/путь группы, что и доменные, поэтому цепочка
  `ordered_paths`/`fallback` не рвётся):

  | Matcher каталога | Xray `routing.rules` | sing-box `route.rules` |
  | --- | --- | --- |
  | `domains` (точное) | `domain: ["name"]` (сырое имя) | `domain: ["name"]` |
  | `suffixes` | `domain: ["domain:name"]` | `domain_suffix: ["name"]` |
  | `ips` / `cidrs` | `ip: ["addr/32"|"/128", "cidr"]` | `ip_cidr: [...]` |
  | `ports` / `game_ports` | `port: "443,10830"` | `port: [443, 10830]` |
  | `port_ranges` | `port: "1000-2000"` | `port_range: ["1000:2000"]` |
  | `protocols` | `network: "tcp"|"udp"|"tcp,udp"` | `network: ["tcp","udp"]` |
  | `processes` | `processName: ["arena.exe"]` | `process_name: ["arena.exe"]` |

  `https`/`http`/`tls` дают `tcp`, `mtproto` — `tcp,udp`, `any` снимает
  ограничение сети. `game_ports` компилируются как порты и добавляют `udp`
  (если протокол явно не задан только как `tcp`). Правила не-доменных
  matchers вставляются после строгих пользовательских/приоритетных правил и
  `block`-профиля — общее правило процесса/порта не маскирует строгий
  VPN/block. Встроенная `demo_media` с чисто доменным описанием сохраняет
  прежний вид правил (golden-конфиги не изменились).
- Строгая проверка: неизвестный механизм/класс/протокол, пустой `id`,
  `ordered_paths` или `matchers`, `fallback` вне цепочки, `ordered_paths` вне
  `mechanisms`, shell-подобные строки (`;`, `|`, `$`, пробелы в путях),
  wildcard/схемы в доменах, пути в именах процессов, пустой/подозрительный
  процесс, невалидный IP/CIDR, порт вне 1..65535, диапазон `from > to` или не
  вида `from-to`, неизвестные поля JSON и matchers, неверная версия, дубликаты
  `id` → `INVALID_PARAMS` без сохранения.

Пример группы с `ip_cidr` + портом + протоколом + процессом + игровым портом:

```json
{
  "service_catalog": {
    "version": 1,
    "groups": [
      {
        "id": "gamer",
        "name": "Игры",
        "class": "stream",
        "matchers": {
          "domains": ["exact.example"],
          "suffixes": ["cdn.example"],
          "ips": ["203.0.113.10"],
          "cidrs": ["198.51.100.0/24"],
          "protocols": ["tcp", "udp"],
          "ports": [443],
          "port_ranges": ["1000-2000"],
          "processes": ["arena.exe"],
          "game_ports": [10830]
        },
        "ordered_paths": ["vpn"],
        "fallback": "vpn"
      }
    ]
  }
}
```

Пример смены цепочки демо-группы на `vpn` и обратно:

```json
{ "service_catalog": { "version": 1, "groups": [ { "id": "demo_media", "ordered_paths": ["vpn"] } ] } }
```

```json
{ "service_catalog": { "version": 1, "groups": [ { "id": "demo_media", "ordered_paths": ["zapret", "vpn"], "fallback": "vpn" } ] } }
```

Ограничения v1-среза: matchers не-legacy stream-групп (`domains`/`suffixes`/
`ips`/`cidrs`/`protocols`/`ports`/`port_ranges`/`processes`/`game_ports`)
компилируются в правила обоих генераторов Xray и sing-box
(`config.ServiceRoutes`, `config.XrayServiceRules`, `config.CompileSingServiceRules`).
Чистый матчер `servicecatalog.Matchers.Matches(Destination)` умеет IP/CIDR,
порт/диапазон, протокол, процесс и игровой порт; профильные правила
(`routing_profiles`) при ссылке на группу через `service` переносят домены,
суффиксы, IP и CIDR (`Catalog.Targets`), а процесс/игровой порт задаются
самим правилом профиля. При этом `AdaptiveSession.match` в демоне по-прежнему
выбирает путь по `routing_profiles` (домен/IP/процесс/игровой порт), а
порт/протокол-матчеры каталога действуют на уровне правил движка, не в
памяти адаптивного выбора — для них нужен явный профиль.

### Доверенный импорт каталога (пакет, подпись, откат)

Каталог можно обновлять не только правкой `service_catalog` через
`settings.patch`, но и **подписанным пакетом** с проверкой доверенного ключа,
размера, версии, sha256 и целостности. Импорт идёт RPC-методом
`service_catalog.import` (семейство `routing`, capability `routing`,
`op_type: mutate`) и CLI `bypass-ctl catalog import|rollback`. Источник пакета —
только локальный файл, переданный объектом `package`: URL, загрузка по сети и
встроенные ключи в production-код не зашиты.

**Формат пакета (JSON, строгий разбор `DisallowUnknownFields`):**

```json
{
  "format_version": 1,
  "catalog_version": 2,
  "publisher": "partner",
  "revision": "2026.12.21-1",
  "key_id": "partner-2026",
  "payload": {
    "version": 1,
    "groups": [
      {
        "id": "partner_stream",
        "name": "Partner Stream",
        "class": "stream",
        "matchers": { "domains": ["media.partner.example"] },
        "ordered_paths": ["vpn"]
      }
    ]
  },
  "sha256": "<64 hex: sha256 канонического JSON payload>",
  "signature": "<128 hex: ed25519-подпись канонического JSON payload>"
}
```

- `format_version` — версия формата пакета (сейчас `1`; иное значение —
  `bad_format`). `catalog_version` — целое ≥1, монотонно растёт у издателя
  (это не `version` внутри `payload` и не `version` эффективного каталога).
- `publisher`, `revision` — непустые строки до 128 байт без управляющих
  символов; `revision` здесь — ревизия издателя (строка), а `revision`
  эффективного каталога — первые 16 hex sha256 его содержимого.
- `key_id` — идентификатор ключа из файла доверенных ключей
  (`[A-Za-z0-9._-]`, до 64 символов).
- `payload` — пользовательский слой каталога в формате `service_catalog v1`
  (`{version, groups, remove?}`), применяется поверх встроенного каталога
  через обычный `Compile`.
- Канонический payload — компактный JSON с отсортированными ключами объектов
  (числа не переформатируются). `sha256` и `signature` считаются по этим
  байтам: `ed25519.Sign(priv, canonicalPayload)`; формат обеих строк — hex.
  Подписывающий хелпер `servicecatalog.Sign(payload, priv)` и
  `servicecatalog.BuildPackage(...)` ключей не содержат — приватный ключ
  передаёт вызывающий (в тестах — тестовый издатель).

**Проверки `servicecatalog.VerifyWithOptions` / `Verify`:**

| Код (`error.data.reason_code`, kind `VERIFY_FAILED`) | Когда |
| --- | --- |
| `too_large` | пакет больше 256 КиБ (по умолчанию), групп больше 64, суммарно matchers больше 8192 |
| `bad_format` | не JSON, лишние/неизвестные поля, лишние данные после пакета, неподдерживаемый `format_version`, пустые/некорректные `publisher`/`revision`/`key_id`, плохие hex-поля |
| `version_conflict` | `catalog_version` ниже текущей (downgrade запрещён; явный `AllowDowngrade` — только внутренний режим) или равна текущей, но содержимое другое (`revision` каталога не совпал) |
| `digest_mismatch` | `sha256` не совпадает с каноническим payload (подмена payload) |
| `no_trusted_key` | список доверенных ключей пуст или файл ключей отсутствует/пуст |
| `unknown_key` | `key_id` пакета не найден среди доверенных ключей |
| `bad_signature` | подпись ed25519 не проходит проверку доверенным ключом |
| `invalid_catalog` | подписанный payload не проходит обычную валидацию каталога |
| `compile_failed` | (проверка демона после `Verify`) matchers группы не ложатся в правила Xray/sing-box или правила не покрывают объявленный matcher |

Равная версия с тем же содержимым (`revision` эффективного каталога совпал)
принимается идемпотентно. После `Verify` демон **до сохранения** прогоняет
оба генератора: Xray — `config.BuildConfig` с `ServiceRoutes` из каталога;
sing-box — `config.CompileSingServiceRules` (та же чистая функция, что
вызывает `singConfig` в `cmd/bypass-manager`) и структурную проверку
покрытия `domains`→`domain`, `suffixes`→`domain_suffix`,
`ips/cidrs`→`ip_cidr`, `ports/game_ports`→`port`, `port_ranges`→`port_range`,
`protocols`→`network`, `processes`→`process_name` (непустые значения
ожидаемых типов). Полная сборка `singConfig` с `node.Compile` узла не
выполняется — она зависит от узла, а не от каталога.

**Где хранить доверенные ключи.** В каталоге данных профиля (`-data-dir`), вне
Git: `<data-dir>/service_catalog_keys.json`.

```json
{
  "keys": [
    { "key_id": "partner-2026", "public_key": "<64 hex: ed25519 public key>" }
  ]
}
```

Файл строгий (`DisallowUnknownFields`): только `keys:[{key_id, public_key}]`,
`public_key` — 32 байта ed25519 в hex, `key_id` уникальны. Приватный ключ
издателя в профиле не хранится и в пакет не входит. Нет файла/ключей —
импорт отклоняется `VERIFY_FAILED`/`no_trusted_key` без изменения состояния;
испорченный файл ключей — `VERIFY_FAILED`/`bad_format`.

**RPC `service_catalog.import`** (`operation_id` обязателен; идемпотентность —
через журнал операций: повтор с тем же `operation_id` и отпечатком возвращает
сохранённый результат, иной отпечаток — `OPERATION_CONFLICT`):

- `action: "import"` (по умолчанию) + `package: {...}` — проверить пакет,
  скомпилировать оба генератора, затем одним `Store.Save` записать
  `service_catalog` (payload), `service_catalog_meta`
  (`{format_version, catalog_version, publisher, revision, key_id, digest,
  source:"package"}`) и снимок прежнего состояния `service_catalog_backup`
  (`{catalog_present, catalog?, meta_present, meta?}`). Любая ошибка до
  `Save` (включая отсутствие ключей, `no_trusted_key`, `compile_failed`) —
  состояние и ревизия не меняются, намерение в журнал не пишется. После
  сохранения — `wakeRouting` и аннулирование pending-токенов
  `routing.respond`. Ответ: `{operation_id, action:"import", config_rev,
  catalog_version, revision, source:"package", publisher, key_id}`.
  Необязательный `expected_config_rev` проверяется до записи
  (`STALE_REVISION`).
- `action: "rollback"` — вернуть снимок `service_catalog_backup` одним
  `Store.Save` (прежние `service_catalog` и `service_catalog_meta`, снимок
  удаляется) и снова разбудить маршрутизацию. Ответ: `{operation_id,
  action:"rollback", config_rev, catalog_version, revision, source}`.
  Повторный откат без нового импорта — `INVALID_PARAMS` («нет снимка каталога
  для отката»); повтор того же `operation_id` идемпотентен. Ручной
  `settings.patch` ключа `service_catalog` сбрасывает метаданные пакета и
  снимок отката (чтобы откат не затёр ручные правки).

`settings.get` для `service_catalog` отдаёт эффективный каталог
`{version, revision, groups}` плюс метаданные: `source` (`builtin`|`user`|
`package`), `catalog_version` (0, если пакет не применялся), а для
применённого пакета — `publisher`, `key_id`, `package_revision`.

**CLI:**

```powershell
bypass-ctl catalog import -data-dir <каталог> -operation-id cat-1 -file pkg.json
bypass-ctl catalog rollback -data-dir <каталог> -operation-id cat-2
bypass-ctl settings -data-dir <каталог> -keys service_catalog
```

`catalog import` читает локальный JSON-файл пакета (не аргумент командной
строки) и передаёт его объектом `package`; `catalog rollback` файл не
принимает. Прежняя команда `bypass-ctl catalog -source ... -expected-rev ...
-operation-id ...` (обновление каталога узлов `catalog.update`) сохранена.

### Почему процесс с path=auto может выйти напрямую

Движок может применить правило процесса до передачи потока релею. В самом SOCKS-релее нет PID исходного приложения. Если передать `process` в `reachability.explain`, основной ответ моделирует этот контекст. Для потока, уже попавшего в релей, смотрите отдельно `relay_policy`.

- `process_available=false` означает, что релей знает адрес назначения без имени процесса.
- `relay_inactive` означает отсутствие активного релея. В режиме `profiles` для работы политики в релее требуется совпадение по цели (`no_matching_target_rule`).
- В режиме `all_captured` наследование политики для неизвестных целей требует `select_path` и `unknown_destinations=auto`. Иначе выводится `select_path_disabled` или `unknown_destinations_not_auto`. При `default_path` действует настроенный путь по умолчанию.
- При активной политике `decision` показывает выбор и пропуски стратегий. Поле `vpn_skip` уточняет запрет прокси, прямой основной выход или отсутствие UDP. Запрет автоматического переключения узлов ограничивает выбор альтернативного узла, но сам по себе не запрещает стратегию `vpn` через текущий узел.

Для обязательного VPN по процессу задайте явный `path: "vpn"`. Проверка решения релея не подтверждает фактический внешний IP приложения.
