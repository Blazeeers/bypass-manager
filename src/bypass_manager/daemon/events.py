"""Шина событий профиля: ``seq``, буфер и очереди подписчиков (план §3.3).

Четыре счётчика разделены; здесь живут ``instance_id`` (один запуск сервиса)
и ``seq`` (монотонно внутри запуска). Снимок содержит номер последнего
учтённого события — его отдаёт ``state``/диспетчер, беря ``current_seq()``.

Правила (план §3.3):
- подписка атомарно регистрирует читателя и готовит пропущенные события
  (с ``after_seq``); сначала подтверждение с ``instance_id``/``after_seq``,
  затем накопленное, затем поток;
- у каждого читателя своя ограниченная очередь; медленный подписчик
  помечается переполненным (``RESYNC_REQUIRED``/разрыв) и НЕ задерживает
  применение команды и остальных клиентов (``publish`` никогда не
  блокируется);
- пропуск, переполнение буфера или чужой ``instance_id`` требуют нового
  снимка (``RESYNC_REQUIRED``).
"""

from __future__ import annotations

import threading
from collections import deque
from collections.abc import Iterator
from typing import Any

from . import protocol
from .errors import IpcError


class Subscriber:
    """Очередь одного подписчика с признаком переполнения/закрытия."""

    def __init__(self, after_seq: int,
                 max_queue: int = protocol.MAX_EVENT_QUEUE) -> None:
        self.after_seq = after_seq
        self._queue: deque[dict[str, Any]] = deque()
        self._max = max_queue
        self._cond = threading.Condition()
        self.overflowed = False
        self.closed = False

    def put(self, event: dict[str, Any]) -> None:
        """Неблокирующая постановка: переполнение помечает подписчика."""
        with self._cond:
            if self.closed or self.overflowed:
                return
            if len(self._queue) >= self._max:
                self.overflowed = True
                self._cond.notify_all()
                return
            self._queue.append(event)
            self._cond.notify_all()

    def get(self, timeout: float | None = None) -> dict[str, Any] | None:
        """Следующее событие; ``None`` — переполнение/закрытие/тайм-аут."""
        with self._cond:
            while not self._queue and not self.overflowed and not self.closed:
                # Аудит d5d0ed4, C01: ``wait`` на тайм-ауте возвращает False —
                # выходим и отдаём None, а не перезапугиваем в цикле. Иначе
                # событийный канал вечный блок и не замечает мёртвого peer
                # (см. зонд в dispatcher._stream).
                if not self._cond.wait(timeout):
                    break
            if self.overflowed or self.closed:
                return None
            if self._queue:
                return self._queue.popleft()
            return None  # тайм-аут

    def close(self) -> None:
        with self._cond:
            self.closed = True
            self._cond.notify_all()

    def __iter__(self) -> Iterator[dict[str, Any]]:
        while True:
            event = self.get(timeout=0.5)
            if event is None:
                if self.overflowed or self.closed:
                    return
                continue
            yield event


class EventBus:
    """Счётчик ``seq``, общий буфер событий и подписчики профиля."""

    def __init__(self, instance_id: str,
                 max_buffer: int = protocol.MAX_EVENT_BUFFER) -> None:
        self.instance_id = instance_id
        self._seq = 0
        self._buffer: deque[dict[str, Any]] = deque(maxlen=max_buffer)
        self._subscribers: list[Subscriber] = []
        self._lock = threading.Lock()

    def current_seq(self) -> int:
        with self._lock:
            return self._seq

    def publish(self, topic: str, **payload: Any) -> dict[str, Any]:
        """Занять следующий ``seq``, положить в буфер и очереди подписчиков."""
        with self._lock:
            self._seq += 1
            event: dict[str, Any] = {
                "instance_id": self.instance_id,
                "seq": self._seq,
                "topic": topic,
                **payload,
            }
            self._buffer.append(event)
            for sub in self._subscribers:
                sub.put(event)
            return event

    def subscribe(self, instance_id: str,
                  after_seq: int) -> tuple[Subscriber, list[dict[str, Any]]]:
        """Атомарно зарегистрировать читателя и собрать пропущенные события.

        Чужой ``instance_id`` или разрыв в нумерации (события уже вытеснены
        из буфера) — ``RESYNC_REQUIRED``: клиент обязан перечитать снимок.
        """
        with self._lock:
            if instance_id != self.instance_id:
                raise IpcError(
                    "RESYNC_REQUIRED",
                    "Сессия сервиса изменилась — перечитайте состояние.",
                    data={"current_instance_id": self.instance_id},
                    retryable=True)
            after_seq = int(after_seq)
            if after_seq < 0:
                after_seq = 0
            # Аудит c2dbaa8, C05: курсор из будущего (after_seq больше
            # выданного seq) — клиент из чужого пространства нумерации;
            # согласованного «продолжения» нет, требуется снимок.
            if after_seq > self._seq:
                raise IpcError(
                    "RESYNC_REQUIRED",
                    "Курсор из будущего — перечитайте состояние.",
                    data={"current_seq": self._seq}, retryable=True)
            # Пропуск: самое старое событие в буфере новее after_seq+1 —
            # что-то между уже потеряно, согласованного «продолжения» нет.
            if self._buffer and after_seq < self._buffer[0]["seq"] - 1:
                raise IpcError(
                    "RESYNC_REQUIRED",
                    "Пропущены события — перечитайте состояние.",
                    data={"current_seq": self._seq}, retryable=True)
            missed = [event for event in self._buffer
                      if event["seq"] > after_seq]
            sub = Subscriber(after_seq)
            # Аудит c2dbaa8, C04: история (missed) НЕ кладётся в очередь
            # подписчика — она отправляется отдельно ровно один раз. Раньше
            # пропущенные события попадали и в прямую отправку, и в очередь
            # (двойная доставка), а при большой истории очередь переполнялась
            # до начала передачи. Очередь — только для НОВЫХ событий.
            self._subscribers.append(sub)
            return sub, missed

    def unsubscribe(self, sub: Subscriber) -> None:
        with self._lock:
            if sub in self._subscribers:
                self._subscribers.remove(sub)
        sub.close()

    @property
    def subscriber_count(self) -> int:
        with self._lock:
            return len(self._subscribers)
