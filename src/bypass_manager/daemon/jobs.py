"""Менеджер фоновых заданий: состояния, отмена, однопрофильный исполнитель.

Один исполнитель записей на профиль (план §4.2): задания выполняются
последовательно в фоновом потоке, поэтому мутации не пересекаются. Состояния
— ``protocol.JOB_STATES``; терминальные (``succeeded``/``failed``/
``cancelled``) сохраняют итог, автоматический повтор запрещён.

Отмена — самостоятельный запрос (план §4.3): принятая просьба отменить не
означает, что работа прекращена. Задание проверяет запрос отмены перед
стартом и на точках, безопасных для прерывания; во время неделимой стадии
публикации (``committing``) обычная отмена недоступна.

По завершении задание обновляет журнал (задание + операция) и публикует
событие ``job.finished`` — публикация идёт ПОСЛЕ фиксации эффекта.
"""

from __future__ import annotations

import json
import queue
import re
import threading
from collections.abc import Callable
from typing import Any

from . import protocol
from .errors import IpcError
from .events import EventBus
from .journal import OP_COMPLETED, OP_FAILED, JournalStore

#: Результат задания-функции: итоговое состояние + что изменилось.
JobFn = Callable[[], dict[str, Any]]

#: Безопасное представление скрытого значения (согласовано с handlers, C09).
_MASK = "***"

#: Значения секретных ключей в тексте исключений маскируются (аудит
#: d5d0ed4, C09): исключение исполнителя с токеном не должно попадать в
#: результат операции и событие сырым текстом.
_SECRET_TEXT = re.compile(
    r"(?i)\b(token|api[_-]?key|secret|password|passwd|credential|auth|key)"
    r"(\s*[=:]\s*)(\S+)")


def _redact_text(text: str) -> str:
    """Заменить значения секретных ключей безопасным представлением (C09)."""
    return _SECRET_TEXT.sub(
        lambda m: f"{m.group(1)}{m.group(2)}{_MASK}", text)


#: Ключи, значения которых скрываются в структурированных деталях отказа.
_SENSITIVE_KEYS = frozenset({
    "token", "key", "secret", "password", "passwd", "api_key", "apikey",
    "credential", "credentials", "auth", "authorization"})


def _mask_data(value: Any) -> Any:
    """Рекурсивно скрыть значения секретных ключей (аудит d5d0ed4, C09/D14).

    Безопасные детали отказа хранятся в результате операции, но значения
    секретных ключей не уходят клиенту в исходном виде.
    """
    if isinstance(value, dict):
        return {k: (_MASK if str(k).lower() in _SENSITIVE_KEYS
                    else _mask_data(v)) for k, v in value.items()}
    if isinstance(value, list):
        return [_mask_data(item) for item in value]
    return value


