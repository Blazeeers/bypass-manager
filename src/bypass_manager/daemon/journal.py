"""Долговечный журнал операций и заданий профиля (SQLite, план §4.2).

Отдельная локальная база на профиль: операции (идемпотентность по
``operation_id``) и задания (фазы наблюдения). Существующие пользовательские
JSON остаются на месте; транзакция SQLite НЕ охватывает подмену JSON и
системные действия — намерение, контрольная сумма исходника и ожидаемого
результата записываются до замены (см. ``update_guard``/обработчики).

Чувствительные параметры в журнал не пишутся: хранится защищённый
отпечаток (``fingerprint``) — sha256 канонического JSON. Повтор с тем же
``operation_id`` и тем же отпечатком возвращает прежний результат; иной
отпечаток — ``OPERATION_CONFLICT``.

Потоки: соединение SQLite с ``check_same_thread=False`` и общий ``Lock`` —
демон обслуживает соединения в потоках.
"""

from __future__ import annotations

import hashlib
import json
import sqlite3
import threading
import time
from pathlib import Path
from typing import Any

from . import protocol

#: Имя файла журнала в каталоге данных профиля.
JOURNAL_FILENAME = "operations.db"

#: Статусы операции в журнале.
OP_ACCEPTED = "accepted"
OP_COMPLETED = "completed"
OP_FAILED = "failed"

_SCHEMA = """
CREATE TABLE IF NOT EXISTS operations (
    operation_id TEXT PRIMARY KEY,
    method       TEXT NOT NULL,
    params_hash  TEXT NOT NULL,
    status       TEXT NOT NULL,
    result_json  TEXT,
    created_at   REAL NOT NULL,
    updated_at   REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
    job_id           TEXT PRIMARY KEY,
    operation_id     TEXT,
    kind             TEXT NOT NULL,
    state            TEXT NOT NULL,
    progress_json    TEXT,
    result_json      TEXT,
    cancel_requested INTEGER NOT NULL DEFAULT 0,
    created_at       REAL NOT NULL,
    updated_at       REAL NOT NULL,
    finished_at      REAL
);
CREATE INDEX IF NOT EXISTS jobs_state_idx ON jobs (state);
"""


def fingerprint(method: str, params: dict[str, Any]) -> str:
    """Защищённый отпечаток операции: sha256 канонического JSON параметров.

    Каноника — сортировка ключей и компактный разделитель; исходные значения
    в журнал не попадают (план §4.2).
    """
    canonical = json.dumps({"method": method, "params": params},
                           ensure_ascii=False, sort_keys=True,
                           separators=(",", ":"), default=str)
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


