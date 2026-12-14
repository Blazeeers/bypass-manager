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
import os
import shutil
import sys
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
    TERMINAL_PHASES,
    UNINTERRUPTIBLE,
    assert_transition,
    can_transition,
    needs_rollback,
)
from .policy import UpdatePolicy, load_policy, save_policy
from .releases import Release, ReleaseSource, compute_checksum

#: Имена подкаталогов в каталоге данных обновлятора.
INSTALL_DIRNAME = "install"
STAGING_DIRNAME = "staging"
BACKUP_DIRNAME = "backup"

#: Фазы публикации, прерванные аварией: установка может быть пуста.
_INTERRUPTIBLE_PUBLISH = (PHASE_BACKED_UP, PHASE_SWITCHING, PHASE_VERIFYING)

#: Срок гарантии идемпотентности operation_id (аудит 2f60ff8, U09):
#: результат команды хранится в журнале операций независимо от последней
#: попытки — запоздалый точный повтор в пределах срока возвращает сохранённый
#: результат, а не исполняет установку заново.
IDEMPOTENCY_WINDOW_SECONDS = 24 * 3600.0


def _dir_has_files(path: Path) -> bool:
    """Есть ли в каталоге (рекурсивно) хотя бы один файл (аудит c2dbaa8, U02)."""
    return any(child.is_file() for child in path.rglob("*"))


def _dir_has_data(path: Path) -> bool:
    """Есть ли хотя бы один файл ненулевой длины (аудит d5d0ed4, U02).

    Выпуск из файлов нулевой длины не содержит ядра — равенство двух пустых
    наборов контрольных сумм ничего не доказывает, а прежний маркер теряется.
    """
    return any(child.is_file() and child.stat().st_size > 0
               for child in path.rglob("*"))


