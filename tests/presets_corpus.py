"""Корпуса входов golden-тестов пресетов (фаза 4, подшаг 4G).

Не ``test_*.py`` — pytest не собирает; импортируется
``test_presets_tray.py`` и ``tools/capture_goldens_presets.py`` (единый
источник входов теста и захвата — паттерн 3C/4B/4C/4D/4E/4F).

Стороны (D-036): контракты apply/active НЕсовместимы (tray: новый словарь +
matching-active; omarchy: мутация + scenario_snapshot + PresetError) —
ядро несёт обе семантики. Шов ``defaults``: tray ``_matches``/``active``
берут отсутствующие ключи из ``DEFAULTS`` приложения, omarchy apply/active —
из ``DEFAULT_SETTINGS``; захват подставляет релевантные subset-дефолты
(tray: ключи values пресетов; omarchy: ``PRESET_KEYS``) и хранит их в
golden (тест самодостаточен).
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray

#: Входы ``tray_apply``: (cfg, preset_id). apply не требует defaults.
TRAY_APPLY_CASES: list[tuple[dict, object]] = [
    ("empty_zapret", {}, "zapret"),
    ("empty_vpn", {}, "vpn"),
    ("with_extra_keys", {"xray_port": 10808, "routing_mode": "all"}, "telegram"),
    ("override_existing", {"routing_mode": "all", "youtube_via_vpn": True},
     "zapret"),
    ("unknown_id", {"routing_mode": "blocked"}, "нет-такого"),
    ("empty_id", {}, ""),
    ("none_id", {}, None),
    ("not_dict", "мусор", "zapret"),
    ("max", {}, "max"),
]

#: Входы ``tray_get``/``tray_title``: preset_id. ``" zapret "`` — проба
#: strip-шева (пробелы + верный регистр → совпадение; регистр не нормализуется).
TRAY_GET_CASES: list[object] = [
    "zapret", "vpn", "telegram", "max", "нет-такого", "", None, 42,
    " ZAPRET ", " zapret ",
]

#: Входы ``tray_matches``/``tray_active``: cfg (defaults — subset в golden).
TRAY_MATCHES_CASES: list[tuple[str, dict, str]] = [
    # (name, cfg, preset_id для values)
    ("matches_zapret", {"routing_mode": "blocked", "youtube_via_vpn": False,
                        "blocked_list_enabled": True}, "zapret"),
    ("matches_vpn", {"routing_mode": "all", "youtube_via_vpn": True,
                     "blocked_list_enabled": False}, "vpn"),
    ("no_match", {"routing_mode": "all", "youtube_via_vpn": False,
                  "blocked_list_enabled": True}, "zapret"),
    ("routing_mode_mixed_case", {"routing_mode": " BLOCKED ",
                                 "youtube_via_vpn": False,
                                 "blocked_list_enabled": True}, "zapret"),
    ("bool_from_string", {"routing_mode": "blocked", "youtube_via_vpn": "true",
                          "blocked_list_enabled": "1"}, "zapret"),
    ("bool_string_false_not_truthy", {"routing_mode": "blocked",
                                      "youtube_via_vpn": "непустая строка",
                                      "blocked_list_enabled": True}, "zapret"),
    ("missing_keys_use_defaults", {}, "zapret"),  # все ключи из defaults
]

#: Входы ``tray_active``: cfg (matching по всему каталогу).
TRAY_ACTIVE_CASES: list[tuple[str, dict]] = [
    ("zapret_cfg", {"routing_mode": "blocked", "youtube_via_vpn": False,
                    "blocked_list_enabled": True}),
    ("vpn_cfg", {"routing_mode": "all", "youtube_via_vpn": True,
                 "blocked_list_enabled": False}),
    ("telegram_cfg", {"routing_mode": "blocked", "youtube_via_vpn": False,
                      "blocked_list_enabled": False}),
    ("max_cfg", {"routing_mode": "all", "youtube_via_vpn": True,
                 "blocked_list_enabled": True}),
    ("no_preset_matches", {"routing_mode": "мусор", "youtube_via_vpn": None,
                           "blocked_list_enabled": None}),
    ("not_dict", "мусор"),
    ("empty_cfg", {}),  # defaults решат — зависит от subset
]

# -------------------------------------------------------------- omarchy

#: Входы omarchy ``apply``: (name, settings_base, preset_id). Захват
#: копирует base на каждый вызов (apply мутирует); defaults — subset в
#: golden. Повторный apply и ручная правка snapshot — юнит-тесты 2A
#: (test_presets_core.py), здесь не дублируются.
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
