"""Длинные задачи агента: daemon-потоки, single-flight, прогресс, отмена.

Длинное действие (``vpn.best``, ``route.audit``, ``updates.update_all`` …)
не должно блокировать API и не должно запускаться дважды. Поэтому:

* на каждый тип задачи одновременно живёт максимум один экземпляр —
  повторный ``submit`` возвращает ``accepted=False, reason="busy"``;
* работа идёт в daemon-потоке, а вызывающий сразу получает ``job_id``;
* прогресс и завершение публикуются событиями ``job``;
* отмена кооперативная: поток проверяет флаг через :func:`context`.

Внутри задачи доступен контекст::

    from omavpn_core.jobs import context

    def work(**kw):
        ctx = context()
        ctx.progress(0.5, "половина")
        ctx.check()           # бросит JobCancelled, если отменили

Здесь нет реальной бизнес-логики фаз Ф1+: только механизм.
"""

from __future__ import annotations

import threading
import time
from dataclasses import dataclass, field
from typing import Any, Callable

__all__ = [
    "JobCancelled",
    "Job",
    "JobContext",
    "JobManager",
    "context",
]


class JobCancelled(RuntimeError):
    """Задача отменена пользователем."""


@dataclass
class Job:
    """Запись о задаче. ``status``: running/done/failed/cancelled."""

    id: str
    type: str
    status: str = "running"
    progress: float = 0.0
    note: str = ""
    started: float = field(default_factory=time.time)
    finished: float = 0.0
    error: str = ""
    cancel_event: threading.Event = field(default_factory=threading.Event)

    def snapshot(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "type": self.type,
            "status": self.status,
            "progress": round(self.progress, 4),
            "note": self.note,
            "started": self.started,
            "finished": self.finished,
            "error": self.error,
        }


_local = threading.local()


def context() -> "JobContext":
    """Контекст текущей задачи в этом потоке. Вне задачи — ``RuntimeError``."""
    ctx = getattr(_local, "context", None)
    if ctx is None:
        raise RuntimeError("контекст задачи доступен только внутри job-потока")
    return ctx


class JobContext:
    """То, что доступно телу задачи: прогресс и проверка отмены."""

    __slots__ = ("_manager", "_job")

    def __init__(self, manager: "JobManager", job: Job) -> None:
        self._manager = manager
        self._job = job

    @property
    def job_id(self) -> str:
        return self._job.id

    @property
    def cancelled(self) -> bool:
        return self._job.cancel_event.is_set()

    def progress(self, frac: float, note: str = "") -> bool:
        """Обновить прогресс. ``False`` — задача уже не running."""
        return self._manager.set_progress(self._job.id, frac, note)

    def check(self) -> None:
        if self.cancelled:
            raise JobCancelled("задача отменена")

    def sleep(self, seconds: float) -> None:
        """Пауза с реакцией на отмену (вместо ``time.sleep``)."""
        if self._job.cancel_event.wait(max(0.0, seconds)):
            raise JobCancelled("задача отменена")


