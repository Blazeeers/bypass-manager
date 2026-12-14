"""Регрессии аудита 5540294: обновлятор (откат), сервер, jobs.cancel.

Запуск из корня репозитория: ``python -m pytest tests/test_audit_5540294.py``.
Пути к пакетам добавляет ``tests/conftest.py``.

Находки:
1. P1 — ручной откатpaused-транзакции: сбой восстановления копии НЕ должен
   пропускать снятие паузы (принцип U06 из ``_fail``): демон оставался на
   паузе навсегда, guard персистентен, следующие установки получали
   ``UPDATE_IN_PROGRESS``.
2. P1 — откат транзакции в ``checking``/``staging``: переход в
   ``rolling_back`` запрещён автоматом фаз; ``PhaseError`` вылетал из-под
   ``try``, и поток IPC сервера умирал без ответа. Откат до затронтия ядра
   завершается явным отказом (отменой).
3. P2 — сервер обновлятора: неожиданное исключение обработчика роняло
   соединение без ответа (зеркало изоляции диспетчера демона).
4. P2 — ``jobs.cancel``: резерв operation_id без итога (первая попытка
   упала между резервацией и записью) — точный повтор исполняет отмену
   заново (идемпотентная), а не возвращает пустой успех.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest
from bypass_manager_updater import (
    NullCoordinator,
    SimulatedReleaseSource,
    Updater,
)
from bypass_manager_updater.phases import (
    PHASE_CHECKING,
    PHASE_DRAINING,
    PHASE_FAILED,
    PHASE_STAGING,
)
from bypass_manager_updater.server import UpdaterServer, _encode
from bypass_manager_updater.updater import Transaction

from bypass_manager.daemon.context import DaemonCore
from bypass_manager.daemon.errors import IpcError
from bypass_manager.daemon.handlers import HANDLERS


class PauseTrackingCoordinator(NullCoordinator):
    """Координатор, видящий факт паузы (prepare/abort)."""

    def __init__(self) -> None:
        super().__init__()
        self.paused = False

    def prepare_update(self, tx: str,
                       allow_interrupt: bool = True) -> dict:
        self.paused = True
        return super().prepare_update(tx, allow_interrupt)

    def abort_update(self, tx: str) -> dict:
        self.paused = False
        return super().abort_update(tx)


def make_updater(tmp_path: Path,
                 coord: NullCoordinator | None = None) -> Updater:
    releases_dir = tmp_path / "releases"
    releases_dir.mkdir(exist_ok=True)
    return Updater(
        data_dir=tmp_path / "updater",
        release_source=SimulatedReleaseSource(releases_dir),
        coordinator=coord if coord is not None else NullCoordinator(),
        active_version="0.1.0")


def test_rollback_restore_failure_releases_pause(tmp_path: Path) -> None:
    """Находка 1 (P1): откат застопорившейся на draining транзакции без
    подтверждённой копии — пауза снята (abort вызван), демон не остаётся
    на паузе; итог — явный отказ."""
    coord = PauseTrackingCoordinator()
    updater = make_updater(tmp_path, coord)
    # Транзакция застопорилась на draining (демон на паузе), подтверждённой
    # копии нет — первая установка.
    updater._transaction = Transaction(
        transaction_id="tx-1", operation_id="op-1", release_id="rel-1",
        phase=PHASE_DRAINING, previous_version="0.1.0")
    res = updater.rollback("op-rb")
    assert res["phase"] == PHASE_FAILED
    assert "откат невозможен" in (res["error"] or "")
    assert coord.paused is False, "демон остался на паузе"
    assert any(call[0] == "abort" for call in coord.calls), coord.calls
    # Итог на диске — терминальный failed.
    on_disk = json.loads((tmp_path / "updater" / "transaction.json"
                          ).read_text(encoding="utf-8"))
    assert on_disk["phase"] == PHASE_FAILED


@pytest.mark.parametrize("phase", [PHASE_CHECKING, PHASE_STAGING])
def test_rollback_before_core_touched_is_cancelled(phase: str,
                                                   tmp_path: Path) -> None:
    """Находка 2 (P1): откат транзакции до затронтия ядра (checking/
    staging) — явный отказ (отмена), без PhaseError и без изменения пути;
    демон на этой стадии не ставился на паузу, abort не вызывается."""
    coord = PauseTrackingCoordinator()
    updater = make_updater(tmp_path, coord)
    updater._transaction = Transaction(
        transaction_id="tx-2", operation_id="op-2", release_id="rel-1",
        phase=phase, previous_version="0.1.0")
    res = updater.rollback("op-rb")
    assert res["phase"] == PHASE_FAILED
    assert "отменена" in (res["error"] or "")
    assert res["operation_id"] == "op-rb"
    assert coord.calls == [], "abort не нужен: ядро не затрагнуто"
    on_disk = json.loads((tmp_path / "updater" / "transaction.json"
                          ).read_text(encoding="utf-8"))
    assert on_disk["phase"] == PHASE_FAILED


def test_server_dispatch_isolates_unexpected(tmp_path: Path,
                                             monkeypatch) -> None:
    """Находка 3 (P2): неожиданное исключение обработчика — определённая
    ошибка (-32603), соединение живо (следующий запрос обслуживается)."""
    updater = make_updater(tmp_path)
    server = UpdaterServer(updater, tmp_path / "data")

    class StubConn:
        def __init__(self) -> None:
            self.sent: list[dict] = []

        def send(self, obj: dict) -> None:
            self.sent.append(obj)

    def boom(*args, **kwargs):
        raise RuntimeError("внезапный сбой")

    monkeypatch.setattr(updater, "install", boom)
    conn = StubConn()
    server._dispatch(conn, _encode(
        {"jsonrpc": "2.0", "id": 7, "method": "updater.install",
         "params": {"operation_id": "op", "release_id": "rel",
                    "expected_active_version": "0.1.0"}}))
    assert conn.sent[-1]["error"]["code"] == -32603
    assert "внутренняя ошибка" in conn.sent[-1]["error"]["message"]
    # Соединение не убито: следующий запрос получает ответ.
    server._dispatch(conn, _encode(
        {"jsonrpc": "2.0", "id": 8, "method": "updater.status"}))
    assert conn.sent[-1]["result"]["active_version"] == "0.1.0"


def test_cancel_retry_after_failed_reserve(tmp_path: Path,
                                           monkeypatch) -> None:
    """Находка 4 (P2): первая отмена упала после резервации operation_id
    (отказ BUSY) — точный повтор исполняет отмену заново и фиксирует итог,
    а не возвращает пустой успех."""
    core = DaemonCore(data_dir=tmp_path, instance_id="cancel-retry",
                      simulate=True)
    try:
        job = HANDLERS["checks.run"](core, {"operation_id": "run-1"})
        job_id = job["job_id"]
        original_cancel = core.jobs.cancel

        def busy_once(jid: str):
            monkeypatch.setattr(core.jobs, "cancel", original_cancel)
            raise IpcError("BUSY", "Идёт публикация — отмена недоступна.",
                           retryable=True)

        monkeypatch.setattr(core.jobs, "cancel", busy_once)
        with pytest.raises(IpcError):
            HANDLERS["jobs.cancel"](core, {"job_id": job_id,
                                           "operation_id": "op-x"})
        # Резерв без итога: повтор исполняет отмену, а не возвращает {}.
        res = HANDLERS["jobs.cancel"](core, {"job_id": job_id,
                                             "operation_id": "op-x"})
        assert res and res.get("job_id") == job_id
        op = core.operation_result("op-x")
        assert op["status"] == "completed"
    finally:
        core.close()
