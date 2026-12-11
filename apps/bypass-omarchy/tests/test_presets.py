"""Сценарии (Ф5): чистый apply (D-050), снимок и признак ручной правки.

5G.2/D-050: модуль делегирован ядерным атомам единого контракта
«чистота + снимок» — apply возвращает НОВЫЙ словарь (переданный не
меняется), новый конфиг в ответе ``"settings"``; мутационные пины
переписаны под чистоту. Дрейф литералов ``PRESETS``/``PRESET_KEYS`` с
ядром и идентичность ``PresetError`` — пиннятся здесь же.
"""

from __future__ import annotations

import copy

import pytest
from omavpn_core import config, presets

from bypass_manager.core.domain import presets as core_presets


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

    # D-050: чистота — переданный словарь не меняется.
    assert settings == before
    assert result["ok"] is True and result["id"] == "max"
    assert set(result["changed"]) <= set(presets.PRESET_KEYS)
    new = result["settings"]
    for key, value in before.items():
        if key in presets.PRESET_KEYS or key == "scenario_snapshot":
            continue
        assert new[key] == value, key
    assert new["routing_mode"] == "all"
    assert new["youtube_via_vpn"] is True
    assert new["strict_route"] is True
    assert new["scenario_snapshot"] == result["values"]


def test_apply_twice_reports_no_changes():
    settings = _settings()
    first = presets.apply(settings, "max")
    second = presets.apply(first["settings"], "max")
    assert second["changed"] == []
    assert second["settings"]["scenario_snapshot"] == second["values"]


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
    settings = presets.apply(settings, "max")["settings"]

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
    settings = presets.apply(settings, "just")["settings"]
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


# ---- делегирование ядру (5G.2/D-050): дрейф и идентичность ------------------


def test_catalog_literals_match_core():
    # литералы приложения — побайтовые копии ядерных (DRIFT-пин)
    assert tuple(presets.PRESETS) == tuple(core_presets.PRESETS)
    assert presets.PRESET_KEYS == core_presets.PRESET_KEYS


def test_preset_error_is_core_class():
    # идентичность класса: ``except`` в api.py ловит тот же класс,
    # что поднимает ядро (PEP 562 __getattr__ в модуле-обёртке)
    assert presets.PresetError is core_presets.PresetError
    with pytest.raises(presets.PresetError):
        presets.apply(_settings(), "нет-такого")


def test_apply_purity_and_settings_key():
    # чистота буквально: ни одного изменения во входном словаре;
    # новый конфиг — в ответе «settings»
    settings = _settings()
    before = copy.deepcopy(settings)
    plan = presets.apply(settings, "just")
    presets.apply(settings, "max")
    assert settings == before
    assert plan["settings"] is not settings
    assert plan["settings"]["scenario_snapshot"] == plan["values"]


def test_get_returns_catalog_item():
    # проводка get(): каталог приложения (не чужой), копия, неизвестный — None
    item = presets.get("just")
    assert item is not None and item["id"] == "just"
    assert item["values"] == presets.PRESETS[0]["values"]
    assert presets.get("нет-такого") is None
    assert presets.get(None) is None


def test_apply_defaults_seam_partial_cfg():
    # Частичный конфиг: недостающие ключи берёт DEFAULT_SETTINGS (шов
    # defaults), а не None. «just» совпадает с DEFAULT_SETTINGS полностью —
    # изменён только routing_mode ("all" в конфиге против "normal"
    # сценария). Без шва (None) в changed попали бы и остальные ключи.
    result = presets.apply({"routing_mode": "all"}, "just")
    assert result["changed"] == ["routing_mode"]
