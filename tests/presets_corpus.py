"""Корпуса входов golden-тестов пресетов (4G; D-050 — единый контракт).

Не ``test_*.py`` — pytest не собирает; импортируется
``test_presets_tray.py`` и ``tools/capture_goldens_presets.py`` (единый
источник входов теста и захвата — паттерн 3C/4B/4C/4D/4E/4F).

D-050 (решение владельца 10.12.2026): контракты apply/active слиты в
единый «чистота + снимок»: ``apply`` возвращает НОВЫЙ словарь (значения +
``scenario_snapshot``) в ``"settings"``, неизвестный id — ``PresetError``;
``active`` — по снимку; каталог — параметр. Секции ``UNIFIED_*`` —
golden единого контракта (захват из ядра с самосверкой инвариантов:
чистота, round-trip, каталог-изоляция). 5H: секции первого слоя
``TRAY_APPLY/GET/MATCHES/ACTIVE_CASES`` удалены вместе с tray_-атомами
(склад D-036); tray-секции живы только сценарные (4K). ``OMARCHY_APPLY_CASES``
— только живое сравнение (вендоренный omarchy до делегирования 5G.2);
его golden-секция заменена ``UNIFIED_*``. Шов ``defaults``: subset-
дефолты хранятся в golden (тест самодостаточен).
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray
#
# 5H: секции первого слоя (TRAY_APPLY/GET/MATCHES/ACTIVE_CASES) удалены
# вместе с tray_-атомами (склад D-036; приложения делегировали первый
# слой единым функциям — 5G.3). Живой секции атомов больше нет; единый
# контракт пинится секциями ``UNIFIED_*`` ниже, сценарный слой 4K — ниже.

#: Входы ``get_scenario``: scenario_id. ``" just "`` — проба strip-шева
#: (регистр НЕ нормализуется: каталог в нижнем регистре, ``" JUST "`` → None).
TRAY_GET_SCENARIO_CASES: list[object] = [
    "just", "games", "streams", "max", "нет-такого", "", None, 42,
    " JUST ", " just ",
]

#: Входы ``apply_scenario``: (name, cfg, scenario_id). apply НЕ мутирует cfg
#: (создаёт новый); ``zapret_dir`` из cfg решает, будет ли предупреждение
#: «сначала установите zapret». defaults — subset в golden (тест самодостаточен).
TRAY_SCENARIO_APPLY_CASES: list[tuple[str, object, object]] = [
    ("just_from_defaults", {}, "just"),
    ("games_from_defaults", {}, "games"),
    ("streams_from_defaults", {}, "streams"),
    ("max_from_defaults", {}, "max"),
    ("just_with_zapret_dir", {"zapret_dir": "C:\\zapret"}, "just"),
    ("games_partial_cfg", {"routing_mode": "all",
                           "game_filter_tcp": "80-90"}, "games"),
    ("games_spaced_range", {"game_filter_tcp": "1024 - 65535",
                            "game_filter_udp": "1024 - 65535"}, "games"),
    ("max_tun", {}, "max"),
    ("unknown_id", {}, "нет-такого"),
    ("empty_id", {}, ""),
    ("none_id", {}, None),
    ("not_dict", "мусор", "just"),
]

#: Входы ``scenario_state``: (name, cfg). ``manual`` — ключи снимка, чьё
#: текущее значение не совпадает (сравнение через нормализаторы + defaults).
TRAY_SCENARIO_STATE_CASES: list[tuple[str, object]] = [
    ("no_snapshot", {"routing_mode": "blocked"}),
    ("just_snapshot_clean", {"scenario_id": "just",
                             "scenario_snapshot": {"routing_mode": "blocked",
                                                   "youtube_via_vpn": False}}),
    ("manual_routing_change", {"scenario_id": "just",
                               "scenario_snapshot": {"routing_mode": "blocked",
                                                     "youtube_via_vpn": False},
                               "routing_mode": "all"}),
    ("games_filter_changed", {"scenario_id": "games",
                              "scenario_snapshot": {"game_filter_mode": "all",
                                                    "game_filter_tcp": "1024-65535"},
                              "game_filter_mode": "disabled"}),
    ("empty_snapshot", {"scenario_id": "just", "scenario_snapshot": {}}),
    ("snapshot_not_dict", {"scenario_id": "just", "scenario_snapshot": "мусор"}),
    ("not_dict", "мусор"),
    ("none", None),
]

# -------------------------------------------------------------- omarchy

#: Входы omarchy ``apply``: (name, settings_base, preset_id). Только
#: живое сравнение вендоренного omarchy с ядром (общие поля плана:
#: ``ok``/``id``/``title``/``values``/``changed`` — без ``settings``);
#: golden-секция заменена ``UNIFIED_APPLY_CASES`` (D-050). Повторный
#: apply и ручная правка snapshot — юнит-тесты (test_presets_core.py).
OMARCHY_APPLY_CASES: list[tuple[str, dict, str]] = [
    ("just_from_defaults", {}, "just"),
    ("max_from_defaults", {}, "max"),
    ("with_foreign_keys", {"node_index": 2, "profiles": [{"id": "t"}],
                           "custom": {"a": 1}}, "just"),
    ("override_existing", {"routing_mode": "all", "youtube_via_vpn": True},
     "just"),
    ("unknown_id", {}, "нет-такого"),       # PresetError (обе стороны)
    ("not_dict", "мусор", "just"),          # PresetError (обе стороны)
]

#: Входы omarchy ``active``: статические settings (без snapshot / не словарь).
#: Дрейф active-семантики (snapshot + changed) покрыт юнит-тестами 2A.
OMARCHY_ACTIVE_CASES: list[tuple[str, object]] = [
    ("no_snapshot", {"routing_mode": "normal", "youtube_via_vpn": False}),
    ("empty", {}),
    ("not_dict", "мусор"),
    ("none", None),
]

# ------------------------------------------------- единый контракт (D-050)

#: Входы единого ``apply``: (name, base, preset_id, catalog).
#: ``catalog`` — «omarchy» (``PRESETS``) или «tray» (``TRAY_PRESETS``);
#: apply ЧИСТАЯ (D-050): base не меняется, новый конфиг — в ``settings``
#: ответа. Неизвестный id / не-словарь — ``PresetError``. Каталог-изоляция:
#: id чужого каталога — ошибка. Захват из ядра с самосверкой инвариантов
#: (чистота; round-trip active; changed-пересчёт) — ``UNIFIED_*``.
UNIFIED_APPLY_CASES: list[tuple[str, object, object, str]] = [
    ("omarchy_just", {}, "just", "omarchy"),
    ("omarchy_max_with_foreign", {"node_index": 2, "profiles": [{"id": "t"}],
                                  "custom": {"a": 1}}, "max", "omarchy"),
    ("omarchy_override", {"routing_mode": "all", "youtube_via_vpn": True},
     "just", "omarchy"),
    ("omarchy_strip_id", {}, " just ", "omarchy"),
    ("omarchy_unknown_id", {}, "нет-такого", "omarchy"),
    ("omarchy_empty_id", {}, "", "omarchy"),
    ("omarchy_none_id", {}, None, "omarchy"),
    ("omarchy_not_dict", "мусор", "just", "omarchy"),
    ("tray_vpn", {}, "vpn", "tray"),
    ("tray_zapret_with_foreign", {"xray_routes": {"x.com": "proxy"},
                                  "xray_port": 10808}, "zapret", "tray"),
    ("tray_max", {}, "max", "tray"),
    ("tray_unknown_id", {}, "нет-такого", "tray"),
    ("tray_foreign_catalog_id", {}, "just", "tray"),
    ("tray_not_dict", "мусор", "vpn", "tray"),
]

#: Входы единого ``active``: (name, settings, catalog). Снимок — по
#: значениям сценария каталога (снимок tray-«vpn» в каталоге omarchy —
#: каталог-изоляция: id не находится).
UNIFIED_ACTIVE_CASES: list[tuple[str, object, str]] = [
    ("tray_snapshot_vpn",
     {"scenario_snapshot": {"routing_mode": "all", "youtube_via_vpn": True,
                            "blocked_list_enabled": False}}, "tray"),
    ("tray_snapshot_zapret",
     {"scenario_snapshot": {"routing_mode": "blocked",
                            "youtube_via_vpn": False,
                            "blocked_list_enabled": True}}, "tray"),
    ("tray_snapshot_manual_change",
     {"scenario_snapshot": {"routing_mode": "all", "youtube_via_vpn": True,
                            "blocked_list_enabled": False},
      "routing_mode": "blocked"}, "tray"),
    ("tray_no_snapshot_matching_values",
     {"routing_mode": "all", "youtube_via_vpn": True,
      "blocked_list_enabled": False}, "tray"),
    ("tray_broken_snapshot", {"scenario_snapshot": "не снимок"}, "tray"),
    ("tray_snapshot_in_omarchy_catalog",
     {"scenario_snapshot": {"routing_mode": "all", "youtube_via_vpn": True,
                            "blocked_list_enabled": False}}, "omarchy"),
    ("omarchy_snapshot_just",
     {"scenario_snapshot": {"routing_mode": "normal",
                            "youtube_via_vpn": False,
                            "blocked_list_enabled": True,
                            "discord_via": "zapret", "strict_route": False}},
     "omarchy"),
    ("omarchy_not_dict", "мусор", "omarchy"),
]
