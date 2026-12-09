"""Иконка с гистерезисом: 3 down, 2 degraded, улучшение сразу, не чаще 60 с."""

from __future__ import annotations

from omavpn_core import state as state_mod
from omavpn_core.state import derive, icon_level


def _icon(level: str, **extra) -> dict:
    base = {"level": level, "busy": False, "quiet": True, "since": 0}
    base.update(extra)
    return base


def test_three_down_reports_become_down():
    icon = _icon("unknown", since=0)
    for moment in (100, 101, 102):
        icon = icon_level(icon, "down", moment)

    assert icon["level"] == "down"
    assert icon["since"] == 102
    assert icon["down_streak"] == 3


def test_two_degraded_reports_become_degraded():
    icon = _icon("unknown", since=0)
    icon = icon_level(icon, "degraded", 200)
    assert icon["level"] == "unknown"                 # одного мало

    icon = icon_level(icon, "degraded", 201)
    assert icon["level"] == "degraded"
    assert icon["since"] == 201


def test_ok_applies_immediately_after_down():
    icon = _icon("down", since=0, last_change=0, down_streak=3)

    improved = icon_level(icon, "ok", 1000)

    assert improved["level"] == "ok"
    assert improved["since"] == 1000
    assert improved["down_streak"] == 0


def test_icon_changes_no_more_than_once_per_minute():
    icon = _icon("down", since=102, last_change=102, down_streak=3)

    too_soon = icon_level(icon, "ok", 110)            # 8 с — рано
    assert too_soon["level"] == "down"
    assert too_soon["since"] == 102

    allowed = icon_level(too_soon, "ok", 163)         # 61 с — можно
    assert allowed["level"] == "ok"
    assert allowed["since"] == 163

    repeated = icon_level(allowed, "ok", 200)         # тот же уровень
    assert repeated["level"] == "ok"
    assert repeated["since"] == 163                   # since не дёргается


def test_degradation_also_rate_limited_but_keeps_streak():
    icon = _icon("down", since=102, last_change=102, down_streak=3)

    icon = icon_level(icon, "degraded", 103)
    icon = icon_level(icon, "degraded", 104)
    assert icon["level"] == "down"                    # чаще раза в минуту нельзя
    assert icon["degraded_streak"] == 2

    later = icon_level(icon, "degraded", 170)
    assert later["level"] == "degraded"


def test_derive_updates_intent_icon_vpn_and_busy():
    snapshot = state_mod.initial_state()
    snapshot["vpn"]["state"] = "on"
    snapshot["health"]["level"] = "ok"
    snapshot["icon"] = _icon("unknown", since=0)
    snapshot["jobs"] = [
        {"id": "j-1", "type": "best", "status": "running"},
        {"id": "j-2", "type": "probe", "status": "done"},
    ]

    derive(
        snapshot,
        {"desired_mode": "on", "quiet": False, "youtube_via_vpn": True},
        now=500,
    )

    assert snapshot["vpnOn"] is True
    assert snapshot["intent"]["desired"] == "on"
    assert snapshot["intent"]["youtube_via_vpn"] is True
    assert snapshot["icon"]["quiet"] is False
    assert snapshot["icon"]["busy"] is True
    assert snapshot["icon"]["level"] == "ok"
    assert snapshot["ok"] is True


def test_derive_desired_off_means_vpn_should_be_off():
    snapshot = state_mod.initial_state()
    snapshot["vpn"]["state"] = "off"
    snapshot["health"]["level"] = "unknown"

    derive(snapshot, {"desired_mode": "off"}, now=10)

    assert snapshot["vpnOn"] is False
    assert snapshot["ok"] is True
