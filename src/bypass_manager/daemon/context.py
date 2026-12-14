"""Ядро демона: сборка зависимостей и исполнение операций (план §4).

``DaemonCore`` связывает состояние, шину событий, журнал и менеджер заданий
и реализует сквозной поток мутации (план §4.2):
 идемпотентность по ``operation_id`` (повтор — ДО проверки ревизии) →
под блокировкой сверка состояния/ревизии и фиксация принятой операции →
внешнее действие (задание) → публикация события после фиксации эффекта.

Бэкенд соединения — порт: первая реализация ``SimulatedBackend`` (тестовый
профиль с вымышленными узлами, без системных привилегий), реальные
платформенные бэкенды подключаются на этапе системных операций (P7).
"""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any, Protocol, runtime_checkable

from bypass_manager import __version__ as CORE_VERSION

from . import protocol, registry
from .errors import IpcError
from .events import EventBus
from .jobs import JobManager
from .journal import (
    JOURNAL_FILENAME,
    OP_ACCEPTED,
    OP_COMPLETED,
    JournalStore,
    fingerprint,
)
from .state import DaemonState
from .update_guard import UpdateGuard


@runtime_checkable
class ConnectionBackend(Protocol):
    """Порт фактического состояния соединения (системные эффекты — снаружи)."""

    def actual(self) -> str:
        """Фактическое состояние: ``stopped``/``running``/..."""
        ...

    def start(self) -> bool:
        ...

    def stop(self) -> bool:
        ...

    def restart(self) -> bool:
        ...


class SimulatedBackend:
    """Бэкенд без системных эффектов: состояние в памяти (тесты/разработка).

    Не трогает службы, TUN и прокси — только запись намерения для снимка.
    """

    def __init__(self) -> None:
        self._actual = "stopped"
        self._lock = threading.Lock()

    def actual(self) -> str:
        with self._lock:
            return self._actual

    def start(self) -> bool:
        with self._lock:
            self._actual = "running"
        return True

    def stop(self) -> bool:
        with self._lock:
            self._actual = "stopped"
        return True

    def restart(self) -> bool:
        with self._lock:
            self._actual = "running"
        return True


