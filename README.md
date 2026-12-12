# bypass-manager

Общее кроссплатформенное ядро для приложений обхода блокировок одного автора:

- **bypass-tray** — Windows («Обходы»): https://github.com/Blazeeers/bypass-tray
- **bypass-omarchy** — Linux/Omarchy: https://github.com/Blazeeers/bypass-omarchy

Идея: одно чистое ядро на Python (логика конфигов Xray, профили, подписки,
проверки здоровья, журнал, обновления) и платформенные адаптеры (служба, обход
DPI, TUN, элевация, трей). Оба приложения собираются поверх ядра, загрузки
компонентов — через единый манифест с закреплёнными версиями и sha256.

## Статус

**PLAN.md v2 (правки из [issue #1](https://github.com/Blazeeers/bypass-manager/issues/1)
учтены) реализована полностью: фазы 0–6 завершены**, плюс хвосты после
них — делегирование wizard.py ядру FSM (D-058), ядерный store +
делегирование omarchy (D-059), примитивы распаковки/комплекта
(D-014/§5.4: `platforms/archives`, `platforms/setpublish`, хелпер
`platforms/archive_install` — оба приложения делегировали вендоренную
логику ядру, D-060). Журнал решений — [docs/decisions.md](docs/decisions.md)
(D-001…D-060); реестр готовности и актуальные числа —
[STATUS.md](STATUS.md) (источник правды о состоянии).

- **Ядро** (Python 3.10–3.13, stdlib): загрузчик манифеста с sha256 до
  публикации, суперсет конфигов Xray (golden-корпус + `xray -test` на обеих
  ОС), поведение (health/guard/panic/updates/transfer/presets/wizard-FSM),
  платформенные адаптеры Windows/Linux (службы, обход DPI, TUN, системный
  прокси, элевация, процессы, JSON-store), примитивы распаковки и
  атомарной замены комплекта, UI-контракт (CONTRACT + DESIGN-токены),
  docs/support — контракт для ИИ-агентов.
- **Версия**: 0.2.0 — подготовка готова (процедура в
  [docs/RELEASE.md](docs/RELEASE.md)); тег и публикация — после явного
  решения владельца. Открытые пункты трекера (C2-бутстрап, установка
  обновлений, Shell-шина, smoke-сборки, Authenticode) — в STATUS.md.
- **Тесты** (на 12.12.2026): ядро 1418+86 (офлайн; матрица CI
  ubuntu+windows × 3.10–3.13); omarchy 1536; tray — вендоренный сьют
  (CI на windows).
- **Монорепо** (решение 09.12.2026, D-016): приложения вендорены в
  `apps/bypass-tray` (v2.0.3.1) и `apps/bypass-omarchy` (v4.1.2); исходные
  репозитории заморожены. Общий CI гоняет все сьюты: ядро (матрица),
  tray (windows), omarchy (ubuntu).

Документы:

- План подготовки — [PLAN.md](PLAN.md)
- Реестр готовых функций и фаз — [STATUS.md](STATUS.md)
- Контракт API — [docs/CONTRACT.md](docs/CONTRACT.md)
- Журнал решений — [docs/decisions.md](docs/decisions.md)
- Процедура релиза — [docs/RELEASE.md](docs/RELEASE.md)
- Изменения — [CHANGELOG.md](CHANGELOG.md)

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
