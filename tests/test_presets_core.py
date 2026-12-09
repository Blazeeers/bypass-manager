"""Сценарии настроек ядра (фаза 2, подшаг 2C): меняют только свои ключи,
снимок и признак ручной правки.

Порт ``test_presets.py`` из bypass-omarchy 4.1.2: базовый словарь стрится
из значений по умолчанию пресет-ключей (ядро не импортирует конфиг
приложения — defaults передаются явно). Кейсы параметра ``defaults`` —
новые, адаптация ядра их обязана подтверждать.
"""

from __future__ import annotations

import copy

import pytest

from bypass_manager.core.domain import presets

#: Дефолты пресет-ключей — копия DEFAULT_SETTINGS bypass-omarchy 4.1.2
#: (значения на 09.12.2026; при расхождении с приложением тест ядра не
#: знает об этом — это приложение сверяет свои дефолты при переключении).
DEFAULTS = {
    "routing_mode": "normal",
    "youtube_via_vpn": False,
    "blocked_list_enabled": True,
    "discord_via": "zapret",
    "strict_route": False,
}


def _settings() -> dict:
    """Настройки с «чужими» ключами: сценарий не должен их касаться."""
    settings = dict(DEFAULTS)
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

    result = presets.apply(settings, "max", defaults=DEFAULTS)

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
    presets.apply(settings, "max", defaults=DEFAULTS)
    second = presets.apply(settings, "max", defaults=DEFAULTS)
    assert second["changed"] == []
    assert settings["scenario_snapshot"] == second["values"]


def test_unknown_scenario_raises_and_leaves_settings():
    settings = _settings()
    before = copy.deepcopy(settings)
    with pytest.raises(presets.PresetError):
        presets.apply(settings, "нет-такого")
    assert settings == before


def test_active_without_snapshot_is_empty():
    result = presets.active(dict(DEFAULTS), defaults=DEFAULTS)
    assert result == {
        "id": "",
        "active": False,
        "changed": False,
        "changed_keys": [],
        "values": {},
    }


def test_active_reports_scenario_and_manual_changes():
    settings = _settings()
    presets.apply(settings, "max", defaults=DEFAULTS)

    active = presets.active(settings, defaults=DEFAULTS)
    assert active["id"] == "max" and active["active"] is True
    assert active["changed"] is False and active["changed_keys"] == []

    settings["discord_via"] = "zapret"
    changed = presets.active(settings, defaults=DEFAULTS)
    assert changed["id"] == "max"
    assert changed["changed"] is True
    assert changed["changed_keys"] == ["discord_via"]
    # Снимок не переписывается: правка пользователя видна, сценарий не «слетает».
    assert settings["scenario_snapshot"]["discord_via"] == "vpn"


def test_active_ignores_unrelated_changes():
    settings = _settings()
    presets.apply(settings, "just", defaults=DEFAULTS)
    settings["node_index"] = 7
    settings["profiles"].append({"id": "new"})
    assert presets.active(settings, defaults=DEFAULTS)["changed"] is False


def test_active_broken_snapshot_does_not_raise():
    settings = dict(DEFAULTS)
    settings["scenario_snapshot"] = "не снимок"
    result = presets.active(settings, defaults=DEFAULTS)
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


# ---- новые кейсы адаптации ядра: явный параметр defaults -------------------


def test_defaults_fill_missing_keys():
    # Ключа routing_mode в настройках нет. У «just» он равен "normal" —
    # дефолт "normal" совпадает сwant, поэтому ключ НЕ помечается изменённым
    # (без дефолтов сравнение было бы с None и ключ «изменился» бы ложно).
    settings = {"youtube_via_vpn": False, "blocked_list_enabled": True,
                "discord_via": "zapret", "strict_route": False}
    result = presets.apply(settings, "just", defaults=DEFAULTS)
    assert "routing_mode" not in result["changed"]
    assert settings["routing_mode"] == "normal"


def test_without_defaults_missing_key_compares_with_none():
    # Без defaults отсутствующий ключ сравнивается с None — «just» не
    # подсветится у пустого словаря (честное «сценария нет»).
    settings: dict = {}
    result = presets.apply(settings, "just")
    assert "routing_mode" in result["changed"]
    empty = presets.active({}, defaults=None)
    assert empty["active"] is False


def test_string_bools_normalise_like_config():
    # Строка "true" из правленого вручную файла — не «изменение вручную».
    settings = _settings()
    presets.apply(settings, "max", defaults=DEFAULTS)
    settings["youtube_via_vpn"] = "TRUE"
    result = presets.active(settings, defaults=DEFAULTS)
    assert result["changed"] is False