class JobManager:
    """Реестр задач и их потоков. Один экземпляр на агент."""

    def __init__(self, bus: Any = None, *, keep_finished: int = 50) -> None:
        self._lock = threading.Lock()
        self._jobs: dict[str, Job] = {}
        self._active: dict[str, str] = {}
        self._counter = 0
        self._bus = bus
        self._keep_finished = max(1, int(keep_finished))

    # --- публикация -------------------------------------------------------
    def _emit(self, event: dict[str, Any]) -> None:
        if self._bus is None:
            return
        try:
            self._bus.emit(event)
        except Exception:
            # Шина событий не должна ронять задачу.
            pass

    def _emit_job(self, job: Job, action: str, **extra: Any) -> None:
        payload = {
            "type": "job",
            "action": action,
            "job_id": job.id,
            "job_type": job.type,
            "status": job.status,
            "progress": round(job.progress, 4),
            "note": job.note,
        }
        payload.update(extra)
        self._emit(payload)

    # --- запуск -----------------------------------------------------------
    def submit(
        self,
        job_type: str,
        fn: Callable[..., Any],
        **kw: Any,
    ) -> dict[str, Any]:
        """Запустить задачу. Возвращает ``{accepted, job_id, reason}``.

        Второй экземпляр того же ``job_type``, пока первый жив, отклоняется:
        ``{"accepted": False, "reason": "busy", "job_id": <текущий>}``.
        """
        if not callable(fn):
            raise TypeError("fn должна быть вызываемой")
        name = str(job_type or "").strip()
        if not name:
            raise ValueError("job_type не может быть пустым")

        with self._lock:
            active_id = self._active.get(name)
            if active_id is not None:
                active_job = self._jobs.get(active_id)
                if active_job is not None and active_job.status == "running":
                    return {
                        "accepted": False,
                        "reason": "busy",
                        "job_id": active_id,
                    }
                self._active.pop(name, None)
            self._counter += 1
            job = Job(id=f"j-{self._counter}", type=name)
            self._jobs[job.id] = job
            self._active[name] = job.id
            self._prune_locked()

        self._emit_job(job, "started")
        thread = threading.Thread(
            target=self._run,
            args=(job, fn, kw),
            name=f"omavpn-job-{job.id}",
            daemon=True,
        )
        thread.start()
        return {"accepted": True, "job_id": job.id, "reason": ""}

    def _run(self, job: Job, fn: Callable[..., Any], kw: dict[str, Any]) -> None:
        _local.context = JobContext(self, job)
        try:
            fn(**kw)
        except JobCancelled:
            self._finish(job, "cancelled", error="отменена")
        except Exception as exc:  # тело задачи может упасть — это не повод терять агент
            self._finish(job, "failed", error=f"{type(exc).__name__}: {exc}")
        else:
            self._finish(job, "done")
        finally:
            _local.context = None

    def _finish(self, job: Job, status: str, *, error: str = "") -> None:
        with self._lock:
            if job.status != "running":
                # Отмена уже могла отметить задачу — не перетираем.
                if status == "done":
                    return
            job.status = status
            job.error = error
            job.finished = time.time()
            if status == "done":
                job.progress = 1.0
            if self._active.get(job.type) == job.id:
                self._active.pop(job.type, None)
        self._emit_job(job, "done", error=job.error)

    # --- прогресс/отмена --------------------------------------------------
    def set_progress(self, job_id: str, frac: float, note: str = "") -> bool:
        """Обновить прогресс задачи (0..1). ``False`` — задачи нет/не running."""
        try:
            value = float(frac)
        except (TypeError, ValueError):
            return False
        value = min(1.0, max(0.0, value))
        with self._lock:
            job = self._jobs.get(job_id)
            if job is None or job.status != "running":
                return False
            changed = abs(job.progress - value) >= 0.005 or note != job.note
            job.progress = value
            if note:
                job.note = note
        if changed:
            self._emit_job(job, "progress")
        return True

    def cancel(self, job_id: str) -> bool:
        """Попросить задачу остановиться. Реальная остановка — на её проверке."""
        with self._lock:
            job = self._jobs.get(job_id)
            if job is None or job.status != "running":
                return False
            job.cancel_event.set()
        self._emit_job(job, "progress", note="отмена запрошена")
        return True

    # --- чтение -----------------------------------------------------------
    def status(self, job_id: str) -> dict[str, Any] | None:
        with self._lock:
            job = self._jobs.get(job_id)
            return job.snapshot() if job is not None else None

    def list(self, *, active_only: bool = False) -> list[dict[str, Any]]:
        """Задачи в порядке запуска; ``active_only`` — только running."""
        with self._lock:
            jobs = sorted(self._jobs.values(), key=lambda item: item.started)
            if active_only:
                jobs = [job for job in jobs if job.status == "running"]
            return [job.snapshot() for job in jobs]

    def active_types(self) -> list[str]:
        with self._lock:
            return sorted(self._active)

    def wait(self, job_id: str, timeout: float | None = None) -> bool:
        """Дождаться завершения задачи (для тестов и синхронных вызовов)."""
        deadline = None if timeout is None else time.monotonic() + timeout
        while True:
            with self._lock:
                job = self._jobs.get(job_id)
                if job is None:
                    return False
                if job.status != "running":
                    return True
            if deadline is not None and time.monotonic() >= deadline:
                return False
            time.sleep(0.01)

    def _prune_locked(self) -> None:
        """Держать реестр ограниченным: старые завершённые задачи удаляются."""
        finished = [
            job
            for job in self._jobs.values()
            if job.status != "running"
        ]
        extra = len(self._jobs) - self._keep_finished
        if extra <= 0:
            return
        for job in sorted(finished, key=lambda item: item.finished)[:extra]:
            self._jobs.pop(job.id, None)
