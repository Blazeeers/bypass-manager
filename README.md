# bypass-manager

Общее кроссплатформенное ядро для приложений обхода блокировок одного автора:

- **bypass-tray** — Windows («Обходы»): https://github.com/Blazeeers/bypass-tray
- **bypass-omarchy** — Linux/Omarchy: https://github.com/Blazeeers/bypass-omarchy

Идея: одно чистое ядро на Python (логика конфигов Xray, профили, подписки,
проверки здоровья, журнал, обновления) и платформенные адаптеры (служба, обход
DPI, TUN, элевация, трей). Оба приложения собираются поверх ядра, загрузки
компонентов — через единый манифест с закреплёнными версиями и sha256.

## Статус

Фаза 0 — скелет ядра (PLAN.md v2, правки из [issue #1](https://github.com/Blazeeers/bypass-manager/issues/1)
учтены). Готово: трёхслойная структура (`core/domain` / `core/services` /
`platforms`), первый модуль `core/domain/links` (разбор vless/vmess/trojan/ss
и подписок), манифест компонентов с проверенными sha256, валидатор, CI
(ubuntu + windows, Python 3.10–3.13).

- План подготовки — [PLAN.md](PLAN.md)
- Контракт API (черновик) — [docs/CONTRACT.md](docs/CONTRACT.md)
- Журнал решений — [docs/decisions.md](docs/decisions.md)
- Промт создания ядра — [PROMPT.md](PROMPT.md)

## Сборка и тесты

Python ≥ 3.10, зависимости только для разработки (pytest, ruff):

```bash
python -m venv .venv && .venv/bin/pip install -e ".[dev]"
.venv/bin/python -m pytest          # офлайн-тесты ядра
.venv/bin/ruff check src tests tools
.venv/bin/python tools/validate_manifest.py
```

## Лицензия

MIT — см. [LICENSE](LICENSE).

## Лицензия

MIT — см. [LICENSE](LICENSE).
