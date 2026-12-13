"""Координация транзакции обновления на стороне демона (план §5).

Демон НЕ подменяет файлы — это делает отдельный процесс-обновлятор. Демон
координирует жизненный цикл транзакции:
 ``prepare_update`` → (обновлятор: staging/draining/backed_up/switching/
verifying) → ``commit_update`` либо ``abort_update`` (откат).

Правила:
- одновременно активна одна транзакция: вторая получает ``UPDATE_IN_PROGRESS``;
- ``prepare`` ставит соединение на паузу и снимает состояние для отката;
- ``commit`` фиксирует результат (обновлятор уже заменил файлы), перечитывает
  состояние с диска;
- ``abort`` откатывает намерение и снимок, снимает паузу.

Состояния транзакции — ``TX_STATES``; терминальные — ``committed``/``aborted``.
"""

from __future__ import annotations

import threading
from typing import Any

from .errors import IpcError

#: Состояния транзакции обновления.
TX_PREPARED = "prepared"
TX_COMMITTING = "committing"
TX_COMMITTED = "committed"
TX_ROLLING_BACK = "rolling_back"
TX_ABORTED = "aborted"

#: Терминальные состояния транзакции.
TX_TERMINAL = (TX_COMMITTED, TX_ABORTED)

#: Состояния, при которых транзакция считается активной (блокирует новую).
TX_ACTIVE = (TX_PREPARED, TX_COMMITTING, TX_ROLLING_BACK)


class UpdateGuard:
    """Одна активная транзакция обновления на профиль демона."""

    def __init__(self, core: Any) -> None:
        self._core = core
        self._lock = threading.Lock()
        self._tx: dict[str, dict[str, Any]] = {}

    # -- фазы транзакции -----------------------------------------------------

    def prepare(self, transaction_id: str) -> dict[str, Any]:
        """Начать транзакцию: пауза соединения + снимок для отката."""
        with self._lock:
            active = [t for t in self._tx.values() if t["state"] in TX_ACTIVE]
            if active:
                raise IpcError(
                    "UPDATE_IN_PROGRESS",
                    "Обновление уже идёт — дождитесь завершения.",
                    data={"transaction_id": active[0]["transaction_id"]},
                    retryable=True)
            intent = self._core.state.connection_intent()
            self._core.state.set_desired("off")
            self._core.backend.stop()
            self._tx[transaction_id] = {
                "transaction_id": transaction_id,
                "state": TX_PREPARED,
                "rollback_intent": intent,
            }
            return {"transaction_id": transaction_id, "state": TX_PREPARED,
                    "paused": True}

    def commit(self, transaction_id: str) -> dict[str, Any]:
        """Зафиксировать обновление: перечитать состояние с диска."""
        with self._lock:
            tx = self._require(transaction_id)
            tx["state"] = TX_COMMITTING
            # Обновлятор уже заменил файлы; демон перечитывает состояние.
            self._core.state.reload()
            tx["state"] = TX_COMMITTED
            return {"transaction_id": transaction_id, "state": TX_COMMITTED}

    def abort(self, transaction_id: str) -> dict[str, Any]:
        """Откатить транзакцию: восстановить намерение, снять паузу."""
        with self._lock:
            tx = self._require(transaction_id)
            tx["state"] = TX_ROLLING_BACK
            intent = tx.get("rollback_intent")
            if isinstance(intent, dict):
                self._core.state.set_desired(intent.get("desired", "off"))
            tx["state"] = TX_ABORTED
            return {"transaction_id": transaction_id, "state": TX_ABORTED}

    def status(self) -> dict[str, Any]:
        """Текущая активная транзакция (или ``None``)."""
        with self._lock:
            active = [t for t in self._tx.values() if t["state"] in TX_ACTIVE]
            if not active:
                return {"transaction": None}
            tx = active[0]
            return {"transaction": {"transaction_id": tx["transaction_id"],
                                    "state": tx["state"]}}

    # -- вспомогательное -----------------------------------------------------

    def _require(self, transaction_id: str) -> dict[str, Any]:
        tx = self._tx.get(transaction_id)
        if tx is None:
            raise IpcError("INVALID_REQUEST",
                           f"нет транзакции: {transaction_id}")
        if tx["state"] in TX_TERMINAL:
            raise IpcError("UPDATE_IN_PROGRESS",
                           "Транзакция уже завершена.",
                           data={"transaction_id": transaction_id,
                                 "state": tx["state"]},
                           retryable=False)
        return tx
