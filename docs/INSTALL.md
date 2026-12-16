# Установка и передача ядра (QR16)

Ядро `bypass-manager` устанавливается и обновляется отдельно от GUI-приложений
(Tray, Omarchy). Оба приложения общаются с ядром только через публичный API v1
(`contracts/ipc/v1/registry.json`); прямого доступа к внутреннему состоянию нет.

## Зависимости

- Go 1.27 (сборка из исходников); для готового пакета — только ОС и каталог профиля.
- ОС: Linux (Unix-сокет) и Windows (TCP `127.0.0.1` с токеном сеанса).
- Внешние сетевые компоненты (Xray, sing-box) — отдельный комплект клиента;
  ядро только генерирует конфигурацию (ADR-017) и не поставляет бинарники.
  Обезличенные образцы, версии и условия распространения запрашиваются у владельца.
- Windows TUN (W2): `wintun.dll` (WireGuard LLC, Prebuilt Binaries License) — вход
  сборки, в Git не коммитится (`bin/` игнорируется). Скачайте wintun 0.14.1
  (`https://www.wintun.net/builds/wintun-0.14.1.zip`, sha256 zip
  `07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51`), файл
  `bin/amd64/wintun.dll` положите как `bin/wintun.dll`: `cmd/pack` на Windows кладёт
  его в комплект рядом с бинарником хэлпера (загрузка — из каталога исполняемого
  файла). Драйвер wintun должен быть в системе (его приносит Tailscale). Лицензия
  (п.3.d) разрешает распространение вместе с ПО, использующим wintun только через
  Permitted API (`wintun.h`); `LICENSE.txt` хранится в `third_party/wintun/` и
  включается в комплект (`bin/wintun.LICENSE.txt`).

## Пакет и контрольные суммы

```sh
pwsh -File tools/pack.ps1 -Out dist        # Windows: bin/*.exe + dist/
# или на Linux/macOS:
go build -trimpath -o bin/ ./cmd/...
go run ./cmd/pack -src bin -out dist
```

Артефакты в `dist/`: бинарники `bypass-manager`, `bypass-ctl`, `bypass-updater`
(на Windows также `bin/wintun.dll` и `bin/wintun.LICENSE.txt`), `manifest.json`
(платформа, архитектура, версия, API/схемы, длина и sha256 каждого файла) и
`checksums.txt` (sha256 на файл). Публичный релиз не создаётся — каталог
назначения выбирает вызывающая сторона. Проверка пакета: `go run ./cmd/devcheck parity`
(матрица) и сверка `checksums.txt` с `manifest.json`.

## Жизненный цикл

Все команды — из каталога профиля (`-data-dir`), отдельный каталог на экземпляр.

1. **Установка.** Распакуйте пакет в каталог ядра. Установочный скрипт не меняет
   системные настройки; первый запуск создаёт каталог профиля.
2. **Первый запуск.** `bypass-manager serve -data-dir <профиль>`. Готовность:
   `bypass-ctl status -data-dir <профиль>` → `health.status = "ok"`.
3. **Импорт.** `bypass-ctl transfer-import -data-dir <профиль> -path <файл>
   -expected-rev <n> -operation-id <id>` (опционально `-sha256` из анализа).
   Анализ без записи: `transfer-analyze`. Перенос старых приложений — через
   `internal/migration` (формат tray/omarchy), не подменяя действующий формат.
4. **Второй клиент.** Тот же профиль, другой процесс: `bypass-ctl` подключается к
   `endpoint.json` профиля. Второй экземпляр демона с тем же профилем получает отказ
   (профильный лок).
5. **Смена узла.** `connection.nodes` → `connection.select -node-id <id>
   -expected-rev <n> -catalog-rev <m> -operation-id <id>` → `connection.start`.
   Каталог обновляется `catalog.update -source <файл {rev,nodes}>`.
6. **Остановка.** `connection.stop -expected-rev <n> -operation-id <id>`; демон —
   Ctrl+C. Останов ждёт выхода процесса исполнителя сеанса.
7. **Обновление.** `bypass-updater serve -data-dir <профиль>/updater`; политика —
   `updater.policy.set`. Установка/возврат бинарников — фаза H (адаптер), в текущей
   сборке `updater.install`/`updater.rollback` возвращают `FEATURE_UNAVAILABLE`;
   логика транзакции проверяется режимом `-simulate`.
8. **Возврат (rollback).** Журнал установки хранит фазы и компенсации; A→B→A с
   компенсацией при плохом B покрыт тестами. Реальная смена бинарников — фаза H.
9. **Удаление.** Остановите демон, удалите каталог профиля (включая `endpoint.json`
   и журнал). Системные настройки ядро не меняет без явного сценария (QR02/W1).
10. **Повторная установка.** Распакуйте пакет, запустите с чистым каталогом профиля.

## Ограничения

- Реальное сетевое подключение и смена версии ядра через updater — не подключены
  (`updater.install`/`updater.rollback` → `FEATURE_UNAVAILABLE`); исполнитель сеанса
  (роль `engine`) подтверждает запуск и цепочку клиент→исполнитель→тестовая точка,
  но не заменяет внешний сетевой компонент.
- Изменения системных настроек (прокси/PAC/автозапуск, elevate, TUN, службы, DNS,
  перезагрузка) — только через контроллер QR02 (`tools/lab/`) и после явного
  подтверждения владельца; на рабочем ПК с активным прокси тестовый набор не
  перезаписывает действующие параметры.
- GUI-приложения (Tray, Omarchy) не меняются и не проверяются в этом репозитории.
- Матрица совместимости `contracts/parity.tsv`: 316 строк NOT_STARTED — backlog
  (старые приложения, GUI, реальные ОС-адаптеры); выходной код `devcheck parity`
  отражает покрытие.

Подробная карта готовности — [READINESS.md](progress/READINESS.md), решение о
передаче — [CORE-ACCEPTANCE.md](progress/CORE-ACCEPTANCE.md).