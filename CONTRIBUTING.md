# Участие в разработке

## Ветки

- Рабочая ветка Go-ядра — `Go-migration`; `main` — эталонная Python-реализация.
- Без явной просьбы владельца: не выполнять push, не сливать ветки, не
  публиковать релизы.

## Настройка

См. раздел «Установка для разработчика» в [docs/index.md](docs/index.md):
Python-ядро (venv + `pip install -e ".[dev]"` + pytest/ruff) и Go-ядро
(команды из `go/`).

## Правила

- Go: форматирование gofmt, команды из `go/`; Python: ruff.
- Тесты офлайн по умолчанию; секреты не логировать, не коммитить, не
  передавать через аргументы процессов.
- Каждую функцию подтверждать тестами; не создавать фиктивные реализации;
  не отмечать пропущенные тесты успешными.
- Изменение публичного контракта, формата хранения или границы привилегий —
  через ADR ([docs/go/adr/TEMPLATE.md](docs/go/adr/TEMPLATE.md)).
- Прогресс работы вести в [docs/progress/](docs/progress/NEXT.md)
  (tasks.tsv, NEXT.md); обновлять перед завершением сессии.

## Проверки

Из каталога `go/`: `gofmt -l .` (пусто), `go vet ./...`,
`go test -count=1 ./...`. Из корня: `python -m pytest`,
`ruff check src tests tools`. Подробности —
[docs/go/DEVELOPMENT.md](docs/go/DEVELOPMENT.md) и
[docs/go/TESTING.md](docs/go/TESTING.md).