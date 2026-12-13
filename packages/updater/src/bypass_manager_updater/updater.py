"""Обновлятор: транзакционная установка и откат (план §5).

``Updater`` ведёт транзакцию обновления по фазам ``phases``: находит
совместимого кандидата, стенджирует его, через координатор просит демон
поставить соединение на паузу (``draining``), резервирует текущее
состояние (``backed_up``), переключает файлы (``switching``), сверяет
целостность (``verifying``) и фиксирует (``committed``). Сбой после
``draining`` запускает откат (``rolling_back`` → ``rolled_back``).

Файловые операции выполняются в каталогах профиля обновлятора (действующая
установка, стенджида, резервная копия); внешняя сеть и системные права не
нужны — достаточно локального каталога выпусков.
"""

from __future__ import annotations

import json
import shutil
import threading
import time
import uuid
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .coordinator import DaemonCoordinator
from .phases import (
    PHASE_BACKED_UP,
    PHASE_CHECKING,
    PHASE_COMMITTED,
    PHASE_DRAINING,
    PHASE_FAILED,
    PHASE_ROLLED_BACK,
    PHASE_ROLLING_BACK,
    PHASE_STAGING,
    PHASE_SWITCHING,
    PHASE_VERIFYING,
    UNINTERRUPTIBLE,
    assert_transition,
    needs_rollback,
)
from .policy import UpdatePolicy, load_policy, save_policy
from .releases import Release, ReleaseSource, compute_checksum

#: Имена подкаталогов в каталоге данных обновлятора.
INSTALL_DIRNAME = "install"
STAGING_DIRNAME = "staging"
BACKUP_DIRNAME = "backup"


def _dir_has_files(path: Path) -> bool:
    """Есть ли в каталоге (рекурсивно) хотя бы один файл (аудит c2dbaa8, U02)."""
    return any(child.is_file() for child in path.rglob("*"))


class UpdateError(Exception):
    """Отказ обновлятора: кандидат не найден/несовместим, сбой транзакции."""

    def __init__(self, message: str, *, kind: str = "INVALID_REQUEST") -> None:
        super().__init__(message)
        self.kind = kind


@dataclass
class Transaction:
    """Состояние текущей транзакции обновления."""

    transaction_id: str
    operation_id: str
    release_id: str
    phase: str = PHASE_CHECKING
    error: str | None = None
    started_at: float = field(default_factory=time.time)
    finished_at: float | None = None
    #: Версия ядра до начала установки (для отката к предыдущей).
    previous_version: str = ""
    #: Версия кандидата, зафиксированная в фазе checking (аудит c2dbaa8,
    #: U14): при коммите источник больше НЕ опрашивается повторно — версия
    #: не может относиться к другому содержимому.
    version: str = ""
    #: Версия РАБОТАЮЩЕГО ядра на момент коммита (аудит c2dbaa8, U04):
    #: файлы уже переключены, но запущенный демон может исполнять старое
    #: ядро — смену подтверждает только его ответ, а не маркер на диске.
    running_version: str = ""

    def to_dict(self) -> dict[str, Any]:
        return {"transaction_id": self.transaction_id,
                "operation_id": self.operation_id,
                "release_id": self.release_id, "phase": self.phase,
                "error": self.error, "started_at": self.started_at,
                "finished_at": self.finished_at,
                "previous_version": self.previous_version,
                "version": self.version,
                "running_version": self.running_version}

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> Transaction:
        """Восстановить транзакцию из сохранённого состояния (аудит U05)."""
        return cls(transaction_id=str(data["transaction_id"]),
                   operation_id=str(data["operation_id"]),
                   release_id=str(data["release_id"]),
                   phase=str(data.get("phase", PHASE_CHECKING)),
                   error=data.get("error"),
                   started_at=float(data.get("started_at", time.time())),
                   finished_at=data.get("finished_at"),
                   previous_version=str(data.get("previous_version", "")),
                   version=str(data.get("version", "")),
                   running_version=str(data.get("running_version", "")))


