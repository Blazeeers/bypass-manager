"""Регрессии повторного аудита 80dec1f (демон).

Запуск из корня репозитория: ``python -m pytest tests/test_recheck_80dec1f.py``.
Пути к пакетам добавляет ``tests/conftest.py``.
"""

from __future__ import annotations

import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Barrier

from bypass_manager.daemon.context import DaemonCore
from bypass_manager.daemon.errors import IpcError
from bypass_manager.daemon.handlers import HANDLERS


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


def test_d13_concurrent_cancel_conflict(tmp_path: Path) -> None:
    """Аудит 80dec1f, D13: две одновременные отмены РАЗНЫХ заданий с одним
    operation_id — резервация атомарна, вторая получает конфликт, исходный
    результат операции не затирается."""
    core = DaemonCore(data_dir=tmp_path, instance_id="d13", simulate=True)
    try:
        t1 = HANDLERS["checks.run"](core, {"operation_id": "j1"})
        t2 = HANDLERS["checks.run"](core, {"operation_id": "j2"})
        for _ in range(250):
            if (core.operation_result("j1")["status"] == "completed"
                    and core.operation_result("j2")["status"] == "completed"):
                break
            time.sleep(0.01)
        barrier = Barrier(2, timeout=5)

        def cancel(job_id: str) -> str:
            barrier.wait()
            try:
                HANDLERS["jobs.cancel"](core, {"job_id": job_id,
                                               "operation_id": "same"})
                return "ok"
            except IpcError as exc:
                return exc.kind

        with ThreadPoolExecutor(2) as pool:
            results = sorted(pool.map(cancel, [t1["job_id"], t2["job_id"]]))
        assert results == ["OPERATION_CONFLICT", "ok"]
        # Исходные результаты проверок целы (отмена шла под другим ID).
        assert core.operation_result("j1")["status"] == "completed"
        assert core.operation_result("j2")["status"] == "completed"
    finally:
        core.close()
