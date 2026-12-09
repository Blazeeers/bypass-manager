"""События: подписка/отписка, доставка в очередь, дроссель ``state``."""

from __future__ import annotations

import queue

import pytest

from omavpn_core.events import EventBus, state_event


def snapshot(rev: int, *, level: str = "ok", ok: bool = True) -> dict:
    return {
        "schema": 2,
        "rev": rev,
        "ok": ok,
        "icon": {"level": level},
    }


def test_state_throttle_by_rev_and_signature():
    now = [0.0]
    bus = EventBus(clock=lambda: now[0])
    events: queue.Queue = queue.Queue()
    bus.subscribe(events_queue=events)

    assert bus.emit(state_event(snapshot(1))) == 1
    # Тот же rev через 100 мс — дубликат по подписи.
    now[0] = 0.1
    assert bus.emit(state_event(snapshot(1))) == 0
    # Новый rev, но прошло меньше 250 мс — дроссель.
    now[0] = 0.2
    assert bus.emit(state_event(snapshot(2))) == 0
    # Прошло 250 мс — новый rev проходит.
    now[0] = 0.4
    assert bus.emit(state_event(snapshot(2))) == 1

    delivered = [events.get_nowait() for _ in range(events.qsize())]
    assert [event["rev"] for event in delivered] == [1, 2]
    assert all(event["type"] == "state" for event in delivered)


def test_state_signature_changes_without_rev():
    """Один rev, сменился уровень иконки — событие не теряется."""
    now = [0.0]
    bus = EventBus(clock=lambda: now[0])
    received: list[dict] = []
    bus.subscribe(received.append)

    assert bus.emit(state_event(snapshot(5, level="ok"))) == 1
    now[0] = 0.5
    assert bus.emit(state_event(snapshot(5, level="down"))) == 1
    assert [event["state"]["icon"]["level"] for event in received] == ["ok", "down"]


def test_subscribe_and_unsubscribe():
    bus = EventBus()
    received: list[dict] = []
    subscriber = bus.subscribe(received.append)

    assert bus.subscriber_count() == 1
    bus.emit({"type": "traffic", "rx": 1, "tx": 2})
    bus.emit({"type": "notice", "text": "привет"})
    assert [event["type"] for event in received] == ["traffic", "notice"]

    assert bus.unsubscribe(subscriber) is True
    assert bus.unsubscribe(subscriber) is False
    assert bus.subscriber_count() == 0
    bus.emit({"type": "traffic", "rx": 3, "tx": 4})
    assert len(received) == 2


def test_types_filter_and_queue_overflow():
    bus = EventBus(queue_maxsize=1)
    events: queue.Queue = queue.Queue(maxsize=1)
    bus.subscribe(events_queue=events, types={"traffic"})

    assert bus.emit({"type": "health", "level": "ok"}) == 0
    assert bus.emit({"type": "traffic", "rx": 1}) == 1
    assert bus.emit({"type": "traffic", "rx": 2}) == 1  # доставлен, но очередь полна
    assert bus.dropped == 1
    assert events.get_nowait()["rx"] == 1


def test_unknown_event_type_rejected():
    bus = EventBus()
    with pytest.raises(ValueError):
        bus.emit({"type": "teleport"})
