"""Регрессии повторного аудита d5d0ed4 для приложения tray: I01, F02, F04.

Tray делегирует парсинг ссылок ядру, но прямой разбор (``rank_servers``,
``refresh_servers``) обязан применять тот же фильтр совместимости, что и
импорт; запись файлов и блокировки — общую реализацию с проверкой владельца.
"""

from __future__ import annotations

import os
import sys
import time
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"


def _add_tray_src() -> None:
    if not TRAY_SRC.is_dir():
        pytest.skip("нет вендоренного bypass-tray")
    if str(TRAY_SRC) not in sys.path:
        sys.path.insert(0, str(TRAY_SRC))


@pytest.fixture(scope="module")
def tray_xray():
    _add_tray_src()
    from bypass_tray import xray
    return xray


@pytest.fixture(scope="module")
def tray_manager():
    _add_tray_src()
    from bypass_tray import manager
    return manager


class TestAuditD5d0ed4Tray:
    def test_i01_rank_servers_skips_unsupported_transport(
            self, tray_xray, monkeypatch) -> None:
        # Аудит d5d0ed4, I01: rank_servers применяет единый фильтр
        # совместимости — серверы с транспортом h2/http/quic не ранжируются,
        # даже если TCP-проба успешно вернула задержку.
        xray = tray_xray
        crafted = {
            "tcp": {"name": "n-tcp", "host": "h1", "port": 1,
                    "outbound": {"streamSettings": {"network": "tcp"}}},
            "ws": {"name": "n-ws", "host": "h2", "port": 2,
                   "outbound": {"streamSettings": {"network": "ws"}}},
            "quic": {"name": "n-quic", "host": "h3", "port": 3,
                     "outbound": {"streamSettings": {"network": "quic"}}},
            "h2": {"name": "n-h2", "host": "h4", "port": 4,
                   "outbound": {"streamSettings": {"network": "h2"}}},
            "http": {"name": "n-http", "host": "h5", "port": 5,
                     "outbound": {"streamSettings": {"network": "http"}}},
        }
        monkeypatch.setattr(xray, "parse_link",
                            lambda link: dict(crafted[link]))
        monkeypatch.setattr(xray, "probe_server",
                            lambda server, timeout=5.0: 10)
        alive = xray.rank_servers(list(crafted), time_budget=30)
        assert {s["name"] for s in alive} == {"n-tcp", "n-ws"}

    def test_f04_lock_not_stolen_by_age(
            self, tray_manager, tmp_path: Path) -> None:
        # Аудит d5d0ed4, F04: старение лок-файла не отбирает лок живого
        # владельца — второй acquire падает, пока первый держит блокировку.
        locks = tray_manager.LockFileLocks(lock_dir=tmp_path / "locks")
        assert locks.acquire("k")
        lock_file = locks._path("k")
        old = time.time() - tray_manager.LOCK_STALE_SECONDS - 10
        os.utime(lock_file, (old, old))
        assert not locks.acquire("k", timeout=0.05)
        locks.release("k")

    @pytest.mark.skipif(os.name != "posix",
                        reason="режим файла — POSIX-only")
    def test_f02_write_preserves_file_mode(
            self, tray_manager, tmp_path: Path) -> None:
        # Аудит d5d0ed4, F02: атомарная запись сохраняет режим цели
        # (секрет 0600), иначе запись при umask 022 давала 0644.
        fs = tray_manager.LocalFs()
        target = tmp_path / "secret.json"
        target.write_text("{}", encoding="utf-8")
        os.chmod(target, 0o600)
        fs.write_text(target, '{"a": 1}')
        assert target.stat().st_mode & 0o777 == 0o600
