# Первый запуск ядра

Проверим связь с локальным процессом без VPN-сервера и изменений маршрутов. Команды для второго окна выполняйте из того же каталога.

Нужен **Go 1.27** (`go.mod`, CI берёт версию оттуда). Поддерживаются **Linux amd64** и **Windows amd64**; для linux/arm64 проверяется только сборка (рантайм движков ARM64 не поддерживается). Все команды — из корня репозитория; для проб используйте отдельный каталог профиля.

```sh
git clone --branch Go-migration --single-branch https://github.com/Blazeeers/bypass-manager.git
cd bypass-manager
go build -trimpath -o bin/ ./cmd/...
```

## Linux

```bash
./bin/bypass-manager serve -data-dir "$PWD/.run/demo"
# во втором терминале:
./bin/bypass-ctl status -data-dir "$PWD/.run/demo" -timeout 5s
```

## Windows

```powershell
.\bin\bypass-manager.exe serve -data-dir "$PWD\.run\demo"
# во втором окне:
.\bin\bypass-ctl.exe status -data-dir "$PWD\.run\demo" -timeout 5s
```

`status` возвращает `hello` и `health`. `health.status = "ok"` означает готовность хранилища и диагностического worker'а; при `degraded` смотрите `health.readiness.storage`, `health.readiness.worker`, `health.readiness.config`, `health.readiness.session` и `health.session`. На Linux транспорт — Unix-сокет, на Windows — TCP на `127.0.0.1` с токеном сеанса; адрес и токен лежат в `endpoint.json` каталога профиля (не публикуйте его). Остановка — **Ctrl+C** в окне демона. Второй экземпляр с тем же профилем получает отказ (профильная блокировка). `core.hello` согласует версии API и возвращает `capabilities`.

Для внешних движков положите `xray`/`sing-box` (`xray.exe`/`sing-box.exe` на Windows) и приватный `nodes.json` в каталог компонентов и запускайте демон с `-components <каталог>` — см. [docs/EXTERNAL.md](EXTERNAL.md). Закреплённые версии: Xray 26.11.9, sing-box 1.14.9, Wintun 0.14.1; перед запуском проверяется SHA-256. На Windows для TUN нужны `wintun.dll` рядом с бинарником (см. [docs/INSTALL.md](INSTALL.md)) и подтверждение UAC при запуске хелпера.


## Что проверить дальше

| Симптом | Что сделать |
|---|---|
| Клиент не находит ядро | Сверьте абсолютный путь к профилю и пользователя в обоих окнах. Оставьте первое окно открытым. |
| Каталог занят | Подключитесь к уже работающему процессу или выберите новый каталог для обоих окон. |
| Ответ есть, сайты открываются как раньше | Проверьте выбранный узел, состояние сеанса и способ захвата трафика. Один запуск `serve` только открывает API. |
| Путь не подтверждён | Выполните `doctor` вместо `status` с теми же аргументами. Проверьте контрольный адрес и наличие компонентов. |

Дальше подключите [свой узел](EXTERNAL.md), выберите [правила](routing-profiles.md) и проверьте результат через [диагностику](DEVELOPERS.md#update). Для установки комплекта и обновлений есть [отдельное руководство](INSTALL.md).
