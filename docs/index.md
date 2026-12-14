# Указатель — bypass-manager

Навигационный хаб репозитория: что уже работает, что проектируется и с чего
начать.

## Что это

bypass-manager — кроссплатформенное ядро для приложений обхода DPI и
блокировок (генерация конфигов Xray, разбор ссылок, health-проверки,
обновления) и два клиента: **bypass-tray** (Windows) и **bypass-omarchy**
(Linux/Omarchy). Подробности — [README](../README.md).

## Текущее состояние

| Область | Состояние |
|---|---|
| Python-ядро (`src/`, `packages/`, `apps/`) | работает, версия 0.2.0, стабильным релизом не объявлено; эталон поведения — [docs/go/BASELINE.md](go/BASELINE.md) |
| Go-ядро (`go/`) | в разработке по плану [docs/GO-PLAN.md](GO-PLAN.md): каркас модуля, CLI (`version`/`help`/`serve`), тесты зелёные; большинство карточек плана не начато |
| Целевые ОС | Linux x86_64 (Omarchy), Windows x86_64 (Tray); минимальные версии и варианты установки уточняются в A03 |

## Точки входа

- План разработки: [docs/GO-PLAN.md](GO-PLAN.md) — фазы A–K, карточки A01–K04.
- Журнал выполнения: [progress/tasks.tsv](progress/tasks.tsv); входная точка
  новой сессии — [progress/NEXT.md](progress/NEXT.md).
- Документация Go-реализации: [docs/go/](go/README.md).
- Контракты Python-ядра (эталон): [docs/CONTRACT.md](CONTRACT.md),
  [docs/IPC.md](IPC.md).

## Установка для разработчика

Python-ядро (нужен Python ≥ 3.10):

```bash
python -m venv .venv
# Windows: .venv\Scripts\activate · Linux: source .venv/bin/activate
pip install -e ".[dev]"
python -m pytest
ruff check src tests tools
```

Go-ядро (команды выполняются из каталога `go/`):

```bash
go build ./...
go test -count=1 ./...
go run ./cmd/bypass-manager version
```

Полный маршрут от клонирования до smoke — [docs/go/DEVELOPMENT.md](go/DEVELOPMENT.md).
Команд, которых ещё нет, не ждать: `cmd/bypass-ctl` появится в C03,
`cmd/devcheck` — в B03, `cmd/bypass-updater` — в I03.

## Ограничения

- Python-реализация — эталон: не удалять и не перемещать без отдельного
  этапа миграции (QWEN.md).
- Race-детектор недоступен на рабочей машине Windows (нет gcc/cgo); гонки
  проверяются в CI на Linux.
- Системные испытания (фазы H, I01, K01) — только на одноразовых VM со
  снимками, не на рабочей машине (GO-PLAN §1).
- Секреты (профили, ссылки подписок, ключи) не логируются и не коммитятся.

## Как сообщить об ошибке

- Дефекты и предложения — через GitHub Issues репозитория, с приложением
  минимального воспроизведения и без реальных профилей и ключей.
- Уязвимости безопасности — порядок описан в [SECURITY.md](../SECURITY.md).