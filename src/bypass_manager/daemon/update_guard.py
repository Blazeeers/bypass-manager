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

    def prepare(self, transaction_id: str,
                allow_interrupt: bool = True) -> dict[str, Any]:
        """Начать транзакцию: пауза соединения + снимок для отката."""
        # Аудит d5d0ed4, U08: пауза согласуется с уже принятыми мутациями под
        # mutation_lock — запущенный start не оставит соединение работающим
        # внутри паузы. Порядок блокировок mutation_lock → self._lock
        # совпадает с run_mutate (барьер has_active), взаимной блокировки нет.
        with self._core.mutation_lock:
            with self._lock:
                active = [t for t in self._tx.values()
                          if t["state"] in TX_ACTIVE]
                if active:
                    raise IpcError(
                        "UPDATE_IN_PROGRESS",
                        "Обновление уже идёт — дождитесь завершения.",
                        data={"transaction_id": active[0]["transaction_id"]},
                        retryable=True)
                # Аудит d5d0ed4, N01: предусловия ДО первой записи. Без
                # исполнителя подготовка невозможна — намерение пользователя
                # не меняется, ядро не трогается, явный отказ.
                if self._core.backend is None:
                    raise IpcError(
                        "FEATURE_UNAVAILABLE",
                        "Обновление недоступно: нет исполнителя соединения.",
                        retryable=False)
                # Аудит d5d0ed4, U07: согласие на прерывание. Если
                # allow_interrupt=false и соединение активно, пауза была бы
                # прерыванием — отказываем ДО изменения намерения.
                if not allow_interrupt:
                    intent_now = self._core.state.connection_intent()
                    if intent_now.get("desired") == "on" or \
                            self._core.backend.actual() == "running":
                        raise IpcError(
                            "FEATURE_UNAVAILABLE",
                            "Обновление без прерывания соединения невозможно: "
                            "соединение работает.",
                            retryable=False)
                # Аудит d5d0ed4, U07: результат каждого действия проверяется.
                # Отказ исполнителя остановить соединение — пауза не выполнена,
                # транзакция не создаётся, намерение не меняется.
                if not self._core.backend.stop():
                    raise IpcError(
                        "FEATURE_UNAVAILABLE",
                        "Не удалось поставить соединение на паузу.",
                        retryable=True)
                intent = self._core.state.connection_intent()
                self._core.state.set_desired("off")
            self._tx[transaction_id] = {
                "transaction_id": transaction_id,
                "state": TX_PREPARED,
                "rollback_intent": intent,
                # Аудит c2dbaa8, U07: была ли аварийная остановка во время
                # обновления — commit/abort её уважают (намерение не
                # поднимают обратно).
                "panic_during_update": False,
            }
            return {"transaction_id": transaction_id, "state": TX_PREPARED,
                    "paused": True}

    def note_panic(self) -> None:
        """Отметить аварийную остановку во время активной транзакции.

        Аудит c2dbaa8, U07: последующая аварийная остановка уважается —
        commit/abort не поднимают намерение соединения обратно, пока
        пользователь аварийно остановился.
        """
        with self._lock:
            for tx in self._tx.values():
                if tx["state"] in TX_ACTIVE:
                    tx["panic_during_update"] = True

    def _restore_intent(self, tx: dict[str, Any]) -> None:
        """Восстановить намерение пользователя и согласовать факт (U07).

        Пауза снята: намерение возвращается к выбору пользователя, а факт
        приводится в соответствие (намерение «включено» — соединение
        поднимается). Последующая аварийная остановка уважается — поверх
        неё намерение не поднимаем.
        """
        if tx.get("panic_during_update"):
            return
        intent = tx.get("rollback_intent")
        if not isinstance(intent, dict):
            return
        desired = intent.get("desired", "off")
        self._core.state.set_desired(desired)
        if desired == "on" and self._core.backend.actual() != "running":
            try:
                self._core.backend.start()
            except Exception:  # noqa: BLE001 — отказ исполнителя зафиксирован
                pass

    def commit(self, transaction_id: str) -> dict[str, Any]:
        """Зафиксировать обновление: перечитать состояние с диска."""
        with self._lock:
            tx = self._require(transaction_id)
            tx["state"] = TX_COMMITTING
            # Обновлятор уже заменил файлы; демон перечитывает состояние.
            self._core.state.reload()
            # Аудит c2dbaa8, U07: после commit намерение пользователя
            # восстанавливается и пауза снимается — иначе соединение
            # оставалось off/stopped после успешного обновления.
            self._restore_intent(tx)
            tx["state"] = TX_COMMITTED
            return {"transaction_id": transaction_id, "state": TX_COMMITTED}

    def abort(self, transaction_id: str) -> dict[str, Any]:
        """Откатить транзакцию: восстановить намерение, снять паузу."""
        with self._lock:
            tx = self._require(transaction_id)
            tx["state"] = TX_ROLLING_BACK
            # Аудит c2dbaa8, U07: намерение восстановлено и пауза снята;
            # последующая аварийная остановка уважается.
            self._restore_intent(tx)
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

    def has_active(self) -> bool:
        """Есть ли активная транзакция обновления (аудит c2dbaa8, U08).

        Барьер приёма: во время подготовленного обновления конфликтующие
        команды отклоняются, чтения и panic — исключения.
        """
        with self._lock:
            return any(t["state"] in TX_ACTIVE for t in self._tx.values())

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
