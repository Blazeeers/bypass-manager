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

import shutil
import time
import uuid
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .coordinator import DaemonCoordinator
from .phases import (
    PHASE_CHECKING,
    PHASE_COMMITTED,
    PHASE_DRAINING,
    PHASE_FAILED,
    PHASE_ROLLED_BACK,
    PHASE_ROLLING_BACK,
    PHASE_STAGING,
    PHASE_SWITCHING,
    PHASE_VERIFYING,
    needs_rollback,
)
from .policy import UpdatePolicy, load_policy, save_policy
from .releases import Release, ReleaseSource, compute_checksum

#: Имена подкаталогов в каталоге данных обновлятора.
INSTALL_DIRNAME = "install"
STAGING_DIRNAME = "staging"
BACKUP_DIRNAME = "backup"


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

    def to_dict(self) -> dict[str, Any]:
        return {"transaction_id": self.transaction_id,
                "operation_id": self.operation_id,
                "release_id": self.release_id, "phase": self.phase,
                "error": self.error, "started_at": self.started_at,
                "finished_at": self.finished_at,
                "previous_version": self.previous_version}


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
        self._transaction: Transaction | None = None

    # -- чтение --------------------------------------------------------------

    def status(self) -> dict[str, Any]:
        """Текущий статус обновлятора и транзакции."""
        return {"active_version": self._active_version,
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
        return release

    def _staging(self, transaction: Transaction, release: Release) -> None:
        transaction.phase = PHASE_STAGING
        self._source.stage(release, self._staging_dir)
        if release.staged_path is None or not release.staged_path.exists():
            raise UpdateError("стенджиция не дала файлов")

    def _draining(self, transaction: Transaction) -> None:
        transaction.phase = PHASE_DRAINING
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
        return backup_path

    def _switching(self, transaction: Transaction, release: Release) -> None:
        transaction.phase = PHASE_SWITCHING
        assert release.staged_path is not None
        if self._install_dir.exists():
            shutil.rmtree(self._install_dir)
        shutil.copytree(release.staged_path, self._install_dir)

    def _verifying(self, transaction: Transaction, release: Release) -> None:
        transaction.phase = PHASE_VERIFYING
        actual = compute_checksum(self._install_dir)
        if actual != release.checksum:
            raise UpdateError("контрольная сумма установки не совпала",
                              kind="VERIFY_FAILED")

    def _commit(self, transaction: Transaction) -> None:
        self._coordinator.commit_update(transaction.transaction_id)
        transaction.phase = PHASE_COMMITTED
        transaction.finished_at = time.time()
        # Действующая версия меняется после успешной фиксации.
        release = self._source.find(transaction.release_id)
        if release is not None:
            self._active_version = release.version

    # -- откат ---------------------------------------------------------------

    def rollback(self, operation_id: str,
                 transaction_id: str | None = None) -> dict[str, Any]:
        """Вернуть предыдущую версию ядра (явная команда пользователя).

        Работает для незавершённой транзакции (снимает паузу демона через
        ``abort_update``) и для уже закоммиченной (возврат к предыдущей
        версии из резервной копии — «новая версия не запускается»).
        Повторный откат уже откатанной/проваленной транзакции отклоняется.
        """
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
        was_committed = transaction.phase == PHASE_COMMITTED
        backup_path = self._backup_dir
        transaction.phase = PHASE_ROLLING_BACK
        try:
            self._restore_backup(backup_path)
            if not was_committed:
                # Незавершённая транзакция: снять паузу с демона.
                self._coordinator.abort_update(transaction.transaction_id)
            # Вернуть предыдущую версию ядра (файлы уже восстановлены).
            if transaction.previous_version:
                self._active_version = transaction.previous_version
            transaction.phase = PHASE_ROLLED_BACK
        except Exception as exc:  # noqa: BLE001
            transaction.phase = PHASE_FAILED
            transaction.error = str(exc)
        transaction.finished_at = time.time()
        return transaction.to_dict()

    def _restore_backup(self, backup_path: Path) -> None:
        if self._install_dir.exists():
            shutil.rmtree(self._install_dir)
        if backup_path.exists():
            shutil.copytree(backup_path, self._install_dir)
        else:
            self._install_dir.mkdir(parents=True, exist_ok=True)

    def _fail(self, transaction: Transaction, error: UpdateError,
              backup_path: Path | None) -> dict[str, Any]:
        """Зафиксировать сбой; при затрагнутом ядре — откатить."""
        transaction.error = str(error)
        if needs_rollback(transaction.phase) and backup_path is not None:
            transaction.phase = PHASE_ROLLING_BACK
            try:
                self._restore_backup(backup_path)
                self._coordinator.abort_update(transaction.transaction_id)
                transaction.phase = PHASE_ROLLED_BACK
            except Exception as exc:  # noqa: BLE001
                transaction.phase = PHASE_FAILED
                transaction.error = f"{error}; откат не удался: {exc}"
        else:
            transaction.phase = PHASE_FAILED
        transaction.finished_at = time.time()
        return transaction.to_dict()