class JobManager:
    """Очередь заданий профиля и их исполнение в одном потоке."""

    def __init__(self, journal: JournalStore, bus: EventBus) -> None:
        self._journal = journal
        self._bus = bus
        self._lock = threading.Lock()
        # Аудит c2dbaa8, D01: счётчик продолжается от максимума в базе,
        # иначе после перезапуска выдавались бы уже занятые ID заданий.
        self._counter = journal.max_job_sequence()
        # Аудит c2dbaa8, D06: приоритетная очередь — аварийная остановка
        # (panic.disable_all, приоритет 0) не ждёт в общей FIFO за обычными
        # заданиями (приоритет 1). Элемент: (приоритет, seq, job_id, fn);
        # seq — разрядкость внутри приоритета (FIFO).
        self._queue: queue.PriorityQueue[
            tuple[int, float, str, JobFn | None]] = queue.PriorityQueue()
        self._enqueue_seq = 0
        self._worker = threading.Thread(target=self._run_loop,
                                        name="bypass-manager-jobs",
                                        daemon=True)
        self._worker.start()

    def worker_alive(self) -> bool:
        """Жив ли поток исполнителя (готовность для ``core.health``, D05)."""
        return self._worker.is_alive()

    def stop(self, timeout: float = 10.0) -> None:
        """Прекратить приём и дождаться потока ПЕРЕД закрытием БД.

        Аудит c2dbaa8, D03: раньше ``close()`` закрывал SQLite сразу, и
        поток, доделывавший задание, получал ``ProgrammingError: Cannot
        operate on a closed database``, а незавершённые задания оставались
        навсегда. Сентинел заставляет поток завершить текущее задание и
        выйти; ``join`` ждёт этого. Незавершённые записи классифицируются
        при следующем старте (``journal.recover_incomplete``).
        """
        # Сентинел сортируется перед любыми заданиями (приоритет 0, seq -inf).
        self._queue.put((0, float("-inf"), "", None))
        self._worker.join(timeout=timeout)

    def _next_job_id(self) -> str:
        with self._lock:
            self._counter += 1
            return f"j{self._counter}"

    def reserve(self, operation_id: str | None, method: str,
                params_hash: str, kind: str) -> str:
        """Атомарно зарезервировать операцию и задание (вызов под блокировкой).

        Аудит c2dbaa8, D01/D02: запись операции и задания — одна
        транзакция; сбой создания задания не оставляет операцию без
        задания. ID задания уникален между перезапусками.
        """
        job_id = self._next_job_id()
        self._journal.reserve_operation(operation_id, method, params_hash,
                                        job_id, kind, protocol.JOB_QUEUED)
        return job_id

    #: Тип задания-аварийной остановки: повышенный приоритет очереди (D06).
    _PANIC_KIND = "panic.disable_all"

    def enqueue(self, job_id: str, fn: JobFn, kind: str = "") -> None:
        """Поставить уже зарезервированное задание в очередь исполнения.

        Аудит c2dbaa8, D06: аварийная остановка получает повышенный
        приоритет и исполняется перед обычными заданиями в очереди.
        """
        priority = 0 if kind == self._PANIC_KIND else 1
        with self._lock:
            self._enqueue_seq += 1
            seq = float(self._enqueue_seq)
        self._queue.put((priority, seq, job_id, fn))

    def submit(self, operation_id: str | None, kind: str,
               fn: JobFn) -> str:
        """Зарегистрировать задание (``queued``) и поставить в очередь.

        Оставлен для вызовов вне ``run_mutate`` (без операции): резервация
        задания — отдельная запись, идемпотентность операции не требуется.
        """
        job_id = self._next_job_id()
        self._journal.create_job(job_id, operation_id, kind,
                                 protocol.JOB_QUEUED)
        self.enqueue(job_id, fn, kind)
        return job_id

    def cancel_queued_kind(self, kind: str) -> int:
        """Пометить отменой стоящие в очереди задания данного типа.

        Аудит c2dbaa8, D06: после аварийной остановки отложенный старт
        соединения недопустим — start-задания, поставленные до panic,
        отменяются (исполнитель видит запрос отмены перед стартом).
        """
        cancelled = 0
        for job in self._journal.find_queued_by_kind(kind):
            self._journal.update_job(str(job["job_id"]), cancel_requested=True)
            cancelled += 1
        return cancelled

    # -- исполнение ----------------------------------------------------------

    def _run_loop(self) -> None:
        while True:
            item = self._queue.get()
            _priority, _seq, job_id, fn = item
            if fn is None:
                return
            self._execute(job_id, fn)

    def _execute(self, job_id: str, fn: JobFn) -> None:
        job = self._journal.get_job(job_id)
        operation_id = job["operation_id"] if job else None
        if self._journal.is_cancel_requested(job_id):
            # Аудит c2dbaa8, D14: причина видна и в результате задания,
            # а не только в событии — после потери события клиент узнаёт итог.
            self._finish(job_id, operation_id, protocol.JOB_CANCELLED,
                         {"cancelled": True, "reason": "отменено до старта"})
            return
        self._journal.update_job(job_id, state=protocol.JOB_RUNNING)
        try:
            result = fn()
        except IpcError as exc:
            # D14: обезличенный kind и сообщение хранятся в результате
            # задания и операции — jobs.get/operations.get видят причину.
            # Аудит d5d0ed4, C09: текст очищается от секретов до сохранения.
            # Аудит d5d0ed4, D14: сохраняются безопасные детали отказа
            # (данные с замаскированными секретами) и признак повторяемости.
            self._finish(job_id, operation_id, protocol.JOB_FAILED,
                         {"error": exc.kind,
                          "message": _redact_text(exc.message),
                          "retryable": bool(exc.retryable),
                          "data": _mask_data(exc.data)})
            return
        except Exception as exc:  # noqa: BLE001 — шаг изолирован
            # Аудит d5d0ed4, C09: сырой текст исключения (может содержать
            # токен) маскируется до сохранения в результат и события.
            self._finish(job_id, operation_id, protocol.JOB_FAILED,
                         {"error": "INTERNAL_ERROR",
                          "message": _redact_text(
                              f"{type(exc).__name__}: {exc}")})
            return
        self._finish(job_id, operation_id, protocol.JOB_SUCCEEDED, result)

    def _finish(self, job_id: str, operation_id: str | None,
                state: str, result: dict[str, Any] | None, **extra: Any
                ) -> None:
        self._journal.update_job(job_id, state=state, result=result,
                                 finished=True)
        if operation_id:
            op_status = OP_COMPLETED if state == protocol.JOB_SUCCEEDED \
                else OP_FAILED
            self._journal.complete_operation(operation_id, op_status, result)
        event_payload: dict[str, Any] = {
            "job_id": job_id,
            "operation_id": operation_id,
            "status": state,
            **extra,
        }
        if isinstance(result, dict):
            event_payload.update(result)
        self._bus.publish("job.finished", **event_payload)

    # -- запросы клиента ------------------------------------------------------

    def cancel(self, job_id: str) -> dict[str, Any]:
        """Пометить задание отменой; итог решит исполнитель.

        Задание в терминальном состоянии отмене не подлежит; во время
        ``committing`` обычная отмена недоступна (неделимая публикация).
        """
        job = self._journal.get_job(job_id)
        if job is None:
            raise IpcError("INVALID_REQUEST", f"нет задания: {job_id}")
        state = job["state"]
        if state in protocol.JOB_TERMINAL:
            return {"job_id": job_id, "status": state, "cancelled": False}
        if state == protocol.JOB_COMMITTING:
            raise IpcError("BUSY",
                           "Идёт публикация — отмена недоступна.",
                           retryable=True)
        self._journal.update_job(job_id, cancel_requested=True)
        if state == protocol.JOB_QUEUED:
            # Ещё не стартовало: исполнитель увидит запрос и отменит.
            pass
        return {"job_id": job_id, "status": state, "cancelled": True}

    def get(self, job_id: str) -> dict[str, Any] | None:
        job = self._journal.get_job(job_id)
        if job is None:
            return None
        return self._present(job)

    def list(self, state: str | None = None,
             limit: int = 50) -> list[dict[str, Any]]:
        return [self._present(job)
                for job in self._journal.list_jobs(state=state, limit=limit)]

    def list_active(self, limit: int = 100) -> list[dict[str, Any]]:
        """Задания в нетерминальных состояниях (аудит c2dbaa8, C12).

        Фильтрация — в базе до ограничения количества: снимок не теряет
        активные задания за пределами последних ``limit`` записей.
        """
        return [self._present(job)
                for job in self._journal.list_jobs_not_in(
                    protocol.JOB_TERMINAL, limit=limit)]

    @staticmethod
    def _present(job: dict[str, Any]) -> dict[str, Any]:
        out = {
            "job_id": job["job_id"],
            "operation_id": job["operation_id"],
            "kind": job["kind"],
            "state": job["state"],
            "cancel_requested": bool(job["cancel_requested"]),
        }
        for field in ("progress_json", "result_json"):
            value = job.get(field)
            key = field.replace("_json", "")
            out[key] = json.loads(value) if value else None
        return out
