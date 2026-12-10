"""Сценарии настроек ядра (фаза 2, подшаг 2C): чистый apply (D-050),
снимок и признак ручной правки.

Порт ``test_presets.py`` из bypass-omarchy 4.1.2: базовый словарь стрится
из значений по умолчанию пресет-ключей (ядро не импортирует конфиг
приложения — defaults передаются явно). Кейсы параметра ``defaults`` —
новые, адаптация ядра их обязана подтверждать. D-050 (решение владельца
10.12.2026): ``apply`` ЧИСТАЯ — переданный словарь не меняется, новый
конфиг (значения + снимок) возвращается в ``"settings"``; мутационные
пины порта переписаны под чистоту. Секция «единый контракт» — каталог
параметром, ``title``, ``PresetError``, round-trip.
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
    first = presets.apply(settings, "max", defaults=DEFAULTS)
    second = presets.apply(first["settings"], "max", defaults=DEFAULTS)
    assert second["changed"] == []
    assert second["settings"]["scenario_snapshot"] == second["values"]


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
    settings = presets.apply(settings, "max", defaults=DEFAULTS)["settings"]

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
    settings = presets.apply(settings, "just", defaults=DEFAULTS)["settings"]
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
    assert result["settings"]["routing_mode"] == "normal"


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
    settings = presets.apply(settings, "max", defaults=DEFAULTS)["settings"]
    settings["youtube_via_vpn"] = "TRUE"
    result = presets.active(settings, defaults=DEFAULTS)
    assert result["changed"] is False


# ---- единый контракт (D-050): каталог параметром, title, чистота -----------


def test_apply_purity_original_untouched():
    # Чистота буквально: ни одного изменения в переданном словаре.
    settings = _settings()
    before = copy.deepcopy(settings)
    presets.apply(settings, "just", defaults=DEFAULTS)
    presets.apply(settings, "max", defaults=DEFAULTS)
    assert settings == before


def test_apply_unknown_id_raises_and_leaves_settings():
    settings = _settings()
    before = copy.deepcopy(settings)
    with pytest.raises(presets.PresetError):
        presets.apply(settings, "")
    with pytest.raises(presets.PresetError):
        presets.apply(settings, None)
    assert settings == before


def test_apply_non_dict_raises():
    with pytest.raises(presets.PresetError):
        presets.apply("не словарь", "just")  # type: ignore[arg-type]


def test_roundtrip_active_finds_applied():
    # apply → active: id найден по снимку; ручная правка ключа — changed,
    # id не слетает.
    for preset_id in ("just", "max"):
        settings = presets.apply(_settings(), preset_id,
                                 defaults=DEFAULTS)["settings"]
        found = presets.active(settings, defaults=DEFAULTS)
        assert found["id"] == preset_id and found["active"] is True
        assert found["changed"] is False


def test_catalog_parameter_tray():
    # Каталог — параметр: каталог tray (D-036) через единый контракт.
    plan = presets.apply({}, "vpn", catalog=presets.TRAY_PRESETS,
                         defaults={"routing_mode": "blocked",
                                   "youtube_via_vpn": False,
                                   "blocked_list_enabled": True})
    assert plan["id"] == "vpn" and plan["title"] == "Всё через VPN"
    assert plan["settings"]["scenario_snapshot"]["routing_mode"] == "all"
    found = presets.active(plan["settings"], catalog=presets.TRAY_PRESETS)
    assert found["id"] == "vpn"


def test_title_known_and_unknown():
    assert presets.title("just") == "Просто работает"
    assert presets.title("max", catalog=presets.TRAY_PRESETS) == "Максимум обхода"
    assert presets.title("нет") == ""
    assert presets.title(None) == ""


def test_get_returns_copies():
    item = presets.get("just")
    item["values"]["routing_mode"] = "мусор"
    again = presets.get("just")
    assert again["values"]["routing_mode"] == "normal"
    tray_item = presets.get("vpn", catalog=presets.TRAY_PRESETS)
    assert tray_item["id"] == "vpn"
    assert presets.get("just", catalog=presets.TRAY_PRESETS) is None
