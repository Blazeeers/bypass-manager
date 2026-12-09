"""Корпуса входов golden-тестов transfer (фаза 4, подшаг 4F).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_transfer_core.py``
и ``tools/capture_goldens_transfer.py`` (единый источник входов теста и
захвата — паттерн 3C/4B/4C/4D/4E).

Стороны (D-035): tray — «safe/full + coerce» (списки настроек — СТРОКИ);
omarchy — «canonical + лимиты + сигнатуры» (списки переноса — СЛОВАРИ).
Разные модели переноса — ядро несёт чистое ядро каждой стороны под своими
именами; слияние оркестрации export/import — фаза 5.

Шов ``known_keys`` (tray ``settings_from`` итерирует ``config.DEFAULTS`` —
схему приложения): в golden кейсы хранят ``known_keys``, чтобы тест был
самодостаточным (захват использует реальные ключи ``DEFAULTS`` tray).
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray

#: Входы ``settings_from``: (cfg, include_secrets). ``known_keys`` — в
#: golden (захват подставляет реальные ключи ``config.DEFAULTS`` tray).
SETTINGS_FROM_CASES: list[tuple[dict, bool]] = [
    ({}, False),
    ({"xray_port": 10808, "routing_mode": "blocked"}, False),
    ({"xray_links": "vless://u@h:443", "xray_subscription": "https://sub"},
     False),  # секреты — отбрасываются в safe
    ({"xray_links": "vless://u@h:443", "xray_subscription": "https://sub"},
     True),   # с секретами — переносятся
    ({"xray_routes": {"a.example.com": "direct"}}, False),  # ROUTES_KEY отдельно
    ({"routing_mode": "all", "unknown_key": 1}, False),  # неизвестный ключ
]

#: Входы ``routes_payload``/``routes_for_export``: cfg с xray_routes.
ROUTES_CASES: list[tuple[str, dict]] = [
    ("v1_strings", {"xray_routes": {"ads.example.com": "direct",
                                    "games.example.com": "proxy"}}),
    ("v2_objects", {"xray_routes": {"games.example.com": {"route": "proxy",
                                                          "server": "NL"}}}),
    ("empty", {}),
    ("none", None),
    ("mixed", {"xray_routes": {"a.example.com": "direct",
                               "b.example.com": {"route": "proxy",
                                                 "server": "DE"}}}),
]

#: Входы ``coerce_setting``: (key, value, default).
COERCE_SETTING_CASES: list[tuple[str, object, object]] = [
    ("flag", True, True),
    ("flag", "true", True),
    ("flag", 1, True),
    ("flag", "мусор", True),
    ("flag", None, True),
    ("port", 10808, 8080),
    ("port", "10808", 8080),
    ("port", True, 8080),       # bool в int — отказ
    ("port", "abc", 8080),
    ("name", "  x  ", ""),
    ("name", 42, ""),
    ("list", ["a", "b", 1, 2], []),   # tray: kept строки, отброшено 2
    ("list", "не список", []),
    ("list", [], []),
    # ("unknown", "x", object()) — юнит-тест: object() не сериализуется
]

#: Входы ``mode_setting``.
MODE_SETTING_CASES: list[object] = [
    "blocked", "all", " BLOCKED ", "normal", "мусор", "", None, 42,
]

# -------------------------------------------------------------- omarchy

#: Входы ``decode``: payload (str/bytes/dict/мусор).
DECODE_CASES: list[tuple[str, object]] = [
    ("valid_dict", {"settings": {"a": 1}}),
    ("valid_json_str", '{"settings": {"a": 1}}'),
    ("invalid_json", "{битый"),
    ("non_dict_json", "[1, 2, 3]"),
    ("non_dict_str", "мусор"),
    # bytes-payload и слишком большой payload (>MAX_BYTES) — юнит-тесты:
    # bytes не сериализуется в JSON golden, 512 КБ в файле неоправданно
    ("int_payload", 42),
    ("none_payload", None),
    ("empty_dict", {}),
]

#: Входы ``count_links``.
COUNT_LINKS_CASES: list[object] = [
    ("vless://u@h:443#A",),
    ({"links": ["vless://u@h:443", "vmess://x"]},),
    ({"a": {"b": ["trojan://p@h:443", "ss://YWJj"]}, "c": "hysteria2://y"},),
    ("без ссылок",),
    ([],),
    (None,),
    ({"nested": {"deep": {"deeper": ["tuic://z"]}}},),
]

#: Входы ``coerce`` (omarchy): (key, value, default) — списки СЛОВАРИ.
COERCE_CASES: list[tuple[str, object, object]] = [
    ("flag", True, True),
    ("flag", "false", True),
    ("flag", "мусор", True),
    ("num", 5, 0),
    ("num", "5", 0),
    ("num", True, 0),          # bool в int — отказ
    ("str", "  x  ", ""),
    ("str", 42, ""),
    ("profiles", [{"id": "p1"}, "мусор", 42], []),  # kept словари, отброшено 2
    ("profiles", ["Office"], []),   # непустой без объектов — отказ
    ("profiles", [], []),            # пустой — очищает
    ("profiles", "не список", []),
    ("mtu", None, None),            # default None — «не задано»
    # ("unknown", "x", object()) — юнит-тест: object() не сериализуется
]

#: Входы ``profile_map``/``routing_signature``/``enabled_routing_conflicts``.
PROFILE_MAP_CASES: list[object] = [
    ([{"id": "p1", "domains": ["a.com"]}, {"id": "p2"}, "мусор", {"no_id": 1}],),
    ("не список",),
    ([{"id": "  "}],),  # пустой id — пропускается
    (None,),
]

ROUTING_SIGNATURE_CASES: list[object] = [
    ({"domains": ["B.com", "a.com", "A.COM"], "path": "DIRECT"},),
    ({"domains": "не список", "path": "proxy"},),
    ("не профиль",),
    ({},),
    ({"domains": ["x.com"]},),  # без path
]

CONFLICTS_CASES: list[tuple[object, object]] = [
    ("same", [{"id": "p1", "enabled": True, "domains": ["a.com"],
               "path": "direct"}],
     [{"id": "p1", "enabled": True, "domains": ["a.com"], "path": "direct"}]),
    ("domains_changed", [{"id": "p1", "enabled": True, "domains": ["a.com"],
                          "path": "direct"}],
     [{"id": "p1", "enabled": True, "domains": ["b.com"], "path": "direct"}]),
    ("path_changed", [{"id": "p1", "enabled": True, "domains": ["a.com"],
                       "path": "direct"}],
     [{"id": "p1", "enabled": True, "domains": ["a.com"], "path": "proxy"}]),
    ("disabled_old", [{"id": "p1", "enabled": False, "domains": ["a.com"],
                       "path": "direct"}],
     [{"id": "p1", "enabled": True, "domains": ["b.com"], "path": "direct"}]),
    ("removed_in_new", [{"id": "p1", "enabled": True, "domains": ["a.com"],
                         "path": "direct"}],
     [{"id": "p2", "enabled": True, "domains": ["a.com"], "path": "direct"}]),
    ("order_insensitive", [{"id": "p1", "enabled": True,
                            "domains": ["b.com", "a.com"], "path": "direct"}],
     [{"id": "p1", "enabled": True, "domains": ["a.com", "b.com"],
       "path": "DIRECT"}]),
]

#: Входы ``fail``: (error, extra).
FAIL_CASES: list[tuple[str, dict]] = [
    ("простой отказ", {}),
    ("с extra", {"applied": ["a"], "backup": "/x"}),
]
