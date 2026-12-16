# W2 elevated-исполнение — состояние для аудита

Дата: 2026-12-16 · ветка `Go-migration` · назначение: фиксация «сделано / не
сделано» по W2 (повышенные TUN/службы через хэлпера) для стороннего аудита.
Корневая причина живого сбоя найдена и зафиксирована ниже; **исправлена на
уровне кода** (R07/R08, см. раздел 6), живое исполнение — после R09 и согласия
владельца.

## 1. Что построено (код; CI green на каждом шаге)

| Слой | Файлы | Коммит | Суть |
|---|---|---|---|
| Ядро хэлпера | `internal/helper/helper.go` | `825f64a` | фиксированные операции (`tun_create`/`tun_remove`/`service_start`/`service_stop`), LF-JSON протокол, отказ произвольных команд |
| Канал демон↔хэлпер | `internal/helper/channel.go` | `d4317e7` | `ChannelServer` (сокет `127.0.0.1` + токен, Accept с auth, Request/Result) + `ChannelClient` |
| UAC-запуск | `internal/platform/windows/uac.go` | `1f6f22a` | `LaunchHelperElevated` (`ShellExecuteW "runas"`, аргументы `-socket/-token`); отказ UAC — ошибка |
| Интеграция демона | `internal/platform/windows/delegate.go` | `8032561` | `DelegateElevatedOp` (ChannelServer → UAC-запуск → Accept → Request/Result) + `ElevatedLauncher` |
| TUN-бэкенд wintun | `internal/platform/windows/wintun.go` | `4e2d546` | загрузка `wintun.dll` (`LoadDLL`+`FindProc`), создание с маркером владельца, честный отказ удаления |
| Триггер (IPC) | `contracts/ipc/v1/registry.json`, `internal/daemon/{server.go,registry.go}` | `b000332` | метод `system.elevated` (35-й) + DI `daemon.ElevatedOpExecutor` |
| Триггер (CLI) | `cmd/bypass-ctl/main.go` | `3e22c52` | `bypass-ctl elevated -operation/-name` |
| Бандлинг wintun | `cmd/pack/main.go`, `third_party/wintun/LICENSE.txt` | `469f660` | `bin/wintun.dll` + `bin/wintun.LICENSE.txt` в комплект на Windows |

## 2. Что проверено

- Офлайн-тесты каждого слоя (helper/channel/uac/delegate/wintun/trigger) — PASS.
- CI green на каждом коммите (Go CI + Process tests).
- Сборка комплекта: манифест содержит `bin/wintun.dll` (sha256 `e5da8447…`) + лицензию.
- `wintun.dll` 0.14.1: sha256 zip `07c25618…` сверен с wintun.net; подпись DLL
  **Valid, CN=WireGuard LLC**; лицензия (Prebuilt Binaries License, п.3.d)
  разрешает распространение вместе с ПО, использующим Permitted API (`wintun.h`).
- На ПК владельца (read-only): драйвер **Wintun RUNNING**; Tailscale TUN
  («Tailscale Tunnel») Up — защищён маркером `bypass-tun`; прокси владельца
  (`foreign`) не тронут.

## 3. Что НЕ сделано / заблокировано (реальное исполнение)

- **Реальное `tun_create` НЕ выполнено.** Два живых вызова
  `bypass-ctl elevated … -operation tun_create` упали с
  `accept tcp 127.0.0.1:<port>: i/o timeout` (демон не дождался хэлпера).
- **Корневая причина (подтверждена по коду, НЕ исправлена):**
  `LaunchHelperElevated` (`uac.go`) формирует аргументы
  `-socket <адрес> -token <токен>` **без подкоманды `helper`**. Диспетчер ролей
  `cmd/bypass-manager/main.go run()` — `switch args[0] { … case "helper":
  runHelper(…) ; default: «неизвестная команда» → exit 2 }`. При
  `args[0] == "-socket"` срабатывает `default` → выход с кодом 2: консольное окно
  «мигает», процесс сразу завершается, хэлпер не подключается к каналу → у демона
  Accept-тайм-аут. Это полное объяснение обоих сбоев.
- Тип туннеля `wintunTunnelType = "bypass-tun"` не подтверждён под драйвер
  владельца (`wintun.h` не определяет тип; это свободная строка вызывающего).
- Служба `bypass-manager` не установлена → `service_start/stop` непроверяемы без
  тестовой установки службы.
- Удаление TUN — честный отказ: в API wintun нет удаления одного адаптера
  (`WintunDeleteDriver` удаляет весь драйвер — задел бы Tailscale, высокий риск,
  исключён). Остаточный адаптер `bypass-tun*` приемлем владельцем (снимается
  вручную через Диспетчер устройств).
- Высокий риск (маршруты/DNS/драйверы/перезагрузка) не выполнялся (решение
  владельца).

## 4. Исправление корневой причины (ВЫПОЛНЕНО на уровне кода — R07/R08)

- `uac.go` / `LaunchHelperElevated`: подкоманда передаётся — `HelperParams`
  формирует `helper -socket <адрес> -token <токен>` (роль первой, экранирование
  Windows); коммит `40e3624` (R07). Тесты: `TestLaunchHelperElevatedParams`
  (исправленный формат), `TestHelperRoleRoundTrip` (формирователь + диспетчер +
  фиктивный Backend), `TestOldHelperParamsExit2` (старый набор → код 2).
- Типизированные фазы отказа: `PhaseError` (launch/connect/operation) →
  `daemon.ElevatedError` → коды контракта (PERMISSION_DENIED / INTERNAL_ERROR /
  OUTCOME_UNKNOWN); предел ожидания операции после аутентификации (`opTimeout`).
- R08 (`9c2eeb3`): владение wintun — дескриптор создателя удерживается до
  подтверждённой остановки (раннее закрытие удаляло адаптер); `tun_remove`
  закрывает ровно один раз; ADR-021.
- После исправления: повторить живой вызов `system.elevated {tun_create}` с
  UAC-согласием владельца (R09/W2); проверить создание адаптера `bypass-tun0`,
  что Tailscale не тронут, и наблюдение эффекта (не только exit code).

## 5. Границы безопасности (сохранены на всех шагах)

- Демон непривилегирован; elevated — только через хэлпера (UAC «runas»).
- Произвольные команды не выполняются — фиксированный enum операций.
- Маркер `bypass-tun`: чужие TUN (Tailscale) не затрагиваются.
- Отказ UAC/бэкенда — ошибка без ложного успеха.
- `wintun.dll` не коммитится в Git (вход сборки, `bin/` игнорируется);
  лицензия — `third_party/wintun/LICENSE.txt` (атрибуция, п.3.c).