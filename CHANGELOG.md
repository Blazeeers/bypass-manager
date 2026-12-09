# Changelog

Все заметные изменения проекта.
Формат — [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/),
версии — [SemVer](https://semver.org/lang/ru/).

## [Unreleased]

### Добавлено (фаза 1 — манифест и загрузчик)
- `core/domain/manifest.py`: валидация схемы манифеста (единый источник
  правды, перенесена из tools), `detect_platform` (честный отказ на
  неизвестной связке §5.5.1), `asset_url` (GitHub-релиз по закреплённому
  тегу / url_base; «latest» не источник — D-015), `verify_sha256`.
- `core/services/manifest/`: `loader` (чтение через порт Fs),
  `ComponentInstaller` — загрузка → sha256-сверка ДО публикации → staging
  в том же каталоге → атомарная замена одним rename; сериализация локом
  (порт `Locks`, D-013), бэкап прежнего файла (лимит 3), занятый файл —
  честный отказ без убийства процессов (§5.4.5); обрыв записи не
  оставляет полуправого файла.
- Порты: `Fs` (read_bytes/write_bytes/mkdir/rename), новый `Locks`.
- Тесты (92 всего, +36): платформа, URL, sha256, приёмка установщика
  §5.4/§9 — хеш, отказы, прерывание, конкурентный запуск, бэкап.

### Изменено
- `tools/validate_manifest.py` — тонкий CLI над доменной валидацией.

## [0.1.0] — 2026-12-09

Скелет ядра (PLAN.md, фазы 0.1 + 0).

### Добавлено
- PLAN.md v2: учтено ревью issue #1 (трёхслойное ядро, src-layout,
  JSON-манифест, модель поставки, исправленная §4, фазы с оценками и
  критерием завершения).
- src-layout `src/bypass_manager/`: `core/domain` (чистые функции),
  `core/services` (порты I/O), `platforms/base.py` (протоколы адаптеров:
  Services, DpiBypass, Tun, SystemProxy, Elevation, Shell, NetworkWatch,
  Processes, Installer).
- `core/domain/links`: разбор ссылок vless/vmess/trojan/ss, base64-
  подписок и JSON-конфигов Xray; классификация вставки импорта — порт
  `vpn_import.py` + парсинга `xray.py` из bypass-tray (отличие D-005:
  домен не логирует).
- `manifest/components.json`: версии и sha256 компонентов (xray 26.3.27,
  sing-box 1.14.1, tun2socks v2.7.0, wintun 0.14.1, tgws 1.10.4); хеши
  сверены с GitHub 09.12.2026 (D-008); TODO остались только у zapret и
  refilter (не закреплена версия).
- `tools/validate_manifest.py` — валидатор манифеста (структура, формат
  sha256, чек-лист §5.2.1).
- `tools/stats.py` — счётчик модулей/строк/тестов обоих проектов
  (источник правды для чисел PLAN.md §2).
- Тесты (55, офлайн): парсинг ссылок и импорт вставки (порт наборов
  bypass-tray), валидатор манифеста, AST-правила импортов слоёв,
  контрактные тесты портов и протоколов с фейками.
- CI: pytest + ruff + валидатор манифеста на ubuntu и windows,
  матрица Python 3.10–3.13.
- docs: CONTRACT.md (черновик сводки действий обоих API), decisions.md
  (D-001…D-012), inventory/side-effects.md (инвентаризация побочных
  эффектов, фаза 0.1).

[0.1.0]: https://github.com/Blazeeers/bypass-manager/releases/tag/v0.1.0