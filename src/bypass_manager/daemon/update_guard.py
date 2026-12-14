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

import json
import threading
from pathlib import Path
from typing import Any

from .errors import IpcError

#: Имя файла персистентного состояния транзакции в каталоге данных профиля.
GUARD_FILENAME = "update_guard.json"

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
        # Аудит d5d0ed4, N05: сведения о подготовке сохраняются на диск до
        # системных действий и восстанавливаются при старте — пауза и
        # исходное намерение переживают перезапуск демона (иначе _tx пустел,
        # а намерение оставалось «off» без возможности восстановления).
        self._tx_path = Path(getattr(core, "data_dir", ".")) / GUARD_FILENAME
        self._tx: dict[str, dict[str, Any]] = self._load_tx()
        # Аудит 2f60ff8, N05: согласование незавершённого состояния на
        # старте — активная запись переживала перезапуск демона как
        # «вечная» пауза и блокировала следующую установку
        # UPDATE_IN_PROGRESS. Завершаем её идемпотентно как abort: пауза
        # снята, намерение восстановлено (приоритет panic сохраняется —
        # _restore_intent его уважает).
        self._reconcile_active_on_start()

    def _load_tx(self) -> dict[str, dict[str, Any]]:
        """Прочитать сохранённые транзакции; битый файл — как отсутствующий."""
        try:
            data = json.loads(self._tx_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return {}
        if not isinstance(data, dict):
            return {}
        return {str(k): v for k, v in data.items() if isinstance(v, dict)}

    def _save_tx(self) -> bool:
        """Атомарно сохранить транзакции на диск; True — запись успешна.

        Аудит 2f60ff8, N05: prepare обязан знать об ошибке записи —
        при отказе подготовка прекращается до системных изменений.
        """
        try:
            self._tx_path.parent.mkdir(parents=True, exist_ok=True)
            tmp = self._tx_path.with_suffix(".tmp")
            tmp.write_text(json.dumps(self._tx, ensure_ascii=False),
                           encoding="utf-8")
            tmp.replace(self._tx_path)
            return True
        except OSError:
            return False  # в памяти транзакция есть; вызывающий решает

    def _reconcile_active_on_start(self) -> None:
        """Идемпотентно завершить активные транзакции после перезапуска.

        Аудит 2f60ff8, N05: перезапуск прерывает координацию — терминальная
        запись (committed/aborted) не трогается, активная (prepared/
        committing/rolling_back) — остаток прерванной установки: снимаем
        паузу и восстанавливаем намерение (abort-семантика). Повторный
        запуск ничего не находит — завершение идемпотентно.
        """
        active = [tx for tx in self._tx.values()
                  if tx.get("state") in TX_ACTIVE]
        if not active:
            return
        for tx in active:
            try:
                self._restore_intent(tx)
            except Exception as exc:  # noqa: BLE001 — старт не роняем
                # сбой сверки зафиксирован в транзакции (виден в состоянии);
                # пауза снята независимо — установка не блокируется вечно.
                tx["restore_error"] = str(exc)
            tx["state"] = TX_ABORTED
        self._save_tx()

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
                # Аудит 2f60ff8, N05: запись намерения с общим идентификатором
                # СОХРАНЯЕТСЯ ДО выключения — при ошибке записи подготовка
                # прекращается (системные изменения не начаты): пауза и
                # намерение не расходятся, перезапуск не находит записи без
                # снимка для восстановления.
                intent = self._core.state.connection_intent()
                self._tx[transaction_id] = {
                    "transaction_id": transaction_id,
                    "state": TX_PREPARED,
                    "rollback_intent": intent,
                    # Аудит c2dbaa8, U07: была ли аварийная остановка во
                    # время обновления — commit/abort её уважают (намерение
                    # не поднимают обратно).
                    "panic_during_update": False,
                }
                if not self._save_tx():
                    del self._tx[transaction_id]
                    raise IpcError(
                        "INTERNAL_ERROR",
                        "Не удалось сохранить состояние обновления — "
                        "подготовка прекращена.",
                        retryable=True)
                # Аудит d5d0ed4, U07: результат каждого действия проверяется.
                # Отказ исполнителя остановить соединение — пауза не выполнена,
                # транзакция не создаётся, намерение не меняется.
                if not self._core.backend.stop():
                    del self._tx[transaction_id]
                    self._save_tx()
                    raise IpcError(
                        "FEATURE_UNAVAILABLE",
                        "Не удалось поставить соединение на паузу.",
                        retryable=True)
                # Аудит d5d0ed4, U07: проверяется ФАКТ после stop — ответ
                # true при продолжающейся работе означает, что пауза не
                # выполнена (пауза не заявляется).
                if self._core.backend.actual() == "running":
                    del self._tx[transaction_id]
                    self._save_tx()
                    raise IpcError(
                        "FEATURE_UNAVAILABLE",
                        "Соединение не остановлено — пауза не выполнена.",
                        retryable=True)
                self._core.state.set_desired("off")
            return {"transaction_id": transaction_id, "state": TX_PREPARED,
                    "paused": True}

    def note_panic(self) -> None:
        """Отметить аварийную остановку во время активной транзакции.

        Аудит c2dbaa8, U07: последующая аварийная остановка уважается —
        commit/abort не поднимают намерение соединения обратно, пока
        пользователь аварийно остановился. Аудит 80dec1f, N10: отметка
        персистится на диск — после перезапуска демона ``_restore_intent``
        не поднимет намерение поверх аварийной остановки (иначе соединение
        включалось бы обратно после рестарта при commit/abort).
        """
        with self._lock:
            for tx in self._tx.values():
                if tx["state"] in TX_ACTIVE:
                    tx["panic_during_update"] = True
            self._save_tx()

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
                # Аудит d5d0ed4, U07: проверяется ответ возобновления —
                # false/исключение означают, что подключение не восстановлено
                # (видимый частичный отказ, а не чистый commit).
                # Аудит 2f60ff8, U07: true — не факт восстановления:
                # проверяется фактическое состояние (start мог вернуть true,
                # не переведя исполнителя в running).
                started = self._core.backend.start()
                if not started or self._core.backend.actual() != "running":
                    tx["resume_failed"] = True
            except Exception:  # noqa: BLE001 — отказ исполнителя зафиксирован
                tx["resume_failed"] = True

    def commit(self, transaction_id: str) -> dict[str, Any]:
        """Зафиксировать обновление: перечитать состояние с диска."""
        with self._lock:
            tx = self._require(transaction_id)
            tx["state"] = TX_COMMITTING
            rev_before = self._core.state.config_rev
            # Обновлятор уже заменил файлы; демон перечитывает состояние.
            self._core.state.reload()
            # Аудит c2dbaa8, U07: после commit намерение пользователя
            # восстанавливается и пауза снимается — иначе соединение
            # оставалось off/stopped после успешного обновления.
            self._restore_intent(tx)
            tx["state"] = TX_COMMITTED
            # Аудит d5d0ed4, N05: после изменения публичной ревизии —
            # событие; клиент на канала событий не считает старую
            # config_rev актуальной (иначе — пересинхронизация).
            if self._core.state.config_rev != rev_before:
                self._core.bus.publish(
                    "update.committed", transaction_id=transaction_id,
                    config_rev=self._core.state.config_rev)
            # Аудит 2f60ff8, U07: результат возобновления сохранён в событии —
            # клиент видит отказ без опроса (даже без изменения ревизии).
            if tx.get("resume_failed"):
                self._core.bus.publish(
                    "update.resume_failed",
                    transaction_id=transaction_id)
            self._save_tx()
            result: dict[str, Any] = {
                "transaction_id": transaction_id, "state": TX_COMMITTED}
            # Аудит d5d0ed4, U07: возобновление не удалось — видимый
            # частичный отказ (файлы обновлены, соединение не поднято).
            if tx.get("resume_failed"):
                result["error"] = ("Соединение не возобновлено после "
                                   "обновления — требуется проверка")
            return result

    def abort(self, transaction_id: str) -> dict[str, Any]:
        """Откатить транзакцию: восстановить намерение, снять паузу."""
        with self._lock:
            tx = self._require(transaction_id)
            rev_before = self._core.state.config_rev
            tx["state"] = TX_ROLLING_BACK
            # Аудит c2dbaa8, U07: намерение восстановлено и пауза снята;
            # последующая аварийная остановка уважается.
            self._restore_intent(tx)
            tx["state"] = TX_ABORTED
            # Аудит 2f60ff8, N05: откат, изменивший ревизию, виден
            # подписчикам событий — раньше ревизия менялась 2→4, а
            # последовательность событий оставалась 0: клиент не мог
            # обнаружить изменение без опроса.
            if self._core.state.config_rev != rev_before:
                self._core.bus.publish(
                    "update.aborted", transaction_id=transaction_id,
                    config_rev=self._core.state.config_rev)
            self._save_tx()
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
