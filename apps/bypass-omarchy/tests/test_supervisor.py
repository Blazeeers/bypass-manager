"""Супервизор: реальные секции в state, rev, события, выключенные флаги."""

from __future__ import annotations

from types import SimpleNamespace

from omavpn_core import state as state_mod
from omavpn_core.events import EventBus
from omavpn_core.supervisor import Supervisor
from omavpn_core.traffic import TrafficSampler


def _sections(vpn_state: str, health: str = "ok") -> dict:
    return {
        "vpn": {"installed": True, "state": vpn_state, "mode": "tun", "tun_iface": "omavpn0"},
        "zapret": {"installed": True, "active": True, "strategy": "11"},
        "tgwsproxy": {"installed": True, "running": True},
        "health": {
            "checked": 100,
            "stale": False,
            "level": health,
            "verdict": health,
            "items": [],
        },
        "route_audit": {"at": 90, "count": 3, "fixed": 0, "probes": []},
        "routes": {"overrides": [], "entries": [], "direct_count": 0},
        "refilter": {"enabled": True, "loaded": True, "updated": 80},
        "updates": {"checked": 70, "components": {}, "outdated": []},
        "direct": {"file": "", "count": 24},
        "degraded": [],
    }


def test_tick_writes_state_bumps_rev_and_emits(sandbox):
    calls: list[bool] = []

    def collector(settings, health=False):
        calls.append(health)
        return _sections("on" if len(calls) == 1 else "off")

    events: list[dict] = []
    bus = EventBus(state_throttle=0.0)
    bus.subscribe(lambda event: events.append(event), types={"state"})
    supervisor = Supervisor(
        bus=bus,
        refresh=0.1,
        status_interval=0.1,
        status_enabled=True,
        health_enabled=False,
        traffic_enabled=False,
        activity_interval=99999,
        collector=collector,
    )

    assert supervisor.tick(now=100.0) is True
    first = state_mod.load_state()
    assert first["vpn"]["state"] == "on"
    assert first["vpnOn"] is True
    assert first["icon"]["level"] == "ok"
    assert "netmap" in first
    assert first["rev"] >= 1
    assert calls == [False]                      # health не звали

    assert supervisor.tick(now=101.0) is True
    second = state_mod.load_state()
    assert second["vpn"]["state"] == "off"
    assert second["rev"] > first["rev"]
    assert calls == [False, False]
    assert len(events) >= 2
    assert events[-1]["type"] == "state"
    assert events[-1]["state"]["vpn"]["state"] == "off"

    # Повторный тик без изменений не двигает rev и не шлёт state.
    before = len(events)
    assert supervisor.tick(now=102.0) is False
    assert state_mod.load_state()["rev"] == second["rev"]
    assert len(events) == before


def test_disabled_flags_do_not_call_collector(sandbox):
    def collector(settings, health=False):
        raise AssertionError("collect_state не должен вызываться")

    supervisor = Supervisor(
        refresh=0.1,
        status_enabled=False,
        health_enabled=False,
        traffic_enabled=False,
        collector=collector,
    )

    assert supervisor.tick(now=100.0) is True   # пустой снапшот всё равно пишется
    snapshot = state_mod.load_state()
    assert "netmap" not in snapshot
    assert snapshot["vpn"]["state"] == "off"
    assert snapshot["rev"] >= 1


def test_missing_tun_emits_zero_raw_totals_without_erasing_daily_usage(sandbox):
    events = []
    bus = EventBus()
    bus.subscribe(events.append, types={"traffic"})
    supervisor = Supervisor(bus=bus, status_enabled=False, health_enabled=False,
                            traffic_enabled=False)
    readings = iter([(1000, 100), (3500, 600), None])
    sampler = TrafficSampler(reader=lambda _: next(readings), day_of=lambda _: "2026-12-06")
    supervisor._sampler = sampler
    waits = iter([False, False, False, True])
    supervisor._stop = SimpleNamespace(wait=lambda _: next(waits))
    supervisor._traffic_loop()
    assert [(event["rx_total"], event["tx_total"]) for event in events] == [
        (1000, 100), (3500, 600), (0, 0),
    ]
    snapshot = sampler.snapshot()
    assert (snapshot["day_rx"], snapshot["day_tx"]) == (2500, 500)
