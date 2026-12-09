"""Задачи: single-flight, прогресс, отмена, события job."""

from __future__ import annotations

import threading
import time

from omavpn_core.events import EventBus
from omavpn_core.jobs import JobManager, context


def wait_for(predicate, timeout: float = 5.0) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.01)
    return predicate()


def test_single_flight_by_type():
    bus = EventBus()
    manager = JobManager(bus)
    gate = threading.Event()

    def work():
        gate.wait(5)

    first = manager.submit("vpn.best", work)
    assert first["accepted"] is True
    assert first["job_id"].startswith("j-")

    second = manager.submit("vpn.best", work)
    assert second["accepted"] is False
    assert second["reason"] == "busy"
    assert second["job_id"] == first["job_id"]

    # Другой тип не блокируется тем же single-flight.
    other = manager.submit("route.audit", lambda: None)
    assert other["accepted"] is True
    assert manager.wait(other["job_id"], timeout=5)

    gate.set()
    assert manager.wait(first["job_id"], timeout=5)
    third = manager.submit("vpn.best", lambda: None)
    assert third["accepted"] is True
    assert manager.wait(third["job_id"], timeout=5)


def test_progress_and_events():
    bus = EventBus()
    seen: list[dict] = []
    bus.subscribe(seen.append)
    manager = JobManager(bus)
    gate = threading.Event()

    def work():
        ctx = context()
        assert ctx.job_id.startswith("j-")
        ctx.progress(0.5, "половина")
        gate.wait(5)

    job_id = manager.submit("updates.update_all", work)["job_id"]
    assert wait_for(lambda: (manager.status(job_id) or {}).get("progress") == 0.5)
    status = manager.status(job_id)
    assert status["status"] == "running"
    assert status["note"] == "половина"

    gate.set()
    assert manager.wait(job_id, timeout=5)
    final = manager.status(job_id)
    assert final["status"] == "done"
    assert final["progress"] == 1.0

    job_events = [event for event in seen if event["type"] == "job"]
    actions = [event["action"] for event in job_events]
    assert actions[0] == "started"
    assert "progress" in actions
    assert actions[-1] == "done"
    assert job_events[-1]["job_id"] == job_id


def test_cancel_is_cooperative():
    bus = EventBus()
    manager = JobManager(bus)
    seen: list[dict] = []
    bus.subscribe(seen.append)
    started = threading.Event()

    def work():
        ctx = context()
        started.set()
        while True:
            ctx.check()
            ctx.sleep(0.02)

    job_id = manager.submit("vpn.probe", work)["job_id"]
    assert started.wait(5)
    assert manager.cancel(job_id) is True
    assert manager.status(job_id)["status"] in ("running", "cancelled")
    assert manager.wait(job_id, timeout=5)
    final = manager.status(job_id)
    assert final["status"] == "cancelled"
    assert manager.cancel(job_id) is False  # уже не running

    actions = [event["action"] for event in seen if event["type"] == "job"]
    assert "done" in actions


def test_cancel_unknown_and_context_outside_job():
    manager = JobManager()
    assert manager.cancel("j-999") is False
    assert manager.set_progress("j-999", 0.5) is False
    assert manager.status("j-999") is None
    try:
        context()
    except RuntimeError as exc:
        assert "job" in str(exc)
    else:  # pragma: no cover
        raise AssertionError("context() вне задачи должен падать")

    def boom():
        raise RuntimeError("тело задачи упало")

    job_id = manager.submit("panic.disable_all", boom)["job_id"]
    assert manager.wait(job_id, timeout=5)
    failed = manager.status(job_id)
    assert failed["status"] == "failed"
    assert "тело задачи упало" in failed["error"]


def test_list_active_only():
    manager = JobManager()
    gate = threading.Event()

    def work():
        gate.wait(5)

    job_id = manager.submit("vpn.best", work)["job_id"]
    assert [job["id"] for job in manager.list(active_only=True)] == [job_id]
    assert manager.active_types() == ["vpn.best"]
    gate.set()
    assert manager.wait(job_id, timeout=5)
    assert manager.list(active_only=True) == []
    assert manager.active_types() == []
    assert manager.list()[0]["status"] == "done"
