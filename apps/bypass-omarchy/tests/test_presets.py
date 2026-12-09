"""Сценарии (Ф5): меняют только свои ключи, снимок и признак ручной правки."""

from __future__ import annotations

import copy

import pytest

from omavpn_core import config, presets


def _settings() -> dict:
    """Настройки с «чужими» ключами: сценарий не должен их касаться."""
    settings = config.default_settings()
    settings.update(
        {
            "node_index": 2,
            "profile_index": 1,
            "profiles": [{"id": "twitch", "domains": ["twitch.tv"]}],
            "health_checks": [{"id": "site", "url": "https://example.com"}],
            "mtu": 1400,
            "custom_key": {"a": 1},
        }
    )
    return settings


def test_two_scenarios_in_order():
    items = presets.presets()
    assert [item["id"] for item in items] == ["just", "max"]
    assert [item["title"] for item in items] == [
        "Просто работает",
        "Максимум",
    ]


def test_scenarios_touch_only_preset_keys():
    for item in presets.presets():
        assert set(item["values"]) <= set(presets.PRESET_KEYS), item["id"]


def test_apply_changes_only_its_keys_and_stores_snapshot():
    settings = _settings()
    before = copy.deepcopy(settings)

    result = presets.apply(settings, "max")

    assert result["ok"] is True and result["id"] == "max"
    assert set(result["changed"]) <= set(presets.PRESET_KEYS)
    for key, value in before.items():
        if key in presets.PRESET_KEYS or key == "scenario_snapshot":
            continue
        assert settings[key] == value, key
    assert settings["routing_mode"] == "all"
    assert settings["youtube_via_vpn"] is True
    assert settings["strict_route"] is True
    assert settings["scenario_snapshot"] == result["values"]


def test_apply_twice_reports_no_changes():
    settings = _settings()
    presets.apply(settings, "max")
    second = presets.apply(settings, "max")
    assert second["changed"] == []
    assert settings["scenario_snapshot"] == second["values"]


def test_unknown_scenario_raises_and_leaves_settings():
    settings = _settings()
    before = copy.deepcopy(settings)
    with pytest.raises(presets.PresetError):
        presets.apply(settings, "нет-такого")
    assert settings == before


def test_active_without_snapshot_is_empty():
    result = presets.active(config.default_settings())
    assert result == {
        "id": "",
        "active": False,
        "changed": False,
        "changed_keys": [],
        "values": {},
    }


def test_active_reports_scenario_and_manual_changes():
    settings = _settings()
    presets.apply(settings, "max")

    active = presets.active(settings)
    assert active["id"] == "max" and active["active"] is True
    assert active["changed"] is False and active["changed_keys"] == []

    settings["discord_via"] = "zapret"
    changed = presets.active(settings)
    assert changed["id"] == "max"
    assert changed["changed"] is True
    assert changed["changed_keys"] == ["discord_via"]
    # Снимок не переписывается: правка пользователя видна, сценарий не «слетает».
    assert settings["scenario_snapshot"]["discord_via"] == "vpn"


def test_active_ignores_unrelated_changes():
    settings = _settings()
    presets.apply(settings, "just")
    settings["node_index"] = 7
    settings["profiles"].append({"id": "new"})
    assert presets.active(settings)["changed"] is False


def test_active_broken_snapshot_does_not_raise():
    settings = config.default_settings()
    settings["scenario_snapshot"] = "не снимок"
    result = presets.active(settings)
    assert result["id"] == "" and result["active"] is False


def test_each_scenario_sets_full_key_set_and_all_differ():
    full = set(presets.PRESET_KEYS)
    seen = []
    for item in presets.presets():
        # каждый сценарий задаёт весь набор ключей — иначе подсветка случайна
        assert set(item["values"]) == full, item["id"]
        seen.append(tuple(sorted(item["values"].items())))
    # никакие два сценария не совпадают по значениям
    assert len(set(seen)) == len(seen)
