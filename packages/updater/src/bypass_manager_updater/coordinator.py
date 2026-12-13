"""Координация обновления с демоном: prepare/commit/abort (план §5).

Порт ``DaemonCoordinator`` абстрагирует связи обновлятора с демоном. Обновлятор
вызывает ``core.prepare_update`` (демон ставит соединение на паузу и снимает
состояние), затем ``core.commit_update`` (фиксация) либо ``core.abort_update``
(откат). Реализация ``IpcDaemonCoordinator`` ходит в демон через клиентский
пакет; ``NullCoordinator`` — заглушка для тестов и симуляции без демона.

Ошибки координатора не глотаются: сбой ``prepare``/``commit`` — основание для
отката или явного итога ``failed`` (см. ``updater.Updater``).
"""

from __future__ import annotations

from typing import Any, Protocol, runtime_checkable


@runtime_checkable
class DaemonCoordinator(Protocol):
    """Управление транзакцией обновления на стороне демона."""

    def prepare_update(self, transaction_id: str,
                       allow_interrupt: bool = True) -> dict[str, Any]:
        ...

    def commit_update(self, transaction_id: str) -> dict[str, Any]:
        ...

    def abort_update(self, transaction_id: str) -> dict[str, Any]:
        ...


class NullCoordinator:
    """Заглушка координатора: успешные ответы без демона (тесты)."""

    def __init__(self) -> None:
        self.calls: list[tuple[str, str]] = []

    def prepare_update(self, transaction_id: str,
                       allow_interrupt: bool = True) -> dict[str, Any]:
        self.calls.append(("prepare", transaction_id))
        return {"transaction_id": transaction_id, "state": "prepared",
                "paused": True}

    def commit_update(self, transaction_id: str) -> dict[str, Any]:
        self.calls.append(("commit", transaction_id))
        return {"transaction_id": transaction_id, "state": "committed"}

    def abort_update(self, transaction_id: str) -> dict[str, Any]:
        self.calls.append(("abort", transaction_id))
        return {"transaction_id": transaction_id, "state": "aborted"}

    def running_core_version(self) -> str | None:
        """Версия РАБОТАЮЩЕГО ядра (аудит c2dbaa8, U04).

        У заглушки нет демона — версия неизвестна (None): смену версии по
        работающему экземпляру обновлятор честно не подтверждает.
        """
        return None


class IpcDaemonCoordinator:
    """Координатор через IPC: подключается к демону клиентским пакетом.

    Импорт ``bypass_manager_ipc`` ленивый: обновлятор остаётся импортируемым
    без клиентского пакета (например, для тестов с ``NullCoordinator``).
    """

    def __init__(self, data_dir: Any) -> None:
        self._data_dir = data_dir
        self._client: Any = None

    def _ensure_client(self) -> Any:
        if self._client is None:
            # Аудит c2dbaa8, Q01: отдельно установленный обновлятор может
            # не иметь IPC-клиента — диагностируем отсутствие командой
            # установки ДО начала операции, а не голым ModuleNotFoundError.
            try:
                from bypass_manager_ipc import IpcClient
            except ImportError as exc:
                from .updater import UpdateError  # лениво — без цикла импортов
                raise UpdateError(
                    "IPC-клиент не установлен — координация с демоном "
                    "недоступна. Установка: "
                    "pip install \"bypass-manager-updater[ipc]\" "
                    "(или из монорепозитория: pip install ./packages/ipc-client)",
                    kind="IPC_CLIENT_MISSING") from exc
            self._client = IpcClient(self._data_dir,
                                     client_name="bypass-manager-updater")
            self._client.connect()
        return self._client

    def prepare_update(self, transaction_id: str,
                       allow_interrupt: bool = True) -> dict[str, Any]:
        # Аудит d5d0ed4, U07: согласие на прерывание соединения передаётся
        # демону — prepare уважает allow_interrupt.
        return self._ensure_client().call(
            "core.prepare_update",
            {"transaction_id": transaction_id,
             "allow_interrupt": allow_interrupt})

    def commit_update(self, transaction_id: str) -> dict[str, Any]:
        return self._ensure_client().call(
            "core.commit_update", {"transaction_id": transaction_id})

    def abort_update(self, transaction_id: str) -> dict[str, Any]:
        return self._ensure_client().call(
            "core.abort_update", {"transaction_id": transaction_id})

    def running_core_version(self) -> str | None:
        """Версия РАБОТАЮЩЕГО ядра через демон (аудит c2dbaa8, U04).

        Смену версии доказывает не файл на диске, а ответ запущного
        экземпляра (``core.health``: version/instance_id). Ошибки связи не
        глотаются — обновлятор сам решает, как их показывать (status:
        версия неизвестна → смена не подтверждена).
        """
        info = self._ensure_client().call("core.health", {})
        if isinstance(info, dict):
            version = info.get("version")
            return str(version) if version else None
        return None

    def close(self) -> None:
        if self._client is not None:
            self._client.close()
            self._client = None