class DaemonCore:
    """Состояние + события + журнал + задания одного профиля демона."""

    def __init__(self, *, data_dir: Path | str, instance_id: str,
                 profile_id: str = "default",
                 backend: ConnectionBackend | None = None,
                 simulate: bool | None = None) -> None:
        self.data_dir = Path(data_dir)
        self.instance_id = instance_id
        self.profile_id = profile_id
        self.state = DaemonState(self.data_dir)
        self.bus = EventBus(instance_id)
        self.journal = JournalStore(self.data_dir / JOURNAL_FILENAME)
        # Аудит c2dbaa8, D01/D03: незавершённые записи прежнего экземпляра
        # (авария или закрытие во время работы) классифицируются при старте —
        # клиент не видит «вечных» заданий, история сохраняется.
        self.journal.recover_incomplete()
        # Аудит d5d0ed4, D01: состояние, оставленное старой версией
        # (принятые операции без задания, расхождения терминальных состояний),
        # выявляется при старте — клиент получает явный результат о сверке.
        self._reconciliation = self.journal.reconcile_legacy()
        self.jobs = JobManager(self.journal, self.bus)
        # Аудит c2dbaa8, D05: симуляция — ЯВНЫЙ тестовый режим. backend задан
        # — используем его; simulate=True — SimulatedBackend; simulate=False —
        # исполнителя нет (рабочий запуск до системных адаптеров P7: функции
        # соединения/проверок/аварийной остановки отвечают явным отказом);
        # ничего не задано — SimulatedBackend (дефолт библиотеки и тестов).
        if backend is not None:
            self.backend: ConnectionBackend | None = backend
        elif simulate is True:
            self.backend = SimulatedBackend()
        elif simulate is False:
            self.backend = None
        else:
            self.backend = SimulatedBackend()
        #: Один исполнитель записей на профиль (план §4.2).
        self.mutation_lock = threading.Lock()
        self._snapshot_lock = threading.RLock()
        #: Координация транзакции обновления (план §5).
        self.update_guard = UpdateGuard(self)

    def readiness(self) -> dict[str, Any]:
        """Готовность хранилища и рабочего потока (аудит c2dbaa8, D05).

        ``core.health`` раньше отвечал ``ok`` всегда; теперь проверяются
        открытое хранилище и живой поток исполнителя заданий.
        """
        # Аудит d5d0ed4, D01: сводка сверки состояния, оставленного старой
        # версией, — явный сигнал клиенту о необходимости сверки.
        return {"storage": self.journal.is_open(),
                "worker": self.jobs.worker_alive(),
                "executor": self.backend is not None,
                "reconciliation": self._reconciliation}

    def close(self) -> None:
        self.jobs.stop()
        # Аудит d5d0ed4, D03: журнал закрываем только после выхода потока
        # исполнителя. Раньше ``close()`` закрывал SQLite сразу по join с
        # таймаутом, и задание, доделывавшее длинную операцию, получало
        # ``ProgrammingError`` на закрытой базе. Сентинел очереди гарантирует
        # выход после текущего задания; ждём его с запасом.
        deadline = time.monotonic() + 30
        while self.jobs.worker_alive() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.journal.close()

    # -- снимок --------------------------------------------------------------

    def snapshot(self) -> dict[str, Any]:
        """Снимок профиля; ``seq`` и состояние — под одной критической секцией."""
        with self._snapshot_lock:
            seq = self.bus.current_seq()
            # Аудит c2dbaa8, D09: намерение и ревизия — в одной операции.
            intent, config_rev = self.state.connection_with_rev()
            # Аудит c2dbaa8, D05: без исполнителя туннель не поднимается —
            # честный «stopped», а не правдоподобный «running» симулятора.
            actual = (self.backend.actual() if self.backend is not None
                      else "stopped")
            level = "on" if actual == "running" else "off"
            return {
                "instance_id": self.instance_id,
                "seq": seq,
                "config_rev": config_rev,
                "catalog_rev": self.state.catalog_rev,
                "level": level,
                "connection": {
                    "desired": intent["desired"],
                    "actual": actual,
                    "selected": intent["selected"],
                },
                "jobs": self._active_jobs(),
            }

    def _active_jobs(self) -> list[dict[str, Any]]:
        # Аудит c2dbaa8, C12: активные задания фильтруются в базе до
        # ограничения количества — снимок не теряет активные задания за
        # пределами последних ста записей.
        return self.jobs.list_active(limit=100)

    # -- согласование (hello) ------------------------------------------------

    def negotiate(self, params: dict[str, Any],
                  service: str = "core") -> dict[str, Any]:
        """Выбрать общую версию API с обязательными возможностями (§3.2)."""
        api_versions = params.get("api_versions") or []
        supported = protocol.API_VERSION
        common = [v for v in api_versions
                  if isinstance(v, int) and not isinstance(v, bool)
                  and 1 <= v <= supported]
        if not common:
            raise IpcError(
                "API_INCOMPATIBLE",
                "Нет общей версии протокола API.",
                data={"supported_versions": [supported]},
                retryable=False)
        api_version = max(common)
        required = params.get("required") or []
        available = set(registry.capabilities_for(service))
        # Аудит c2dbaa8, D05: возможности формируются по подключённым
        # исполнителям. Без системного адаптера connection.control/checks/
        # panic не объявляются — клиент видит предел уже в hello и получает
        # API_INCOMPATIBLE на запросе недостающей возможности.
        # Аудит d5d0ed4, D05: update тоже не работает без исполнителя
        # (prepare/commit требуют паузы соединения) — не объявляем.
        if self.backend is None:
            available -= {"connection.control", "checks", "panic", "update"}
        missing = [str(cap) for cap in required if cap not in available]
        if missing:
            raise IpcError(
                "API_INCOMPATIBLE",
                "Недостающие возможности: " + ", ".join(missing),
                data={"missing": missing}, retryable=False)
        return {
            "api_version": api_version,
            "core_version": CORE_VERSION,
            "profile_id": self.profile_id,
            "instance_id": self.instance_id,
            "data_schema": protocol.DATA_SCHEMA,
            "snapshot_schema": protocol.SNAPSHOT_SCHEMA,
            "capabilities": sorted(available),
            "mode": "ready",
        }

    # -- мутации с идемпотентностью -----------------------------------------

    def run_mutate(self, method: str, params: dict[str, Any],
                   mutate_fn: Callable[[], dict[str, Any]],
                   job_kind: str,
                   pre_check: Callable[[], None] | None = None) -> \
            dict[str, Any]:
        """Принять мутацию: повтор → до проверки ревизии; иначе под блокировкой."""
        operation_id = str(params["operation_id"])
        if not operation_id:
            # Аудит c2dbaa8, D13: пустой ID не участвует в идемпотентности —
            # отклоняем до записи в журнал, иначе операция терялась.
            raise IpcError("INVALID_PARAMS",
                           "operation_id — непустая строка",
                           retryable=False)
        params_hash = fingerprint(method, params)
        existing = self.journal.find_operation(operation_id)
        if existing is not None:
            return self._replay_or_conflict(existing, method, params_hash)
        with self.mutation_lock:
            # Аудит c2dbaa8, U08: барьер приёма во время подготовленного
            # обновления — конфликтующие команды отклоняются (UPDATE_IN_PROGRESS).
            # Исключения: чтения (не идут через run_mutate) и аварийная
            # остановка. Блок под mutation_lock: уже запущенные конфликтные
            # задачи завершаются, повторная проверка — перед эффектом.
            if job_kind != "panic.disable_all" and \
                    self.update_guard.has_active():
                raise IpcError(
                    "UPDATE_IN_PROGRESS",
                    "Обновление уже идёт — команда отклонена.",
                    retryable=True)
            # Под блокировкой: ПОВТОРНАЯ сверка операции (аудит c2dbaa8, D02)
            # — два одновременных повтора не должны создать две задачи;
            # затем сверка состояния/ревизии и фиксация принятой операции —
            # до внешнего действия (план §4.2, шаг 3). Операция и задание —
            # одна транзакция (D01): сбой задания не оставляет операцию
            # без задания.
            existing = self.journal.find_operation(operation_id)
            if existing is not None:
                return self._replay_or_conflict(existing, method, params_hash)
            if pre_check is not None:
                pre_check()
            job_id = self.jobs.reserve(operation_id, method, params_hash,
                                       job_kind)
        # Аудит c2dbaa8, D06: kind передаётся в очередь — аварийная
        # остановка получает повышенный приоритет.
        self.jobs.enqueue(job_id, mutate_fn, job_kind)
        return {"operation_id": operation_id, "job_id": job_id,
                "status": protocol.JOB_QUEUED}

    def _replay_or_conflict(self, existing: dict[str, Any], method: str,
                            params_hash: str) -> dict[str, Any]:
        """Повтор принятой операции: прежний результат или явный конфликт."""
        if (existing["method"] == method
                and existing["params_hash"] == params_hash):
            return self._replay(existing)
        raise IpcError(
            "OPERATION_CONFLICT",
            "Тот же operation_id использован с другими параметрами.",
            retryable=False)

    def _replay(self, existing: dict[str, Any]) -> dict[str, Any]:
        """Повтор принятой операции: прежний результат или та же задача."""
        operation_id = existing["operation_id"]
        status = existing["status"]
        if status == OP_COMPLETED:
            job = self.journal.find_job_by_operation(operation_id)
            return {
                "operation_id": operation_id,
                "job_id": job["job_id"] if job else None,
                "status": job["state"] if job else OP_COMPLETED,
            }
        if status == OP_ACCEPTED:
            job = self.journal.find_job_by_operation(operation_id)
            return {
                "operation_id": operation_id,
                "job_id": job["job_id"] if job else None,
                "status": job["state"] if job else protocol.JOB_QUEUED,
            }
        # Аудит d5d0ed4, D14: известный отказ воспроизводится со своими
        # деталями (kind/message/data/retryable), а не обобщается до
        # OUTCOME_UNKNOWN; OUTCOME_UNKNOWN — только для незавершённой
        # операции без явной причины.
        result = json.loads(existing["result_json"]) \
            if existing["result_json"] else None
        if isinstance(result, dict) and result.get("error"):
            data = result.get("data")
            raise IpcError(
                str(result["error"]),
                str(result.get("message")
                    or "Операция ранее завершилась ошибкой."),
                data=data if isinstance(data, dict) else None,
                retryable=bool(result.get("retryable", False)))
        raise IpcError(
            "OUTCOME_UNKNOWN",
            "Операция ранее завершилась ошибкой — сверьте состояние.",
            retryable=False)

    # -- журнал операций -----------------------------------------------------

    def operation_result(self, operation_id: str) -> dict[str, Any]:
        op = self.journal.find_operation(operation_id)
        if op is None:
            return {"operation_id": operation_id, "status": "unknown",
                    "result": None}
        result = json.loads(op["result_json"]) if op["result_json"] else None
        return {"operation_id": operation_id, "method": op["method"],
                "status": op["status"], "result": result}
