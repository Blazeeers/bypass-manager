#!/usr/bin/env python3
"""CI: проверка колеса bypass-manager ВНЕ дерева исходников.

Аудит d5d0ed4, Q03 (п. 4) и Q07: колесо должно быть самодостаточным —
после ``pip install`` в чистое окружение (без checkout репозитория на
пути) доступны импорт ядра, чтение манифеста (часть поставки, Q03) и
сборка конфигурации Xray (домен, без I/O).

Запуск — из чистого окружения с установленным колесом:
    python tools/ci_wheel_check.py   (путь к тулзу — из checkout; сам
    рантайм-профиль берётся из УСТАНОВЛЕННОГО пакета, не из дерева)

Коды возврата: 0 — проверка пройдена, 1 — провалена.
"""

from __future__ import annotations

import json
import sys


def _utf8_stdout() -> None:
    """Консоль Windows может быть не-UTF-8 (cp1252): кириллица в логах CI
    не должна ронять инструмент (тот же урок, что в validate_manifest.py)."""
    for stream in (sys.stdout, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except (AttributeError, ValueError):
            pass


def main() -> int:
    _utf8_stdout()
    try:
        import bypass_manager
        from bypass_manager.core.domain import xraygeneration
        from bypass_manager.core.domain.manifest import validate
        from bypass_manager.core.services.manifest import (
            default_manifest_path,
        )

        # 1. Манифест — часть УСТАНОВКИ (package-data), не дерева.
        path = default_manifest_path()
        if not path.is_file():
            print(f"ОШИБКА: манифест не найден: {path}")
            return 1
        data = json.loads(path.read_text(encoding="utf-8"))
        errors, _todos = validate(data)
        if errors:
            print(f"ОШИБКА: манифест невалиден: {errors}")
            return 1
        print(f"манифест: {path} "
              f"(schema_version={data.get('schema_version')})")

        # 2. Сборка конфигурации Xray (чистый домен, без I/O и сети).
        server = {"name": "DE", "host": "de.example.com", "port": 443,
                  "outbound": {"tag": "proxy", "protocol": "vless",
                               "settings": {}}}
        cfg = dict(xraygeneration.build_config(server, port=10808))
        if not cfg.get("outbounds"):
            print("ОШИБКА: собранный конфиг пуст (нет outbounds)")
            return 1
        print(f"конфиг: outbounds={len(cfg['outbounds'])}, "
              f"routing={'routing' in cfg}")

        print(f"OK: ядро {bypass_manager.__version__} самодостаточно "
              f"(манифест + импорт + сборка конфигурации)")
        return 0
    except Exception as exc:  # noqa: BLE001 — CI-тул: любой сбой = отказ
        print(f"ОШИБКА: {type(exc).__name__}: {exc}")
        return 1


if __name__ == "__main__":
    sys.exit(main())
