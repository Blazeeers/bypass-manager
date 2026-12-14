"""Регрессии повторного аудита 80dec1f (демон).

Запуск из корня репозитория: ``python -m pytest tests/test_recheck_80dec1f.py``.
Пути к пакетам добавляет ``tests/conftest.py``.
"""

from __future__ import annotations

import json
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Barrier

from bypass_manager_updater import NullCoordinator, SimulatedReleaseSource, Updater
from bypass_manager_updater.updater import compute_checksum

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


def test_n12_old_format_migration_restores_rollback(tmp_path: Path) -> None:
    """Аудит 80dec1f, N12: старый формат (нет committed.json) — подтверждённая
    транзакция мигрирует при первом открытии, и откат после обновления не
    теряет цель («нет транзакции для отката»)."""
    install = tmp_path / "install"
    install.mkdir()
    (install / "marker").write_text("B")
    backup = tmp_path / "backup"
    backup.mkdir()
    (backup / "marker").write_text("A")
    (tmp_path / "backup.sha256").write_text(compute_checksum(backup))
    (tmp_path / "transaction.json").write_text(json.dumps({
        "transaction_id": "tx-1", "operation_id": "ab", "release_id": "B",
        "phase": "committed", "previous_version": "1.0.0",
        "version": "2.0.0"}))
    u = Updater(data_dir=tmp_path, active_version="1.0.0",
                coordinator=NullCoordinator(),
                release_source=SimulatedReleaseSource(tmp_path / "rel"))
    # Миграция: committed.json создан из transaction.json.
    assert (tmp_path / "committed.json").exists()
    res = u.rollback("undo")
    assert res["phase"] == "rolled_back"
    assert (install / "marker").read_text() == "A"


def test_u09_late_repeat_after_rollback_does_not_reinstall(
        tmp_path: Path) -> None:
    """Аудит 80dec1f, U09: запоздавший точный повтор команды установки после
    отката не переустанавливает (маркер остаётся A) — транзакция установки
    сохраняет свой id для идемпотентности повтора."""
    install = tmp_path / "install"
    install.mkdir()
    (install / "marker").write_text("A")
    rel = tmp_path / "rel" / "B"
    rel.mkdir(parents=True)
    (rel / "meta.json").write_text(json.dumps(
        {"version": "2.0.0", "payload": {"marker": "B"}}))
    u = Updater(data_dir=tmp_path, active_version="1.0.0",
                coordinator=NullCoordinator(),
                release_source=SimulatedReleaseSource(tmp_path / "rel"))
    assert u.install("ab", "B", "1.0.0")["phase"] == "committed"
    assert (install / "marker").read_text() == "B"
    assert u.rollback("undo")["phase"] == "rolled_back"
    assert (install / "marker").read_text() == "A"
    # Повтор той же команды установки — исходный итог, файлы не меняются.
    res = u.install("ab", "B", "1.0.0")
    assert res["phase"] == "rolled_back"
    assert (install / "marker").read_text() == "A"


def test_u01_rollback_recovery_two_launches(tmp_path: Path) -> None:
    """Аудит 80dec1f, U01: восстановление после прерванного отката выдерживает
    ДВА последовательных запуска — статус совпадает с данными на диске (а не
    с устаревшим аргументом/подтверждённой записью)."""
    install = tmp_path / "install"
    install.mkdir()  # пустой install — откат прерван до переименований
    backup = tmp_path / "backup"
    backup.mkdir()
    (backup / "marker").write_text("A")
    (tmp_path / "backup.sha256").write_text(compute_checksum(backup))
    (tmp_path / "transaction.json").write_text(json.dumps({
        "transaction_id": "tx-1", "operation_id": "undo", "release_id": "B",
        "phase": "rolling_back", "previous_version": "1.0.0",
        "version": "2.0.0"}))
    (tmp_path / "committed.json").write_text(json.dumps({
        "transaction_id": "tx-0", "operation_id": "ab", "release_id": "B",
        "phase": "committed", "previous_version": "1.0.0",
        "version": "2.0.0"}))
    # Первый запуск: восстановление завершает откат (install=A, устаревшая
    # подтверждённая запись очищена).
    u1 = Updater(data_dir=tmp_path, active_version="2.0.0",
                 coordinator=NullCoordinator(),
                 release_source=SimulatedReleaseSource(tmp_path / "rel"))
    assert (install / "marker").read_text() == "A"
    assert u1.status()["active_version"] == "1.0.0"
    assert not (tmp_path / "committed.json").exists()
    # Второй запуск: статус совпадает с данными на диске, а не с аргументом.
    u2 = Updater(data_dir=tmp_path, active_version="2.0.0",
                 coordinator=NullCoordinator(),
                 release_source=SimulatedReleaseSource(tmp_path / "rel"))
    assert u2.status()["active_version"] == "1.0.0"
    assert (install / "marker").read_text() == "A"
