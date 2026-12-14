"""Регрессии повторного аудита 80dec1f (демон).

Запуск из корня репозитория: ``python -m pytest tests/test_recheck_80dec1f.py``.
Пути к пакетам добавляет ``tests/conftest.py``.
"""

from __future__ import annotations

from pathlib import Path

from bypass_manager.daemon.context import DaemonCore


def test_n10_panic_survives_restart_abort(tmp_path: Path) -> None:
    """Аудит 80dec1f, N10: аварийная остановка во время обновления не
    забывается после перезапуска демона — abort не поднимает намерение
    поверх неё (итог off/stopped, а не on/running)."""
    core = DaemonCore(data_dir=tmp_path, instance_id="n10", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        assert core.update_guard.prepare("tx", True)["paused"]
        core.update_guard.note_panic()
    finally:
        core.close()
    cold = DaemonCore(data_dir=tmp_path, instance_id="n10b", simulate=True)
    try:
        assert cold.update_guard.has_active()
        cold.update_guard.abort("tx")
        assert cold.state.connection_intent()["desired"] == "off"
        assert cold.backend.actual() != "running"
    finally:
        cold.close()


def test_n10_panic_survives_restart_commit(tmp_path: Path) -> None:
    """Ветка commit: после рестарта подтверждение обновления не включает
    соединение обратно поверх аварийной остановки."""
    core = DaemonCore(data_dir=tmp_path, instance_id="n10c", simulate=True)
    try:
        assert core.backend.start()
        core.state.set_desired("on")
        assert core.update_guard.prepare("tx", True)["paused"]
        core.update_guard.note_panic()
    finally:
        core.close()
    cold = DaemonCore(data_dir=tmp_path, instance_id="n10d", simulate=True)
    try:
        cold.update_guard.commit("tx")
        assert cold.state.connection_intent()["desired"] == "off"
        assert cold.backend.actual() != "running"
    finally:
        cold.close()
