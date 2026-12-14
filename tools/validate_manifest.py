#!/usr/bin/env python3
"""CLI-валидатор манифеста компонентов (manifest/components.json).

Правила схемы — в ``bypass_manager.core.domain.manifest`` (единый источник
правды); этот файл — только точка входа для CI и ручной проверки. Требует
установленного пакета (``pip install -e ".[dev]"``).

Запуск:
    python tools/validate_manifest.py [путь_к_манифесту]

Коды возврата: 0 — валиден (возможны TODO), 1 — ошибки или файл не читается.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

from bypass_manager.core.domain.manifest import validate
from bypass_manager.core.services.manifest import default_manifest_path

# Аудит d5d0ed4, Q03: манифест — часть пакета; путь из резолвера, а не
# от корня дерева (файл живёт в src/bypass_manager/manifest/).
DEFAULT_MANIFEST = default_manifest_path()


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): русский вывод в логах
    CI не должен ронять инструмент (UnicodeEncodeError на «§» и кириллице)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass


def load_manifest(path: Path) -> dict:
    """Прочитать и разобрать JSON; битый файл — исключение."""
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
    if not isinstance(data, dict):
        raise ValueError("манифест должен быть JSON-объектом")
    return data


def main(argv: list[str]) -> int:
    path = Path(argv[1]) if len(argv) > 1 else DEFAULT_MANIFEST
    try:
        manifest = load_manifest(path)
    except (OSError, ValueError) as exc:
        print(f"ОШИБКА: не удалось прочитать {path}: {exc}")
        return 1
    errors, todos = validate(manifest)
    for error in errors:
        print(f"ОШИБКА: {error}")
    for todo in todos:
        print(f"[!] чек-лист §5.2.1: {todo}")
    if errors:
        print(f"итог: {len(errors)} ошибок")
        return 1
    print(f"итог: манифест валиден; TODO-строк чек-листа: {len(todos)}")
    return 0


if __name__ == "__main__":
    _utf8_stdout()
    sys.exit(main(sys.argv))
