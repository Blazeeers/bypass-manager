"""Тесты настроек: умолчания v2, миграция v1, сохранение и валидация."""

from __future__ import annotations

import json

import pytest

from omavpn_core import config, paths


def _write_settings(root, payload) -> None:
    path = paths.settings_path(root)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")


def test_defaults_match_schema_v2(sandbox):
    loaded = config.load_settings()

    assert loaded.missing is True
    assert loaded.data == config.default_settings()
    data = loaded.data
    assert data["schema"] == 2
    assert data["desired_mode"] == "on"
    assert data["youtube_via_vpn"] is False
    assert data["discord_via"] == "zapret"
    assert data["blocked_list_enabled"] is True
    assert data["mtu"] is None
    assert data["profile_index"] == 0
    assert data["node_index"] == -1


def test_load_merges_v1_into_v2(sandbox):
    _write_settings(
        sandbox,
        {
            "profile_index": 2,
            "node_index": 3,
            "mode": "proxy",
            "strict_route": True,
            "stack": "system",
            "refilter": False,
        },
    )

    loaded = config.load_settings()
    data = loaded.data

    assert loaded.ok is True
    assert data["schema"] == 2
    assert data["profile_index"] == 2
    assert data["node_index"] == 3
    assert data["mode"] == "proxy"
    assert data["strict_route"] is True
    assert data["stack"] == "system"
    assert data["blocked_list_enabled"] is False
    assert "refilter" not in data
    assert "refilter_enabled" not in data
    # Недостающие ключи взяты из умолчаний.
    assert data["update_check_hours"] == 24
    assert data["youtube_via_vpn"] is False


def test_refilter_enabled_has_priority_over_legacy_refilter(sandbox):
    _write_settings(sandbox, {"refilter": False, "refilter_enabled": True})

    assert config.load_settings().data["blocked_list_enabled"] is True


def test_legacy_mtu_9000_is_normalized(sandbox):
    _write_settings(sandbox, {"mtu": 9000})

    assert config.load_settings().data["mtu"] == 1500


def test_save_rejects_mtu_9000_with_explicit_reason(sandbox):
    """Записать 9000 нельзя, но старый файл с ним читается как 1500.

    Молчаливое понижение при записи скрывало бы, что значение не применилось:
    до 2.1.0 TUN с mtu 9000 рвал TLS, поэтому отказ должен быть явным.
    """
    payload = config.default_settings()
    payload["mtu"] = 9000

    with pytest.raises(config.SettingsError) as excinfo:
        config.save_settings(payload)

    message = str(excinfo.value)
    assert "9000" in message and "8999" in message
    assert not paths.settings_path(sandbox).exists()


def test_save_accepts_mtu_up_to_8999(sandbox):
    payload = config.default_settings()
    payload["mtu"] = 8999

    assert config.save_settings(payload)["mtu"] == 8999


def test_unknown_stack_falls_back_to_gvisor(sandbox):
    _write_settings(sandbox, {"stack": "magic"})

    assert config.load_settings().data["stack"] == "gvisor"


def test_save_and_load_roundtrip(sandbox):
    data = config.default_settings()
    data.update({"desired_mode": "off", "autoconnect": True, "quiet": False})

    written = config.save_settings(data)

    assert written["schema"] == 2
    disk = json.loads(paths.settings_path(sandbox).read_text(encoding="utf-8"))
    assert disk == written
    assert config.load_settings().data == written


def test_save_rejects_bad_values_without_touching_file(sandbox):
    config.save_settings(config.default_settings())
    before = paths.settings_path(sandbox).read_text(encoding="utf-8")

    bad_cases = [
        {"theme": "purple"},
        {"desired_mode": "maybe"},
        {"discord_via": "direct"},
        {"mode": "socks"},
        {"autoconnect": "yes"},
        {"update_check_hours": "много"},
        {"mtu": 100},
        {"profile_index": -1},
        {"health_checks": "youtube"},
        {"scenario_snapshot": []},
    ]
    for patch in bad_cases:
        payload = config.default_settings()
        payload.update(patch)
        with pytest.raises(config.SettingsError):
            config.save_settings(payload)

    assert paths.settings_path(sandbox).read_text(encoding="utf-8") == before


def test_save_accepts_partial_settings_and_fills_defaults(sandbox):
    written = config.save_settings({"desired_mode": "auto", "youtube_via_vpn": False})

    assert written["desired_mode"] == "auto"
    assert written["youtube_via_vpn"] is False
    assert written["schema"] == 2
    assert written["theme"] == "auto"


def test_corrupt_settings_are_backed_up(sandbox):
    path = paths.settings_path(sandbox)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("{ broken", encoding="utf-8")

    loaded = config.load_settings()

    assert loaded.ok is False
    assert loaded.data == config.default_settings()
    assert loaded.backup is not None
    assert loaded.backup.exists()


def test_utf16_settings_are_backed_up_not_raised(sandbox):
    path = paths.settings_path(sandbox)
    path.parent.mkdir(parents=True, exist_ok=True)
    raw = '{"mtu": 1400, "theme": "dark"}'.encode("utf-16")
    path.write_bytes(raw)

    loaded = config.load_settings()

    assert loaded.ok is False
    assert loaded.data == config.default_settings()
    assert loaded.backup is not None and loaded.backup.exists()
    assert loaded.backup.read_bytes() == raw
    assert "UTF-8" in loaded.error
    assert path.read_bytes() == raw
