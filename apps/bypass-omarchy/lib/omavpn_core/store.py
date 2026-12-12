"""Атомарное чтение/запись JSON с бэкапом битых файлов.

Делегирование (хвост D-048/5E, решение владельца 12.12.2026 «строить
ядерный store + делегировать»): механика store перенесена в ядро —
``bypass_manager.platforms.store`` (платформенный примитив: права
0600/0700, fcntl-лок, fsync, штампованные бэкапы и ретраи не абстрагируются
Fs-портом ядра, поэтому примитив живёт в ``platforms/``, прецедент —
``FileSecretsStore``). Модуль реэкспортирует API ядра, поэтому потребители
(config/history/state/transfer/migrate) продолжают ``from .store import ...``
без изменений. Логика побайтово идентична ядру (верный порт); эквивалентность
пиннится тестами: ``tests/test_platforms_store.py`` в ядре (напрямую) +
``test_store.py`` этого модуля (через делегирование).

Правила (SPEC 2.10) — подробности в ``bypass_manager/platforms/store.py``:
запись атомарная (temp в том же каталоге + ``os.replace`` + fsync); битый
JSON не перезаписывается молча — копия уходит в ``*.bak-<ts>``; файлы с
секретами — режим 0600.

Почему module-level re-export, а не ленивый ``_core()`` (паттерн 3E):
потребители импортируют функции store ИМЕНАМИ на уровне модуля
(``from .store import load_json``), поэтому call-time-ленивость неприменима —
ядро подтянется при импорте потребителя в любом случае; ядро — жёсткая
зависимость omarchy (тест «импортируемость без ядра» отсутствует).
"""

from __future__ import annotations

from bypass_manager.platforms.store import (  # noqa: F401 — реэкспорт API ядра
    JsonLoad,
    atomic_write,
    backup_file,
    bump_rev,
    file_lock,
    load_json,
    save_json,
)

__all__ = [
    "JsonLoad",
    "atomic_write",
    "file_lock",
    "load_json",
    "save_json",
    "backup_file",
    "bump_rev",
]