class _CatalogLock:
    """Владелец каталога обновлятора на уровне ОС (аудит d5d0ed4, U03).

    ``threading.Lock`` сериализует потоки одного процесса, но два процесса
    обновлятора на одном каталоге пишут несовместимые результаты. Блокировка
    файла захватывается ДО чтения журнала и на всё время изменения файлов;
    ОС снимает её при выходе процесса, поэтому «осиротевшая» блокировка не
    зависает.
    """

    def __init__(self, path: Path) -> None:
        self._path = path
        self._fh: Any = None

    def acquire(self) -> None:
        self._path.parent.mkdir(parents=True, exist_ok=True)
        self._fh = self._path.open("a+")
        if sys.platform == "win32":
            import msvcrt
            msvcrt.locking(self._fh.fileno(), msvcrt.LK_LOCK, 1)
        else:
            import fcntl
            fcntl.flock(self._fh.fileno(), fcntl.LOCK_EX)
        self._fh.seek(0)
        self._fh.truncate()
        self._fh.write(f"{os.getpid()}\n")
        self._fh.flush()

    def try_acquire(self) -> bool:
        """Неблокирующее владение каталогом (аудит 80dec1f, U03/C08).

        ``False`` — каталог занят активной операцией; вызывающий не меняет
        данные чужой операции (восстановление пропускается).
        """
        self._path.parent.mkdir(parents=True, exist_ok=True)
        self._fh = self._path.open("a+")
        try:
            if sys.platform == "win32":
                import msvcrt
                msvcrt.locking(self._fh.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(self._fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self._fh.close()
            self._fh = None
            return False
        self._fh.seek(0)
        self._fh.truncate()
        self._fh.write(f"{os.getpid()}\n")
        self._fh.flush()
        return True

    def release(self) -> None:
        if self._fh is None:
            return
        try:
            if sys.platform == "win32":
                import msvcrt
                self._fh.seek(0)
                msvcrt.locking(self._fh.fileno(), msvcrt.LK_UNLCK, 1)
        except OSError:
            pass
        finally:
            self._fh.close()
            self._fh = None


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
    #: Согласие на прерывание — часть отпечатка команды (аудит d5d0ed4,
    #: U09): тот же operation_id с иным allow_interrupt — конфликт, а не
    #: повтор (раньше согласие упускалось и повтор возвращал старый успех).
    allow_interrupt: bool = False
    #: Отказ возобновления соединения после коммита (аудит 2f60ff8, U07):
    #: файлы обновлены, соединение не восстановлено — диагностический
    #: результат хранится в транзакции (виден в статусе), а не теряется
    #: внутри ответа координатора.
    resume_error: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return {"transaction_id": self.transaction_id,
                "operation_id": self.operation_id,
                "release_id": self.release_id, "phase": self.phase,
                "error": self.error, "started_at": self.started_at,
                "finished_at": self.finished_at,
                "previous_version": self.previous_version,
                "version": self.version,
                "running_version": self.running_version,
                "allow_interrupt": self.allow_interrupt,
                "resume_error": self.resume_error}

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
                   running_version=str(data.get("running_version", "")),
                   allow_interrupt=bool(data.get("allow_interrupt", False)),
                   resume_error=data.get("resume_error"))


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
        # Аудит d5d0ed4, U05: подтверждённая установка хранится ОТДЕЛЬНО от
        # текущей попытки — провал попытки не затирает ни подтверждённую
        # запись (цель ручного отката), ни подтверждённую копию. Резерв
        # текущей попытки (backup.attempt) отделяется от подтверждённой
        # копии (backup); копия попытки повышается в подтверждённую при
        # коммите.
        self._committed_path = self._data_dir / "committed.json"
        self._attempt_backup_dir = self._data_dir / "backup.attempt"
        self._attempt_checksum_path = \
            self._data_dir / "backup.attempt.sha256"
        # Аудит 2f60ff8, U09: журнал операций — результат с отпечатком
        # параметров по operation_id независимо от последней попытки
        # (срок гарантии идемпотентности).
        self._operations_path = self._data_dir / "operations.json"
        # Аудит c2dbaa8, U03: единый владелец операций установки и отката на
        # каталог — install и rollback не могут исполняться одновременно.
        self._op_lock = threading.Lock()
        # Аудит d5d0ed4, U03: владелец каталога на уровне ОС — до чтения
        # журнала и на всё время изменения файлов (два процесса).
        self._catalog_lock = _CatalogLock(self._data_dir / "updater.lock")
        # Аудит c2dbaa8, U05: история установки и возможность отката
        # переживают перезапуск — транзакция восстанавливается с диска.
        self._transaction: Transaction | None = self._load_transaction()
        # Аудит d5d0ed4, U05: последняя ПОДТВЕРЖДЁННАЯ установка отдельно от
        # последней попытки — провал новой попытки (кандидат не найден) не
        # лишает команду отката доступа к предыдущей рабочей версии.
        self._last_committed: Transaction | None = None
        self._reconcile_on_start()

    def _reconcile_on_start(self) -> None:
        """Сверить журнал, установку и копию до приёма команд (U01/U05).

        Аргумент ``--active-version`` может противоречить журналу: версия на
        диске — зафиксированная транзакция, она и важнее. Авария, прервавшая
        публикацию или откат (install пуст или скопирован не полностью),
        завершается восстановлением последней рабочей версии и записью
        терминальной фазы — следующая установка принимается. Журнал может
        противоречить данным: ``committed`` при пустом install — это прерванный
        откат, он тоже восстанавливается.
        """
        # Аудит d5d0ed4, U05: подтверждённая запись грузется из committed.json
        # — она переживает провал текущей попытки (transaction.json).
        self._last_committed = self._load_committed()
        # Аудит 80dec1f, N12: миграция со старого формата (нет committed.json)
        # — подтверждённая транзакция из transaction.json переносится в новый
        # формат, иначе откат после обновления терял цель («нет транзакции
        # для отката»). Исходные данные сохраняются; запись атомарна и
        # идемпотентна (только при отсутствующем committed.json), миграция
        # переживает прерывание и повторный запуск.
        if self._last_committed is None and self._transaction is not None \
                and self._transaction.phase == PHASE_COMMITTED:
            self._last_committed = self._transaction
            self._save_committed(self._transaction)
        # Версия на диске (подтверждённая запись) важнее аргумента
        # ``--active-version``: иначе после перезапуска с исходным аргументом
        # статус противоречит данным на диске (на диске B, в статусе A).
        if self._last_committed is not None and self._last_committed.version:
            self._active_version = self._last_committed.version
        # Аудит 80dec1f, U01: для завершённого отката (rolled_back) активная
        # версия — цель отката (previous_version), а не устаревший аргумент;
        # иначе второй запуск после восстановления отката давал статус,
        # расходящийся с данными на диске.
        if self._transaction is not None and \
                self._transaction.phase == PHASE_ROLLED_BACK and \
                self._transaction.previous_version:
            self._active_version = self._transaction.previous_version
        if self._transaction is None:
            return
        phase = self._transaction.phase
        if phase == PHASE_COMMITTED:
            if self._install_dir.exists() and _dir_has_files(self._install_dir):
                # Аудит 2f60ff8, U05: журнал committed, а запись устарела —
                # авария между записью журнала и переключением записи.
                # Завершаем фиксацию под владением каталога ДО разрешения
                # версии: иначе откат берёт устаревшую цель.
                self._complete_commit_record_locked(self._transaction)
                self._last_committed = self._load_committed()
                if self._transaction.version:
                    self._active_version = self._transaction.version
                if self._last_committed is None:
                    self._last_committed = self._transaction
            else:
                # Аудит d5d0ed4, U01: журнал говорит «committed», но install
                # пуст — откат прерван до записи журнала. Завершаем откат.
                self._recover_interrupted_locked()
        elif phase in _INTERRUPTIBLE_PUBLISH or phase == PHASE_ROLLING_BACK:
            self._recover_interrupted_locked()

    def _generation_manifest_path(self) -> Path:
        """Манифест поколения копии (sidecar вне каталога — сумма каталога
        считается ДО манифеста и не должна его включать)."""
        return self._data_dir / "backup.generation.json"

    def _read_generation_manifest(self) -> dict[str, Any] | None:
        """Манифест поколения; битый/отсутствующий — None (пропуск сверки)."""
        try:
            data = json.loads(self._generation_manifest_path().read_text(
                encoding="utf-8"))
        except (OSError, ValueError):
            return None
        return data if isinstance(data, dict) else None

    def _complete_commit_record_locked(self,
                                       transaction: Transaction | None) -> None:
        """Завершение фиксации под владением каталога (занят — пропуск)."""
        if not self._catalog_lock.try_acquire():
            return
        try:
            self._complete_commit_record(transaction)
        finally:
            self._catalog_lock.release()

    def _complete_commit_record(self, transaction: Transaction | None) -> None:
        """Завершить прерванную фиксацию поколения (аудит 2f60ff8, U05).

        Журнал ``committed``, а запись (committed.json) устарела — авария
        между записью журнала и переключением записи. Перенос поколения мог
        уже состояться: promotion идемпотентен (манифест в каталоге
        идентифицирует поколение). Переключение записи — последний шаг;
        после завершения цель отката и копия согласованы. Легаси-каталог
        (без манифеста) не переключается — сверка поколений для него
        отсутствует (миграция N12 обрабатывает случай отсутствующей записи).
        """
        if transaction is None or transaction.phase != PHASE_COMMITTED or \
                not transaction.version:
            return
        if not (self._install_dir.exists()
                and _dir_has_files(self._install_dir)):
            return  # install пуст — это прерванный откат, не фиксация
        record = self._load_committed()
        if record is not None and \
                record.transaction_id == transaction.transaction_id and \
                record.version == transaction.version:
            return  # запись актуальна
        if self._attempt_backup_dir.exists():
            self._promote_attempt_backup(transaction)
        manifest = self._read_generation_manifest()
        if manifest is None or \
                manifest.get("generation_id") != transaction.transaction_id:
            return  # легаси-каталог или чужое поколение — запись не трогаем
        self._save_committed(transaction)

    def _recover_interrupted_locked(self) -> None:
        """Восстановление под владением каталога (аудит 80dec1f, U03/C08).

        Восстановление МЕНЯЕТ данные, поэтому выполняется под блокировкой
        каталога. Каталога занят (активная операция другого экземпляра) —
        восстановление пропускается: ни один файл идущей операции не
        изменяется (устаревший экземпляр не трогает чужую установку).
        """
        if not self._catalog_lock.try_acquire():
            return
        try:
            self._recover_interrupted()
        finally:
            self._catalog_lock.release()

    def _recover_interrupted(self) -> None:
        """Завершить прерванное аварийей действие и записать терминальную фазу.

        Аудит d5d0ed4, U01/U05: гибель процесса между переименованиями
        оставляет install пустым или скопированным не полностью, а журнал —
        в промежуточной фазе (или в ``committed`` прерванного отката).
        Восстанавливаем последнюю рабочую версию (копию), если она целая, и
        пишем терминальную фазу — следующая установка принимается. Если копия
        не целая — явный статус ``failed``, без объявления готовности и без
        удаления копий.
        """
        tx = self._transaction
        if tx is None:
            return
        # Аудит d5d0ed4, U01/U05: прерванная публикация
        # (switching/verifying/backed_up) восстанавливается из резерва
        # ПОПЫТКИ (установка до попытки); прерванный откат (rolling_back /
        # committed при пустом install) — из подтверждённой копии.
        is_rollback = tx.phase not in (PHASE_SWITCHING, PHASE_VERIFYING,
                                       PHASE_BACKED_UP)
        if is_rollback:
            backup_dir = self._backup_dir
            checksum_path = self._backup_checksum_path
        else:
            backup_dir = self._attempt_backup_dir
            checksum_path = self._attempt_checksum_path
        backup_ok = backup_dir.exists() and checksum_path.exists()
        if backup_ok:
            try:
                expected = checksum_path.read_text(encoding="utf-8").strip()
                backup_ok = bool(expected) and \
                    compute_checksum(backup_dir) == expected
            except OSError:
                backup_ok = False
        if backup_ok:
            try:
                self._restore_backup(backup_dir, checksum_path)
                if tx.previous_version:
                    self._active_version = tx.previous_version
                tx.phase = PHASE_ROLLED_BACK
                tx.error = None
                tx.finished_at = time.time()
                self._save_transaction(tx)
                # Аудит 80dec1f, U01: после прерванного отката подтверждённая
                # запись (откатываемая версия) устарела — очищаем, иначе при
                # следующем запуске статус берётся из неё и расходится с
                # данными на диске. При прерванной публикации подтверждённая
                # запись — предыдущая версия, она сохраняется.
                if is_rollback and self._committed_path.exists():
                    try:
                        self._committed_path.unlink()
                    except OSError:
                        pass
                return
            except (UpdateError, OSError):
                pass
        # Копии нет или она не целая — готовность не объявляем, копии храним.
        tx.phase = PHASE_FAILED
        tx.error = "восстановление после аварии: нет целой копии"
        tx.finished_at = time.time()
        self._save_transaction(tx)

    def _reload_state(self) -> None:
        """Перечитать журнал и подтверждённую установку с диска (U03).

        Вызывается под блокировкой каталога перед изменением. Подтверждённая
        транзакция с диска становится целью отката — иначе два объекта на
        одном каталоге используют устаревшую транзакцию и пишут несовместимый
        итог. Незавершённую транзакцию в памяти НЕ затираем: она относится к
        текущей операции этого объекта (например, застывшая публикация).
        """
        disk = self._load_transaction()
        # Аудит 2f60ff8, U05: завершить прерванную фиксацию поколения под
        # владением каталога (журнал committed, запись устарела) — до
        # разрешения версии, чтобы цель отката и копия были согласованы.
        self._complete_commit_record(disk)
        # Аудит d5d0ed4, U05: подтверждённая запись грузется из
        # committed.json — она переживает провал текущей попытки
        # (transaction.json) и чужой откат (после отката запись пуста).
        self._last_committed = self._load_committed()
        # Аудит 2f60ff8, U03: актуальная версия вычисляется из единственного
        # подтверждённого состояния для ВСЕХ конечных фаз журнала — живой
        # объект не должен оставлять устаревшую память между командами
        # (устаревшее условие установки принималось): committed — версия
        # транзакции, rolled_back — фактический итог отката
        # (previous_version), failed — последняя успешная версия
        # (committed.json): провал попытки установленную версию не меняет.
        if self._last_committed is not None and self._last_committed.version:
            self._active_version = self._last_committed.version
        if disk is not None and disk.phase == PHASE_COMMITTED and \
                disk.version:
            # Аудит d5d0ed4, U03: авторитетная активная версия — та, что на
            # диске (закоммиченная транзакция), а не та, с которой объект
            # создан; иначе второй владелец со старой версией A принимает
            # запрос после установки B.
            self._active_version = disk.version
        elif disk is not None and disk.phase == PHASE_ROLLED_BACK and \
                disk.previous_version:
            # Аудит 2f60ff8, U03: после чужого отката активна откатанная
            # версия (итог отката), а не устаревшая память объекта.
            self._active_version = disk.previous_version
        in_progress = self._transaction is not None and \
            self._transaction.phase not in TERMINAL_PHASES
        if not in_progress:
            self._transaction = disk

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

    def _load_committed(self) -> Transaction | None:
        """Подтверждённая запись (committed.json); битая — как отсутствующая.

        Аудит d5d0ed4, U05: подтверждённая установка хранится отдельно от
        текущей попытки (transaction.json) — провал попытки не затирает цель
        ручного отката.
        """
        if not self._committed_path.exists():
            return None
        try:
            data = json.loads(self._committed_path.read_text(
                encoding="utf-8"))
            if not isinstance(data, dict):
                return None
            return Transaction.from_dict(data)
        except (OSError, ValueError, KeyError, TypeError):
            return None

    def _save_committed(self, transaction: Transaction) -> None:
        """Сохранить подтверждённую запись (атомарно)."""
        self._data_dir.mkdir(parents=True, exist_ok=True)
        tmp = self._committed_path.with_suffix(".tmp")
        tmp.write_text(json.dumps(transaction.to_dict(), ensure_ascii=False,
                                  indent=2), encoding="utf-8")
        tmp.replace(self._committed_path)

    # -- журнал операций (идемпотентность, аудит 2f60ff8, U09) ---------------

    def _load_operations(self) -> dict[str, Any]:
        """Журнал операций; битый файл — как пустой."""
        try:
            data = json.loads(self._operations_path.read_text(
                encoding="utf-8"))
        except (OSError, ValueError):
            return {}
        return data if isinstance(data, dict) else {}

    def _store_operation(self, operation_id: str, fingerprint: tuple,
                         result: dict[str, Any]) -> None:
        """Сохранить результат команды по operation_id (атомарно).

        Записи вне срока гарантии удаляются — журнал ограничен.
        """
        now = time.time()
        operations = {
            key: value for key, value in self._load_operations().items()
            if isinstance(value, dict)
            and isinstance(value.get("stored_at"), (int, float))
            and now - value["stored_at"] <= IDEMPOTENCY_WINDOW_SECONDS
        }
        operations[str(operation_id)] = {
            "fingerprint": list(fingerprint),
            "result": result,
            "stored_at": now,
        }
        try:
            self._data_dir.mkdir(parents=True, exist_ok=True)
            tmp = self._operations_path.with_suffix(".tmp")
            tmp.write_text(json.dumps(operations, ensure_ascii=False,
                                      indent=2), encoding="utf-8")
            tmp.replace(self._operations_path)
        except OSError:
            pass  # журнал — best-effort: гарантия идемпотентности не
            # критична для корректности установки, повтор просто исполнится

    def _replay_operation(self, operation_id: str,
                          fingerprint: tuple) -> dict[str, Any] | None:
        """Повтор в пределах гарантии: сохранённый результат или None.

        Тот же operation_id с ДРУГИМ отпечатком — явный конфликт; срок
        гарантии истёк (или записи нет) — None, вызывающий исполняет
        команду заново.
        """
        entry = self._load_operations().get(str(operation_id))
        if not isinstance(entry, dict):
            return None
        stored_at = entry.get("stored_at")
        if not isinstance(stored_at, (int, float)) or \
                time.time() - stored_at > IDEMPOTENCY_WINDOW_SECONDS:
            return None
        if tuple(entry.get("fingerprint") or ()) != fingerprint:
            raise UpdateError(
                "operation_id уже использован для другого запроса",
                kind="OPERATION_CONFLICT")
        result = entry.get("result")
        return result if isinstance(result, dict) else None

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
        # Аудит d5d0ed4, U04: подтверждение смены требует ЗАКОММИЧЕННОЙ
        # транзакции. После неудачной установки (без смены) совпадение версий
        # работающего ядра и диска не означает, что ядро переключилось.
        committed = (self._transaction is not None
                     and self._transaction.phase == PHASE_COMMITTED)
        confirmed = bool(running) and committed and running == self._active_version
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
        # Аудит d5d0ed4, U03: плюс владелец на уровне ОС и перечитывание
        # журнала с диска после захвата — состояние берётся актуальное.
        with self._op_lock:
            self._catalog_lock.acquire()
            try:
                self._reload_state()
                return self._install_locked(operation_id, release_id,
                                            expected_active_version,
                                            allow_interrupt)
            finally:
                self._catalog_lock.release()

    def _install_locked(self, operation_id: str, release_id: str,
                        expected_active_version: str,
                        allow_interrupt: bool) -> dict[str, Any]:
        # Аудит c2dbaa8, U09: повтор по operation_id — повторная установка
        # с тем же operation_id возвращает прежний результат и НЕ исполняет
        # транзакцию заново (иначе координатор получал второй prepare/abort,
        # а итог противоречил действующей версии и маркеру на диске).
        # Аудит d5d0ed4, U09: сверяется отпечаток команды — тот же
        # operation_id с ДРУГИМ выпуском/версией это конфликт, а не повтор.
        fingerprint = (release_id, expected_active_version, allow_interrupt)
        if self._transaction is not None and \
                self._transaction.operation_id == operation_id and \
                self._transaction.phase in (PHASE_COMMITTED,
                                            PHASE_ROLLED_BACK,
                                            PHASE_FAILED):
            # Аудит d5d0ed4, U09: отпечаток команды — выпуск, ожидаемая
            # версия И согласие на прерывание; расхождение любого —
            # конфликт, а не повтор прежнего успеха.
            if self._transaction.release_id != release_id or \
                    self._transaction.previous_version != expected_active_version or \
                    self._transaction.allow_interrupt != allow_interrupt:
                raise UpdateError(
                    "operation_id уже использован для другого запроса "
                    f"({self._transaction.release_id} @ "
                    f"{self._transaction.previous_version})",
                    kind="OPERATION_CONFLICT")
            result = self._transaction.to_dict()
            self._store_operation(operation_id, fingerprint, result)
            return result
        # Аудит 2f60ff8, U09: транзакция могла быть перезаписана
        # промежуточным отказом ДРУГОЙ команды — журнал операций хранит
        # результат с отпечатком по operation_id независимо от последней
        # попытки; в пределах срока гарантии точный повтор возвращает
        # сохранённый результат, а не исполняет установку заново.
        replay = self._replay_operation(operation_id, fingerprint)
        if replay is not None:
            return replay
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
                                  previous_version=self._active_version,
                                  allow_interrupt=allow_interrupt)
        self._transaction = transaction
        backup_path: Path | None = None
        try:
            release = self._checking(transaction)
            self._staging(transaction, release)
            self._draining(transaction, allow_interrupt)
            backup_path = self._backup_current()
            self._set_phase(transaction, PHASE_BACKED_UP)
            self._switching(transaction, release)
            self._verifying(transaction, release)
            self._commit(transaction)
        except UpdateError as exc:
            result = self._fail(transaction, exc, backup_path)
            self._store_operation(operation_id, fingerprint, result)
            return result
        except Exception as exc:  # noqa: BLE001 — сбой транзакции → откат
            result = self._fail(transaction, UpdateError(str(exc)),
                                backup_path)
            self._store_operation(operation_id, fingerprint, result)
            return result
        result = transaction.to_dict()
        self._store_operation(operation_id, fingerprint, result)
        return result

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
        # Аудит d5d0ed4, U02: выпуск из файлов нулевой длины тоже не ядро.
        if not _dir_has_files(release.staged_path) \
                or not _dir_has_data(release.staged_path):
            raise UpdateError(
                f"выпуск {release.release_id} пуст — установка отклонена",
                kind="DATA_INCOMPATIBLE")

    def _draining(self, transaction: Transaction,
                  allow_interrupt: bool) -> None:
        self._set_phase(transaction, PHASE_DRAINING)
        # Аудит d5d0ed4, U07: согласие на прерывание соединения передаётся
        # демону — prepare уважает allow_interrupt.
        self._coordinator.prepare_update(transaction.transaction_id,
                                         allow_interrupt)

    def _backup_current(self) -> Path:
        # Аудит d5d0ed4, U05: резерв ТЕКУЩЕЙ попытки хранится отдельно
        # (backup.attempt) — подтверждённая копия (backup) не перезаписывается
        # проваленной попыткой и остаётся целью ручного отката.
        backup_path = self._attempt_backup_dir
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
        self._attempt_checksum_path.write_text(
            compute_checksum(backup_path), encoding="utf-8")
        return backup_path

    def _promote_attempt_backup(self, transaction: Transaction) -> None:
        """Повысить резерв попытки в подтверждённый (backup/).

        Аудит d5d0ed4, U05: версия до данной установки становится целью
        ручного отката следующего поколения — подтверждённая копия
        обновляется только при коммите. Аудит 2f60ff8, U05: манифест
        поколения (идентификатор транзакции + версия сохранённой копии)
        фиксирует идентичность копии — запись и каталог сверяются при
        откате и завершении прерванной фиксации.
        """
        if not self._attempt_backup_dir.exists():
            return
        # Аудит 2f60ff8, U05 (свежая ревизия): манифест пишется ДО переноса —
        # иначе окно «новые файлы + СТАРЫЙ манифест + старая запись» давало
        # откат новых файлов под меткой старой версии (завершение пропускало
        # переключение записи при несовпадении манифеста, а сверка отката
        # проходила: старый манифест == старая запись). Авария после
        # манифеста, но до переноса, безопасна: попытка на месте, файлы
        # старые — завершение повторит promotion. Манифест — best-effort:
        # без него сверка поколений пропускается (сумма обязательна).
        try:
            tmp = self._generation_manifest_path().with_suffix(".tmp")
            tmp.write_text(json.dumps(
                {"generation_id": transaction.transaction_id,
                 "version": transaction.previous_version},
                ensure_ascii=False), encoding="utf-8")
            tmp.replace(self._generation_manifest_path())
        except OSError:
            pass
        if self._backup_dir.exists():
            shutil.rmtree(self._backup_dir)
        shutil.move(str(self._attempt_backup_dir), str(self._backup_dir))
        if self._attempt_checksum_path.exists():
            self._backup_checksum_path.write_text(
                self._attempt_checksum_path.read_text(encoding="utf-8"),
                encoding="utf-8")

    def _switching(self, transaction: Transaction, release: Release) -> None:
        self._set_phase(transaction, PHASE_SWITCHING)
        # Аудит d5d0ed4, U05: намерение публикации — на диск ДО необратимого
        # удаления install. Авария между удалением и копированием должен
        # распознавать следующий запуск (_reconcile_on_start).
        self._save_transaction(transaction)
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
        commit_result = self._coordinator.commit_update(
            transaction.transaction_id)
        # Аудит 2f60ff8, U07: коммита может сопровождаться отказ
        # возобновления соединения — диагностический результат координатора
        # сохраняется в транзакции (виден в статусе), а не теряется внутри
        # ответа commit_update.
        if isinstance(commit_result, dict) and commit_result.get("error"):
            transaction.resume_error = str(commit_result["error"])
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
        # Аудит d5d0ed4, U05: резерв попытки повышается в подтверждённый
        # (версия до данной установки — цель ручного отката), подтверждённая
        # запись — в committed.json (переживает провал следующей попытки).
        # Аудит 2f60ff8, U05: манифест поколения пишется вместе с переносом.
        self._promote_attempt_backup(transaction)
        self._save_committed(transaction)
        self._last_committed = transaction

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
        # итог только при раздельных владельцах. Аудит d5d0ed4, U03: плюс
        # владелец на уровне ОС и перечитывание журнала — устаревший запрос
        # отвергается без изменения чужого результата.
        with self._op_lock:
            self._catalog_lock.acquire()
            try:
                self._reload_state()
                return self._rollback_locked(operation_id, transaction_id)
            finally:
                self._catalog_lock.release()

    def _rollback_target(self) -> Transaction | None:
        """Транзакция, на которую нацелен откат (аудит d5d0ed4, U05).

        Незавершённая транзакция — она (снятие паузы + восстановление). Иначе
        — последняя ПОДТВЕРЖДЁННАЯ установка: провал новой попытки не должен
        лишать отката доступа к предыдущей рабочей версии.
        """
        if self._transaction is not None and \
                self._transaction.phase not in TERMINAL_PHASES:
            return self._transaction
        return self._last_committed

    def _rollback_locked(self, operation_id: str,
                         transaction_id: str | None) -> dict[str, Any]:
        transaction = self._rollback_target()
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
        # Аудит d5d0ed4, U09 + 80dec1f, U09: ответ отката несёт собственный
        # operation_id, но id транзакции установки НЕ затирается — иначе
        # запоздавший точный повтор команды установки не распознавался бы как
        # идемпотентный и ставил бы версию поверх отката.
        was_committed = transaction.phase == PHASE_COMMITTED
        # Аудит 5540294: checking/staging — ядро не затрагнуто, и автомат
        # фаз не пускает из них в rolling_back: откат завершается явным
        # отказом (отмена пользователем), без изменения пути и без abort —
        # демон на этой стадии не ставился на паузу. Раньше _set_phase
        # бросал PhaseError вне try, и поток IPC сервера умирал без ответа.
        if not can_transition(transaction.phase, PHASE_ROLLING_BACK):
            transaction.phase = PHASE_FAILED
            transaction.error = "откат до затронтия ядра — транзакция отменена"
            transaction.finished_at = time.time()
            self._save_transaction(transaction)
            self._transaction = transaction
            result = transaction.to_dict()
            result["operation_id"] = operation_id
            return result
        # Аудит 2f60ff8, U05: сверка поколения — backup/ обязан нести то
        # поколение, на которое указывает запись (идентичность манифеста);
        # расхождение — отказ, а не восстановление чужой версии. Легаси-
        # каталог (без манифеста) — сверка пропускается.
        record = self._load_committed()
        manifest = self._read_generation_manifest()
        if manifest is not None and record is not None and \
                manifest.get("generation_id") != record.transaction_id:
            raise UpdateError(
                "резервная копия не соответствует поколению цели отката — "
                "откат невозможен", kind="DATA_INCOMPATIBLE")
        backup_path = self._backup_dir
        self._set_phase(transaction, PHASE_ROLLING_BACK)
        # Аудит 80dec1f, U01/U05: намерение отката сохраняется на диск ДО
        # изменения пути — гибель между переименованиями оставляет журнал в
        # ``rolling_back``, и восстановление завершает откат, а не принимает
        # полновосстановленный install за подтверждённую версию.
        self._save_transaction(transaction)
        # Аудит d5d0ed4, U05: ручной откат восстанавливает ПОДТВЕРЖДЁННУЮ
        # копию (backup) — цель предыдущей успешной установки.
        # Аудит 5540294 (принцип U06 из _fail): сбой восстановления НЕ
        # пропускает снятие паузы — abort вызывается независимо от итога
        # копии, иначе демон оставался на паузе навсегда (guard персистентен,
        # следующие установки получали UPDATE_IN_PROGRESS).
        restore_error: str | None = None
        try:
            self._restore_backup(backup_path, self._backup_checksum_path)
        except Exception as exc:  # noqa: BLE001
            restore_error = str(exc)
        if not was_committed:
            # Незавершённая транзакция: снять паузу с демона.
            try:
                self._coordinator.abort_update(transaction.transaction_id)
            except Exception as exc:  # noqa: BLE001
                if restore_error is None:
                    restore_error = str(exc)
        if restore_error is None:
            # Вернуть предыдущую версию ядра (файлы уже восстановлены).
            if transaction.previous_version:
                self._active_version = transaction.previous_version
            self._set_phase(transaction, PHASE_ROLLED_BACK)
        else:
            transaction.phase = PHASE_FAILED
            transaction.error = restore_error
        transaction.finished_at = time.time()
        # Аудит c2dbaa8, U05: итог отката сохраняется на диск.
        self._save_transaction(transaction)
        # Аудит d5d0ed4, U05: после отката подтверждённая запись больше не
        # цель отката (устаревший владелец после чужого отката не подтвердит
        # возврат той же установки); текущей становится откатанная транзакция.
        # Аудит 2f60ff8, U05: запись удаляется ТОЛЬКО при успешном откате —
        # при сбое восстановления подтверждённая цель сохраняется (повтор
        # после починки копии обязан работать, а не «нет транзакции»).
        if transaction.phase == PHASE_ROLLED_BACK:
            if self._committed_path.exists():
                try:
                    self._committed_path.unlink()
                except OSError:
                    pass
            self._last_committed = None
        self._transaction = transaction
        result = transaction.to_dict()
        # Аудит 80dec1f, U09: ответ несёт id отката, а транзакция установки
        # сохраняет свой id (идемпотентность повтора команды установки).
        result["operation_id"] = operation_id
        return result

    def _restore_backup(self, backup_path: Path,
                        checksum_path: Path) -> None:
        # Аудит c2dbaa8, U01: до изменения активного каталога проверяем
        # существование и целостность копии. При отсутствии копии B
        # остаётся на месте, откат объявляется невозможным — каталог
        # установки не опустевает. Аудит d5d0ed4, U05: путь копии и путь
        # её суммы параметризуемы (резерв попытки vs подтверждённая копия).
        if not backup_path.exists():
            raise UpdateError(
                "резервная копия отсутствует — откат невозможен, "
                "действующая установка сохранена",
                kind="DATA_INCOMPATIBLE")
        # Аудит d5d0ed4, U01: контрольная сумма ОБЯЗАТЕЛЬНА. Неполная копия
        # без суммы (или с пустой) не восстанавливается — иначе в install
        # попал бы обрезанный набор файлов.
        if not checksum_path.exists():
            raise UpdateError(
                "нет контрольной суммы резервной копии — откат невозможен, "
                "действующая установка сохранена",
                kind="DATA_INCOMPATIBLE")
        expected = checksum_path.read_text(encoding="utf-8").strip()
        if not expected:
            raise UpdateError(
                "контрольная сумма резервной копии пуста — откат невозможен, "
                "действующая установка сохранена",
                kind="DATA_INCOMPATIBLE")
        actual = compute_checksum(backup_path)
        if actual != expected:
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
        had_install = self._install_dir.exists()
        if had_install:
            self._install_dir.rename(old_dir)
        # Аудит d5d0ed4, U01: публикация восстановленной копии — вторая
        # операция. При её сбое рабочий каталог немедленно возвращается,
        # путь запуска не остаётся без файлов.
        try:
            restore_dir.rename(self._install_dir)
        except OSError:
            if had_install and old_dir.exists():
                old_dir.rename(self._install_dir)
            raise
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
                    # Аудит d5d0ed4, U05: провал попытки откатывает её
                    # резерв (backup.attempt) — подтверждённая копия не
                    # тронута.
                    self._restore_backup(backup_path,
                                         self._attempt_checksum_path)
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
