"""Диагностика списком: правила, severity, fix_action и отсутствие секретов."""

from __future__ import annotations

import json

from omavpn_core import diagnose, state as state_mod

NOW = 1_800_000_000.0
SECRET = "vless://uuid-secret@example.com:443?security=reality#node"


def _settings(**overrides) -> dict:
    settings = {
        "desired_mode": "on",
        "routing_mode": "normal",
        "discord_via": "zapret",
        "youtube_via_vpn": True,
        "health_checks": [],
    }
    settings.update(overrides)
    return settings


def _state(
    *,
    health_level: str = "ok",
    checked: float | None = NOW,
    stale: bool = False,
    vpn_state: str = "on",
    caps_ok: bool = True,
    installed: bool = True,
    zapret_active: bool = True,
    zapret_strategy: str = "",
    refilter: dict | None = None,
    desired: str = "on",
) -> dict:
    snapshot = state_mod.initial_state()
    snapshot["intent"]["desired"] = desired
    snapshot["health"] = {
        "checked": NOW if checked is None else checked,
        "stale": stale,
        "level": health_level,
        "verdict": health_level,
        "items": [
            {"id": "vpn", "state": "ok" if health_level == "ok" else health_level},
            {"id": "youtube", "state": "bad" if health_level == "down" else "ok"},
        ],
    }
    snapshot["vpn"].update(
        {
            "state": vpn_state,
            "installed": installed,
            "caps_ok": caps_ok,
            "needs_privileges": False,
            "node_index": 1,
            "node_name": "de",
        }
    )
    snapshot["zapret"].update({"installed": True, "active": zapret_active,
                               "strategy": zapret_strategy})
    snapshot["refilter"] = refilter or {"enabled": False, "loaded": True, "updated": 0}
    return snapshot


def _ids(answer: dict) -> list[str]:
    return [item["id"] for item in answer["items"]]


def test_vpn_off_is_error_with_vpn_on_action():
    answer = diagnose._decide(_state(vpn_state="off"), _settings(), now=NOW)

    assert answer["level"] == "down"
    item = next(item for item in answer["items"] if item["id"] == "vpn_off")
    assert item["severity"] == "error"
    assert item["fix_action"] == "vpn.on"
    assert item["fix_label"] == "Включить VPN"
    assert "desired: on" in item["facts"]


def test_desired_off_does_not_complain_about_vpn():
    answer = diagnose._decide(
        _state(vpn_state="off", caps_ok=False, desired="off"),
        _settings(desired_mode="off"),
        now=NOW,
    )

    assert "vpn_off" not in _ids(answer)
    assert "caps_missing" not in _ids(answer)


def test_missing_caps_is_error_without_fix_button():
    answer = diagnose._decide(_state(caps_ok=False), _settings(), now=NOW)

    item = next(item for item in answer["items"] if item["id"] == "caps_missing")
    assert item["severity"] == "error"
    assert item["fix_action"] is None
    assert item["fix_label"] == ""
    assert answer["level"] == "down"


def test_stale_health_is_info_and_does_not_degrade():
    answer = diagnose._decide(
        _state(checked=NOW - 3600, stale=False),
        _settings(),
        now=NOW,
    )

    assert answer["items"] == [
        {
            "id": "health_stale",
            "severity": "info",
            "title": "Данные проверок устарели",
            "detail": "Отчёт health старше двух периодов или его нет — дождитесь "
                      "следующей проверки.",
            "fix_action": None,
            "fix_label": "",
            "facts": ["health: stale", f"checked: {int(NOW - 3600)}"],
        }
    ]
    assert answer["level"] == "ok"


def test_fresh_health_down_offers_heal():
    answer = diagnose._decide(_state(health_level="down"), _settings(), now=NOW)

    item = next(item for item in answer["items"] if item["id"] == "health_down")
    assert item["severity"] == "error"
    assert item["fix_action"] == "vpn.restart"
    assert "item: youtube" in item["facts"]
    assert answer["level"] == "down"


def test_zapret_inactive_is_warning_in_bypass_mode_only():
    normal = diagnose._decide(_state(zapret_active=False), _settings(), now=NOW)
    item = next(item for item in normal["items"] if item["id"] == "zapret_inactive")
    assert item["severity"] == "warn"
    assert item["fix_action"] == "zapret.start"
    assert normal["level"] == "degraded"

    all_vpn = diagnose._decide(
        _state(zapret_active=False),
        _settings(routing_mode="all"),
        now=NOW,
    )
    assert all_vpn["items"] == []
    assert all_vpn["level"] == "ok"


def test_no_strategy_offers_rescan_not_start():
    """«Нет стратегии» — не авария службы: предлагаем переподбор, не пуск."""
    answer = diagnose._decide(
        _state(zapret_active=False, zapret_strategy="no-strategy"),
        _settings(),
        now=NOW,
    )
    item = next(item for item in answer["items"] if item["id"] == "zapret_inactive")
    assert item["fix_action"] == "zapret.rescan"
    assert item["fix_label"] == "Подобрать стратегию заново"
    assert "подбор заново" in item["detail"]
    assert "strategy: no-strategy" in item["facts"]


def test_everything_ok_gives_empty_list():
    answer = diagnose._decide(_state(), _settings(), now=NOW)

    assert answer == {"items": [], "level": "ok"}


def test_important_check_failure_degrades_but_is_not_core_error():
    settings = _settings(
        health_checks=[{"id": "site", "name": "Сайт", "important": True}]
    )
    results = [{"id": "site", "state": "bad", "detail": "HTTP 500", "ms": 12}]

    answer = diagnose._decide(_state(), settings, results, now=NOW)

    item = next(item for item in answer["items"] if item["id"] == "check_site")
    assert item["severity"] == "warn"
    assert item["title"] == "Проверка «Сайт» не проходит"
    assert item["detail"] == "HTTP 500"
    assert answer["level"] == "degraded"


def test_unimportant_check_failure_is_info():
    settings = _settings(health_checks=[{"id": "site", "name": "Сайт"}])
    results = [{"id": "site", "state": "bad", "detail": "HTTP 500", "ms": 12}]

    answer = diagnose._decide(_state(), settings, results, now=NOW)

    item = next(item for item in answer["items"] if item["id"] == "check_site")
    assert item["severity"] == "info"
    assert answer["level"] == "ok"


def test_refilter_not_loaded_is_info():
    answer = diagnose._decide(
        _state(refilter={"enabled": True, "loaded": False}),
        _settings(),
        now=NOW,
    )

    item = next(item for item in answer["items"] if item["id"] == "refilter_missing")
    assert item["severity"] == "info"
    assert item["fix_action"] == "refilter.update"
    assert answer["level"] == "ok"


def test_secrets_are_not_copied_into_answer():
    snapshot = _state(health_level="down", zapret_active=False)
    snapshot["vpn"]["last_error"] = SECRET
    snapshot["health"]["items"][0]["detail"] = SECRET
    snapshot["vpn"]["node_name"] = SECRET

    answer = diagnose._decide(snapshot, _settings(), now=NOW)
    blob = json.dumps(answer, ensure_ascii=False)

    assert "vless://" not in blob
    assert "uuid-secret" not in blob
    assert "reality" not in blob
