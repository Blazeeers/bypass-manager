"""Общая настройка тестов: пути к самостоятельным пакетам монорепо.

Ядро подключается через ``pythonpath = ["src"]`` (pyproject.toml). Клиент
(``packages/ipc-client``) и обновлятор (``packages/updater``) — отдельные
пакеты со своим src-layout; здесь их каталоги ``src`` добавляются в ``sys.path``,
чтобы тесты ``tests/ipc``, ``tests/upgrade`` и ``tests/compat`` импортировали
их напрямую (без установки в окружение).
"""

from __future__ import annotations

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

for _pkg in ("ipc-client", "updater"):
    _src = ROOT / "packages" / _pkg / "src"
    if _src.is_dir() and str(_src) not in sys.path:
        sys.path.insert(0, str(_src))
