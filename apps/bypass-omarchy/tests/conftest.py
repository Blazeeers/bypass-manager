"""Общие фикстуры тестов.

Каждый тест обязан работать в песочнице: ``OMAVPN_ROOT`` указывает в
``tmp_path``, XDG-переменные убираются. Иначе тест мог бы задеть настоящие
``~/.config/omavpn`` и ``~/.local/state/omavpn`` — там у пользователя рабочий VPN.
"""

from __future__ import annotations

import os
import sys
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
LIB = REPO_ROOT / "lib"
if str(LIB) not in sys.path:
    sys.path.insert(0, str(LIB))

_XDG_VARS = ("XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR")


@pytest.fixture(autouse=True)
def sandbox(tmp_path_factory, monkeypatch) -> Path:
    """Изолированный корень omavpn на каждый тест."""
    root = tmp_path_factory.mktemp("omavpn-root")
    monkeypatch.setenv("OMAVPN_ROOT", str(root))
    # Реальный /usr/local/libexec/omavpn на машине разработчика содержит
    # root-копии бинарей: тесты не должны видеть их и зависеть от установки.
    monkeypatch.setenv("OMAVPN_SYSTEM_BIN", str(root / "system-bin"))
    for name in _XDG_VARS:
        monkeypatch.delenv(name, raising=False)
    yield root
    assert Path(os.environ["OMAVPN_ROOT"]) == root