class JournalStore:
    """Операции и задания профиля в SQLite; потокобезопасно (Lock)."""

    def __init__(self, path: Path) -> None:
        self._path = Path(path)
        self._path.parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        self._closed = False
        self._conn = sqlite3.connect(str(self._path), check_same_thread=False)
        self._conn.row_factory = sqlite3.Row
        with self._lock:
            self._conn.execute("PRAGMA journal_mode=WAL")
            self._conn.executescript(_SCHEMA)
            self._conn.commit()

    def close(self) -> None:
        with self._lock:
            self._closed = True
            self._conn.close()

    def is_open(self) -> bool:
        """Открыто ли хранилище (готовность для ``core.health``, аудит D05)."""
        with self._lock:
            return not self._closed

    # -- восстановление после перезапуска (аудит c2dbaa8, D01/D03) ----------

    def max_job_sequence(self) -> int:
        """Наибольший числовой суффикс существующего ID задания (``j<N>``).

        Счётчик заданий в памяти начинается с нуля, а строки SQLite
        остаются между запусками: после перезапуска демон выдавал уже
        занятые идентификаторы (UNIQUE constraint failed). Новый экземпляр
        продолжает нумерацию от максимума в базе.
        """
        with self._lock:
            rows = self._conn.execute("SELECT job_id FROM jobs").fetchall()
        max_n = 0
        for row in rows:
            job_id = str(row["job_id"])
            if job_id.startswith("j") and job_id[1:].isdigit():
                max_n = max(max_n, int(job_id[1:]))
        return max_n

    #: Состояния задания, которые прежний экземпляр не успел завершить.
    _INCOMPLETE_STATES = ("queued", "running", "committing", "waiting_user")

    def recover_incomplete(self) -> list[str]:
        """Классифицировать незавершённые записи после перезапуска.

        Очередь заданий — в памяти процесса; после штатного завершения или
        аварии строки ``queued``/``running``/``committing`` остаются в базе
        навсегда, а клиент видит «вечное задание». Каждая такая запись
        помечается ``failed`` с явной причиной «прервано перезапуском»,
        её операция — ``failed``. История сохраняется, база не удаляется;
        слепой повтор системных действий не выполняется — итог честно
        помечен как неопределённый.
        """
        now = time.time()
        interrupted = json.dumps(
            {"error": "INTERRUPTED",
             "message": "задание прервано перезапуском демона — итог "
                        "неопределён, сверьте состояние"},
            ensure_ascii=False)
        with self._lock:
            rows = self._conn.execute(
                f"SELECT job_id, operation_id FROM jobs WHERE state IN "
                f"({', '.join('?' * len(self._INCOMPLETE_STATES))})",
                self._INCOMPLETE_STATES).fetchall()
            for row in rows:
                self._conn.execute(
                    "UPDATE jobs SET state = ?, result_json = ?, "
                    "updated_at = ?, finished_at = ? WHERE job_id = ?",
                    ("failed", interrupted, now, now, row["job_id"]))
                if row["operation_id"]:
                    self._conn.execute(
                        "UPDATE operations SET status = ?, updated_at = ? "
                        "WHERE operation_id = ? AND status = ?",
                        (OP_FAILED, now, row["operation_id"], OP_ACCEPTED))
            self._conn.commit()
        return [str(row["job_id"]) for row in rows]

    def reconcile_legacy(self) -> dict[str, list[str]]:
        """Миграция состояния, оставленного старой версией (аудит d5d0ed4,
        D01).

        Старая версия фиксировала операцию отдельно от задания: при сбое
        создания задания (коллизия ID) операция оставалась ``accepted`` без
        задания, а обрыв между терминальной записью задания и записью
        операции оставлял таблицы в расхождении. Восстановление, которое
        начинается с таблицы jobs, такие записи не видит. Выявляем их
        отдельно: ``accepted``-операции без задания помечаются ``failed`` с
        явным результатом «требуется сверка» (история сохраняется, старое
        внешнее действие вслепую не повторяется); расхождения терминальных
        состояний только репортятся — строки не переписываем.
        """
        now = time.time()
        reconcile_result = json.dumps(
            {"error": "OUTCOME_UNKNOWN",
             "message": "операция принята старой версией без задания — итог "
                        "неопределён, требуется сверка",
             "retryable": False},
            ensure_ascii=False)
        with self._lock:
            orphaned = [str(row["operation_id"]) for row in
                        self._conn.execute(
                            "SELECT o.operation_id FROM operations o "
                            "LEFT JOIN jobs j ON j.operation_id = "
                            "o.operation_id "
                            "WHERE o.status = ? AND j.job_id IS NULL",
                            (OP_ACCEPTED,))]
            for operation_id in orphaned:
                self._conn.execute(
                    "UPDATE operations SET status = ?, result_json = ?, "
                    "updated_at = ? WHERE operation_id = ?",
                    (OP_FAILED, reconcile_result, now, operation_id))
            mismatched = [str(row["operation_id"]) for row in
                          self._conn.execute(
                              "SELECT DISTINCT o.operation_id FROM "
                              "operations o JOIN jobs j ON "
                              "j.operation_id = o.operation_id "
                              "WHERE (o.status = ? AND j.state IN "
                              "(?, ?, ?)) "
                              "OR (o.status = ? AND j.state IN (?, ?)) "
                              "OR (o.status = ? AND j.state = ?)",
                              (OP_ACCEPTED, *protocol.JOB_TERMINAL,
                               OP_COMPLETED, protocol.JOB_FAILED,
                               protocol.JOB_CANCELLED,
                               OP_FAILED, protocol.JOB_SUCCEEDED))]
            self._conn.commit()
        return {"orphaned": orphaned, "mismatched": mismatched}

    # -- операции ------------------------------------------------------------

    def find_operation(self, operation_id: str) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM operations WHERE operation_id = ?",
                (operation_id,)).fetchone()
        return dict(row) if row is not None else None

    def record_operation(self, operation_id: str, method: str,
                         params_hash: str, status: str,
                         result: dict[str, Any] | None = None) -> None:
        now = time.time()
        result_json = json.dumps(result, ensure_ascii=False) \
            if result is not None else None
        with self._lock:
            self._conn.execute(
                """INSERT INTO operations
                   (operation_id, method, params_hash, status, result_json,
                    created_at, updated_at)
                   VALUES (?, ?, ?, ?, ?, ?, ?)
                   ON CONFLICT(operation_id) DO UPDATE SET
                     status = excluded.status,
                     result_json = excluded.result_json,
                     updated_at = excluded.updated_at""",
                (operation_id, method, params_hash, status, result_json,
                 now, now))
            self._conn.commit()

    def reserve_cancel(self, operation_id: str, method: str,
                       params_hash: str) -> tuple[str, dict[str, Any] | None]:
        """Атомарно зарезервировать operation_id отмены (аудит 80dec1f, D13).

        Раньше проверка (``find_operation``) и запись (``record_operation``)
        были разными захватами блокировки: две одновременные отмены разных
        заданий с одним ID обе читали «ID свободен» и обе записывали
        результат (вторая затирала первую), конфликт не сообщался. Теперь
        проверка и резервация — одна критическая секция:
        ``("reserved", None)`` — ID свободен и зарезервирован;
        ``("repeat", result)`` — точный повтор (тот же отпечаток), исходный
        результат; ``("conflict", None)`` — ID занят другим отпечатком.
        """
        with self._lock:
            row = self._conn.execute(
                "SELECT method, params_hash, result_json FROM operations "
                "WHERE operation_id = ?", (operation_id,)).fetchone()
            if row is not None:
                if (row["method"] == method
                        and row["params_hash"] == params_hash):
                    stored = (json.loads(row["result_json"])
                              if row["result_json"] else None)
                    return ("repeat", stored)
                return ("conflict", None)
            now = time.time()
            self._conn.execute(
                "INSERT INTO operations (operation_id, method, params_hash, "
                "status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
                (operation_id, method, params_hash, OP_ACCEPTED, now, now))
            self._conn.commit()
            return ("reserved", None)

    def list_operations(self, limit: int = 50) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                "SELECT * FROM operations ORDER BY updated_at DESC LIMIT ?",
                (limit,)).fetchall()
        return [dict(row) for row in rows]

    def reserve_operation(self, operation_id: str, method: str,
                          params_hash: str, job_id: str, kind: str,
                          job_state: str) -> None:
        """Атомарно записать операцию И задание в одной транзакции.

        Аудит c2dbaa8, D01/D02: раньше операция фиксировалась отдельно от
        задания — при сбое создания задачи (занятый ID, гонка повторов)
        операция оставалась ``accepted`` без задания, а два одновременных
        повтора создавали две задачи. Теперь: обе записи — одна транзакция
        (сбой задания откатывает и операцию); ``INSERT`` без
        ``ON CONFLICT`` — повторный ``operation_id`` падает с
        IntegrityError, и вызывающий обязан был сверить операцию раньше.
        """
        now = time.time()
        with self._lock:
            try:
                self._conn.execute(
                    """INSERT INTO operations
                       (operation_id, method, params_hash, status,
                        result_json, created_at, updated_at)
                       VALUES (?, ?, ?, ?, NULL, ?, ?)""",
                    (operation_id, method, params_hash, OP_ACCEPTED,
                     now, now))
                self._conn.execute(
                    """INSERT INTO jobs
                       (job_id, operation_id, kind, state,
                        created_at, updated_at)
                       VALUES (?, ?, ?, ?, ?, ?)""",
                    (job_id, operation_id, kind, job_state, now, now))
                self._conn.commit()
            except sqlite3.Error:
                self._conn.rollback()
                raise

    def complete_operation(self, operation_id: str, status: str,
                           result: dict[str, Any] | None = None) -> None:
        """Зафиксировать итог операции (метод/отпечаток уже записаны)."""
        now = time.time()
        result_json = json.dumps(result, ensure_ascii=False) \
            if result is not None else None
        with self._lock:
            self._conn.execute(
                "UPDATE operations SET status = ?, result_json = ?, "
                "updated_at = ? WHERE operation_id = ?",
                (status, result_json, now, operation_id))
            self._conn.commit()

    def find_job_by_operation(self, operation_id: str
                              ) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM jobs WHERE operation_id = ? "
                "ORDER BY created_at DESC LIMIT 1",
                (operation_id,)).fetchone()
        return dict(row) if row is not None else None

    # -- задания -------------------------------------------------------------

    def create_job(self, job_id: str, operation_id: str | None,
                   kind: str, state: str) -> None:
        now = time.time()
        with self._lock:
            self._conn.execute(
                """INSERT INTO jobs
                   (job_id, operation_id, kind, state, created_at, updated_at)
                   VALUES (?, ?, ?, ?, ?, ?)""",
                (job_id, operation_id, kind, state, now, now))
            self._conn.commit()

    def get_job(self, job_id: str) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM jobs WHERE job_id = ?", (job_id,)).fetchone()
        return dict(row) if row is not None else None

    def list_jobs(self, state: str | None = None,
                  limit: int = 50) -> list[dict[str, Any]]:
        with self._lock:
            if state is None:
                rows = self._conn.execute(
                    "SELECT * FROM jobs ORDER BY created_at DESC LIMIT ?",
                    (limit,)).fetchall()
            else:
                rows = self._conn.execute(
                    "SELECT * FROM jobs WHERE state = ? "
                    "ORDER BY created_at DESC LIMIT ?",
                    (state, limit)).fetchall()
        return [dict(row) for row in rows]

    def find_queued_by_kind(self, kind: str) -> list[dict[str, Any]]:
        """Задания данного типа в состоянии ``queued`` (аудит c2dbaa8, D06)."""
        with self._lock:
            rows = self._conn.execute(
                "SELECT * FROM jobs WHERE kind = ? AND state = ?",
                (kind, "queued")).fetchall()
        return [dict(row) for row in rows]

    def list_jobs_not_in(self, states: tuple[str, ...],
                         limit: int = 100) -> list[dict[str, Any]]:
        """Задания вне перечисленных состояний (аудит c2dbaa8, C12).

        Фильтрация выполняется в базе ДО ограничения количества — снимок
        не теряет активные задания за пределами последних ``limit`` записей.
        """
        if not states:
            return []
        placeholders = ", ".join("?" * len(states))
        with self._lock:
            rows = self._conn.execute(
                f"SELECT * FROM jobs WHERE state NOT IN ({placeholders}) "
                f"ORDER BY created_at DESC LIMIT ?",
                (*states, limit)).fetchall()
        return [dict(row) for row in rows]

    def update_job(self, job_id: str, *, state: str | None = None,
                   progress: dict[str, Any] | None = None,
                   result: dict[str, Any] | None = None,
                   cancel_requested: bool | None = None,
                   finished: bool = False) -> None:
        now = time.time()
        sets = ["updated_at = ?"]
        args: list[Any] = [now]
        if state is not None:
            sets.append("state = ?")
            args.append(state)
        if progress is not None:
            sets.append("progress_json = ?")
            args.append(json.dumps(progress, ensure_ascii=False))
        if result is not None:
            sets.append("result_json = ?")
            args.append(json.dumps(result, ensure_ascii=False))
        if cancel_requested is not None:
            sets.append("cancel_requested = ?")
            args.append(1 if cancel_requested else 0)
        if finished:
            sets.append("finished_at = ?")
            args.append(now)
        args.append(job_id)
        with self._lock:
            self._conn.execute(
                f"UPDATE jobs SET {', '.join(sets)} WHERE job_id = ?",
                args)
            self._conn.commit()

    def is_cancel_requested(self, job_id: str) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT cancel_requested FROM jobs WHERE job_id = ?",
                (job_id,)).fetchone()
        return bool(row and row["cancel_requested"])
