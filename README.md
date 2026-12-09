# bypass-manager

Общее кроссплатформенное ядро для приложений обхода блокировок одного автора:

- **bypass-tray** — Windows («Обходы»): https://github.com/Blazeeers/bypass-tray
- **bypass-omarchy** — Linux/Omarchy: https://github.com/Blazeeers/bypass-omarchy

Идея: одно чистое ядро на Python (логика конфигов Xray, профили, подписки,
проверки здоровья, журнал, обновления) и платформенные адаптеры (служба, обход
DPI, TUN, элевация, трей). Оба приложения собираются поверх ядра, загрузки
компонентов — через единый манифест с закреплёнными версиями и sha256.

## Статус

PLAN.md v2 (правки из [issue #1](https://github.com/Blazeeers/bypass-manager/issues/1)
учтены). Готово: фазы 0.1 + 0 (скелет: трёхслойная структура
`core/domain` / `core/services` / `platforms`, `core/domain/links` —
разбор vless/vmess/trojan/ss и подписок, манифест с проверенными sha256,
валидатор, CI ubuntu+windows, Python 3.10–3.13) и фаза 1 (загрузчик
компонентов: `core/services/manifest` — sha256 до публикации, атомарная
замена, лок-сериализация, бэкапы; манифест закреплён полностью, 0 TODO).

**Монорепо** (решение 09.12.2026, D-016): приложения вендорены в
`apps/bypass-tray` (v2.0.3.1) и `apps/bypass-omarchy` (v4.1.2); исходные
репозитории заморожены. Общий CI гоняет все сьюты: ядро (матрица),
tray (windows), omarchy (ubuntu).

- План подготовки — [PLAN.md](PLAN.md)
- Реестр готовых функций и фаз — [STATUS.md](STATUS.md)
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