class Updater:
    """Транзакционное обновление профиля с откатом."""

    def __init__(self, *, data_dir: Path | str,
                 release_source: ReleaseSource,
                 coordinator: DaemonCoordinator,
                 active_version: str,
                 policy: UpdatePolicy | None = None) -> None:
        self._data_dir = Path(data_dir)
        self._source = release_source
        self._coordinator = coordinator
        self._active_version = active_version
        self._policy = policy if policy is not None else \
            load_policy(self._data_dir)
        self._install_dir = self._data_dir / INSTALL_DIRNAME
        self._staging_dir = self._data_dir / STAGING_DIRNAME
        self._backup_dir = self._data_dir / BACKUP_DIRNAME
        #: Путь файла контрольной суммы резервной копии (аудит c2dbaa8, U01).
        self._backup_checksum_path = self._data_dir / "backup.sha256"
        #: Путь журнала транзакции (аудит c2dbaa8, U05).
        self._transaction_path = self._data_dir / "transaction.json"
        # Аудит c2dbaa8, U03: единый владелец операций установки и отката на
        # каталог — install и rollback не могут исполняться одновременно.
        self._op_lock = threading.Lock()
        # Аудит c2dbaa8, U05: история установки и возможность отката
        # переживают перезапуск — транзакция восстанавливается с диска.
        self._transaction: Transaction | None = self._load_transaction()

    def _load_transaction(self) -> Transaction | None:
        """Восстановить транзакцию с диска; битый журнал — как отсутствующий."""
        if not self._transaction_path.exists():
            return None
        try:
            data = json.loads(self._transaction_path.read_text(
                encoding="utf-8"))
            if not isinstance(data, dict):
                return None
            return Transaction.from_dict(data)
        except (OSError, ValueError, KeyError, TypeError):
            return None

    def _save_transaction(self, transaction: Transaction | None) -> None:
        """Сохранить состояние транзакции на диск (атомарно)."""
        self._data_dir.mkdir(parents=True, exist_ok=True)
        if transaction is None:
            if self._transaction_path.exists():
                try:
                    self._transaction_path.unlink()
                except OSError:
                    pass
            return
        tmp = self._transaction_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(transaction.to_dict(), ensure_ascii=False,
                                  indent=2), encoding="utf-8")
        tmp.replace(self._transaction_path)

    def _set_phase(self, transaction: Transaction, new_phase: str) -> None:
        """Сменить фазу через проверку автомата переходов (аудит U03).

        Недопустимый переход — ошибка исполнителя, а не тихая смена фазы.
        """
        assert_transition(transaction.phase, new_phase)
        transaction.phase = new_phase

    # -- чтение --------------------------------------------------------------

    def _running_core_version(self) -> str | None:
        """Версия РАБОТАЮЩЕГО ядра у координатора (аудит c2dbaa8, U04).

        Координатор может не поддерживать запрос версии (тестовые заглушки)
        — тогда None. Демон недоступен/ошибается — тоже None: смена версии
        по работающему экземпляру в этом случае не подтверждена.
        """
        getter = getattr(self._coordinator, "running_core_version", None)
        if getter is None:
            return None
        try:
            return getter()
        except Exception:  # noqa: BLE001 — демон недоступен: версия неизвестна
            return None

    def status(self) -> dict[str, Any]:
        """Текущий статус обновлятора и транзакции.

        Аудит c2dbaa8, U04: смена версии считается подтверждённой
        (``switch_confirmed``) только когда РАБОТАЮЩИЙ экземпляр через
        координатор сообщает ту же версию, что и установка на диске. Версия
        на диске (``active_version``) сама по себе не доказывает, что
        запущенное ядро переключилось — демон мог лишь перечитать JSON.
        """
        running = self._running_core_version()
        confirmed = bool(running) and running == self._active_version
        return {"active_version": self._active_version,
                "running_version": running,
                "switch_confirmed": confirmed,
                "policy": self._policy.to_dict(),
                "transaction": self._transaction.to_dict()
                if self._transaction else None}

    def check(self) -> dict[str, Any]:
        """Фаза ``checking``: список совместимых кандидатов."""
        candidates = []
        for release in self._source.available():
            compatible = self._policy.is_compatible(release.version,
                                                    release.channel)
            candidates.append({"release_id": release.release_id,
                               "version": release.version,
                               "channel": release.channel,
                               "compatible": compatible})
        return {"active_version": self._active_version,
                "candidates": candidates}

    def policy_get(self) -> dict[str, Any]:
        return self._policy.to_dict()

    def policy_set(self, patch: dict[str, Any]) -> dict[str, Any]:
        self._policy.validate_patch(patch)
        if "channel" in patch:
            self._policy.channel = str(patch["channel"])
        if "auto_update" in patch:
            self._policy.auto_update = bool(patch["auto_update"])
        if "min_version" in patch:
            self._policy.min_version = patch["min_version"]
        if "max_version" in patch:
            self._policy.max_version = patch["max_version"]
        save_policy(self._data_dir, self._policy)
        return self._policy.to_dict()

    # -- установка -----------------------------------------------------------

    def install(self, operation_id: str, release_id: str,
                expected_active_version: str,
                allow_interrupt: bool = False) -> dict[str, Any]:
        """Установить выпуск транзакцией с откатом при сбое."""
        # Аудит c2dbaa8, U03: установка и откат — один владелец на каталог.
        with self._op_lock:
            return self._install_locked(operation_id, release_id,
                                        expected_active_version,
                                        allow_interrupt)

    def _install_locked(self, operation_id: str, release_id: str,
                        expected_active_version: str,
                        allow_interrupt: bool) -> dict[str, Any]:
        # Аудит c2dbaa8, U09: повтор по operation_id — повторная установка
        # с тем же operation_id возвращает прежний результат и НЕ исполняет
        # транзакцию заново (иначе координатор получал второй prepare/abort,
        # а итог противоречил действующей версии и маркеру на диске).
        if self._transaction is not None and \
                self._transaction.operation_id == operation_id and \
                self._transaction.phase in (PHASE_COMMITTED,
                                            PHASE_ROLLED_BACK,
                                            PHASE_FAILED):
            return self._transaction.to_dict()
        if self._transaction is not None and \
                self._transaction.phase not in (PHASE_COMMITTED,
                                                PHASE_ROLLED_BACK,
                                                PHASE_FAILED):
            raise UpdateError("обновление уже идёт", kind="UPDATE_IN_PROGRESS")
        if self._active_version != expected_active_version:
            raise UpdateError(
                f"действующая версия {self._active_version} != "
                f"ожидаемой {expected_active_version}",
                kind="DATA_INCOMPATIBLE")

        transaction = Transaction(transaction_id=f"tx-{uuid.uuid4().hex[:12]}",
                                  operation_id=operation_id,
                                  release_id=release_id,
                                  previous_version=self._active_version)
        self._transaction = transaction
        backup_path: Path | None = None
        try:
            release = self._checking(transaction)
            self._staging(transaction, release)
            self._draining(transaction)
            backup_path = self._backup_current()
            self._set_phase(transaction, PHASE_BACKED_UP)
            self._switching(transaction, release)
            self._verifying(transaction, release)
            self._commit(transaction)
        except UpdateError as exc:
            return self._fail(transaction, exc, backup_path)
        except Exception as exc:  # noqa: BLE001 — сбой транзакции → откат
            return self._fail(transaction, UpdateError(str(exc)), backup_path)
        return transaction.to_dict()

    def _checking(self, transaction: Transaction) -> Release:
        transaction.phase = PHASE_CHECKING
        release = self._source.find(transaction.release_id)
        if release is None:
            raise UpdateError(f"выпуск не найден: {transaction.release_id}")
        if not self._policy.is_compatible(release.version, release.channel):
            raise UpdateError(
                f"выпуск {release.version} несовместим с политикой",
                kind="DATA_INCOMPATIBLE")
        # Аудит c2dbaa8, U14: версия кандидата фиксируется ОДИН раз.
        transaction.version = release.version
        return release

    def _staging(self, transaction: Transaction, release: Release) -> None:
        self._set_phase(transaction, PHASE_STAGING)
        self._source.stage(release, self._staging_dir)
        if release.staged_path is None or not release.staged_path.exists():
            raise UpdateError("стенджиция не дала файлов")
        # Аудит c2dbaa8, U02: пустой выпуск подтверждать нельзя — равенство
        # двух пустых наборов контрольных сумм не доказывает наличие ядра.
        # Минимальный состав проверяется ДО паузы демона: отказ сохраняет
        # действующую версию и последнюю пригодную копию нетронутыми.
        if not _dir_has_files(release.staged_path):
            raise UpdateError(
                f"выпуск {release.release_id} пуст — установка отклонена",
                kind="DATA_INCOMPATIBLE")

    def _draining(self, transaction: Transaction) -> None:
        self._set_phase(transaction, PHASE_DRAINING)
        self._coordinator.prepare_update(transaction.transaction_id)

    def _backup_current(self) -> Path:
        backup_path = self._backup_dir
        if backup_path.exists():
            shutil.rmtree(backup_path)
        backup_path.parent.mkdir(parents=True, exist_ok=True)
        if self._install_dir.exists():
            shutil.copytree(self._install_dir, backup_path)
        else:
            backup_path.mkdir(parents=True)
        # Аудит c2dbaa8, U01: контрольная сумма копии фиксируется при
        # резервировании — откат сверяет целостность до изменения активного
        # каталога.
        self._backup_checksum_path.write_text(
            compute_checksum(backup_path), encoding="utf-8")
        return backup_path

    def _switching(self, transaction: Transaction, release: Release) -> None:
        self._set_phase(transaction, PHASE_SWITCHING)
        assert release.staged_path is not None
        if self._install_dir.exists():
            shutil.rmtree(self._install_dir)
        shutil.copytree(release.staged_path, self._install_dir)

    def _verifying(self, transaction: Transaction, release: Release) -> None:
        self._set_phase(transaction, PHASE_VERIFYING)
        actual = compute_checksum(self._install_dir)
        if actual != release.checksum:
            raise UpdateError("контрольная сумма установки не совпала",
                              kind="VERIFY_FAILED")

    def _commit(self, transaction: Transaction) -> None:
        self._coordinator.commit_update(transaction.transaction_id)
        self._set_phase(transaction, PHASE_COMMITTED)
        transaction.finished_at = time.time()
        # Действующая версия меняется после успешной фиксации. Аудит
        # c2dbaa8, U14: версия берётся из зафиксированной в checking,
        # а не повторным запросом источника (иначе она могла относиться
        # к другому содержимому).
        if transaction.version:
            self._active_version = transaction.version
        # Аудит c2dbaa8, U04: фиксируем версию РАБОТАЮЩЕГО ядра на момент
        # коммита. Файлы уже переключены, но запущенный демон может ещё
        # исполнять старое ядро — поэтому версия на диске и версия
        # работающего экземпляра фиксируются раздельно (status сверяет их).
        transaction.running_version = self._running_core_version() or ""
        # Аудит c2dbaa8, U05: зафиксированная транзакция сохраняется —
        # откат к предыдущей версии возможен и после перезапуска.
        self._save_transaction(transaction)

    # -- откат ---------------------------------------------------------------

    def rollback(self, operation_id: str,
                 transaction_id: str | None = None) -> dict[str, Any]:
        """Вернуть предыдущую версию ядра (явная команда пользователя).

        Работает для незавершённой транзакции (снимает паузу демона через
        ``abort_update``) и для уже закоммиченной (возврат к предыдущей
        версии из резервной копии — «новая версия не запускается»).
        Повторный откат уже откатанной/проваленной транзакции отклоняется.
        """
        # Аудит c2dbaa8, U03: откат — тот же владелец операций, что и
        # установка; одновременные откат и установка дают противоречивый
        # итог только при раздельных владельцах.
        with self._op_lock:
            return self._rollback_locked(operation_id, transaction_id)

    def _rollback_locked(self, operation_id: str,
                         transaction_id: str | None) -> dict[str, Any]:
        transaction = self._transaction
        if transaction is None:
            raise UpdateError("нет транзакции для отката")
        if transaction_id is not None and \
                transaction.transaction_id != transaction_id:
            raise UpdateError(
                f"транзакция {transaction_id} не является текущей")
        if transaction.phase in (PHASE_ROLLED_BACK, PHASE_FAILED):
            raise UpdateError("транзакция уже завершена",
                              kind="UPDATE_IN_PROGRESS")
        # Аудит c2dbaa8, U03: отмена на неделимой стадии публикации
        # (switching/verifying) блокируется — файлы уже меняются.
        if transaction.phase in UNINTERRUPTIBLE:
            raise UpdateError(
                "идёт публикация — откат недоступен", kind="BUSY")
        was_committed = transaction.phase == PHASE_COMMITTED
        backup_path = self._backup_dir
        self._set_phase(transaction, PHASE_ROLLING_BACK)
        try:
            self._restore_backup(backup_path)
            if not was_committed:
                # Незавершённая транзакция: снять паузу с демона.
                self._coordinator.abort_update(transaction.transaction_id)
            # Вернуть предыдущую версию ядра (файлы уже восстановлены).
            if transaction.previous_version:
                self._active_version = transaction.previous_version
            self._set_phase(transaction, PHASE_ROLLED_BACK)
        except Exception as exc:  # noqa: BLE001
            transaction.phase = PHASE_FAILED
            transaction.error = str(exc)
        transaction.finished_at = time.time()
        # Аудит c2dbaa8, U05: итог отката сохраняется на диск.
        self._save_transaction(transaction)
        return transaction.to_dict()

    def _restore_backup(self, backup_path: Path) -> None:
        # Аудит c2dbaa8, U01: до изменения активного каталога проверяем
        # существование и целостность копии. При отсутствии копии B
        # остаётся на месте, откат объявляется невозможным — каталог
        # установки не опустевает.
        if not backup_path.exists():
            raise UpdateError(
                "резервная копия отсутствует — откат невозможен, "
                "действующая установка сохранена",
                kind="DATA_INCOMPATIBLE")
        if self._backup_checksum_path.exists():
            expected = self._backup_checksum_path.read_text(
                encoding="utf-8").strip()
            actual = compute_checksum(backup_path)
            if expected and actual != expected:
                raise UpdateError(
                    "резервная копия повреждена — откат невозможен, "
                    "действующая установка сохранена",
                    kind="VERIFY_FAILED")
        # Восстановление в отдельный каталог и атомарная замена: при сбое
        # копия не трогает активную установку.
        restore_dir = self._data_dir / "restore"
        if restore_dir.exists():
            shutil.rmtree(restore_dir)
        shutil.copytree(backup_path, restore_dir)
        old_dir = self._data_dir / "install.old"
        if old_dir.exists():
            shutil.rmtree(old_dir)
        if self._install_dir.exists():
            self._install_dir.rename(old_dir)
        restore_dir.rename(self._install_dir)
        if old_dir.exists():
            shutil.rmtree(old_dir)

    def _fail(self, transaction: Transaction, error: UpdateError,
              backup_path: Path | None) -> dict[str, Any]:
        """Зафиксировать сбой; при затрагнутом ядре — откатить."""
        transaction.error = str(error)
        if needs_rollback(transaction.phase):
            self._set_phase(transaction, PHASE_ROLLING_BACK)
            try:
                if backup_path is not None:
                    self._restore_backup(backup_path)
                # Аудит c2dbaa8, U06: факт успешной паузы учитывается
                # отдельно от копии. При отказе до переключения пауза
                # снимается НЕЗАВИСИМО от наличия резервной копии — иначе
                # демон остаётся на паузе, а следующая подготовка
                # столкнётся с активной транзакцией.
                self._coordinator.abort_update(transaction.transaction_id)
                self._set_phase(transaction, PHASE_ROLLED_BACK)
            except Exception as exc:  # noqa: BLE001
                transaction.phase = PHASE_FAILED
                transaction.error = f"{error}; откат не удался: {exc}"
        else:
            transaction.phase = PHASE_FAILED
        transaction.finished_at = time.time()
        # Аудит c2dbaa8, U05: итог сбоя/отката сохраняется на диск.
        self._save_transaction(transaction)
        return transaction.to_dict()
