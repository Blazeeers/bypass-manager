"""Корпуса входов golden-тестов health (фаза 4, подшаг 4C).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_health_core.py``
и ``tools/capture_goldens_health.py`` (единый источник входов теста и
захвата — паттерн 3C/4B).

Стороны (D-032): tray — дашборд сервисов (вердикты, пункты, нормализация
``health_items``); omarchy — liveness (детект изменения состояния). Чистое
ядро каждой стороны; per-service вердикт-машины и пробы — фаза 5.
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray

#: Входы ``verdict``: список пунктов (или мусор).
VERDICT_CASES: list[tuple[str, object]] = [
    ("empty_list", []),
    ("none", None),
    ("only_ok", [{"state": "ok"}, {"state": "ok"}]),
    ("has_warn", [{"state": "ok"}, {"state": "warn"}]),
    ("has_bad", [{"state": "ok"}, {"state": "bad"}]),
    ("bad_and_warn", [{"state": "bad"}, {"state": "warn"}]),
    ("off_only", [{"state": "off"}]),
    ("non_dict_entries", ["мусор", 42, None]),
    ("missing_state", [{"id": "x"}, {"state": ""}]),
    ("mixed_garbage", [{"state": "ok"}, "мусор", {"state": "warn"}]),
]

#: Входы ``why``: результат пробы.
WHY_CASES: list[dict] = [
    {"error": "timeout", "status": 0},
    {"status": 200},
    {"status": 403},
    {},
    {"error": "", "status": "?"},
    {"error": None, "status": None},
]

#: Входы ``custom_item_state``: (record, ok).
CUSTOM_STATE_CASES: list[tuple[dict, bool]] = [
    ({"level": "critical"}, True),
    ({"level": "critical"}, False),
    ({"level": "minor"}, False),
    ({}, False),
    ({"level": "мусор"}, False),
    ({"level": "CRITICAL"}, False),  # регистр значим: точное сравнение → warn
]

#: Входы ``proxied_groups``: (cfg, proxy).
PROXIED_GROUPS_CASES: list[tuple[dict, dict]] = [
    ("all_mode", {"routing_mode": "all"}, {}),
    ("stream_fallback", {}, {"stream": True}),
    ("stream_with_youtube_vpn", {"youtube_via_vpn": True}, {"stream": True}),
    ("youtube_proxy_flag", {}, {"youtube_proxy": True}),
    ("discord_proxy_flag", {}, {"discord_proxy": True}),
    ("proxy_routing_mode_all", {}, {"routing_mode": "all"}),
    ("empty", {}, {}),
    ("none_cfg", None, None),
    ("stream_only_discord", {}, {"stream": True, "discord_proxy": True}),
]

#: Входы ``normalise_health_items``: значение из конфига.
HEALTH_ITEMS_CASES: list[tuple[str, object]] = [
    ("none", None),
    ("empty_list", []),
    ("not_list", "мусор"),
    ("valid_builtin", [{"id": "youtube", "title": "YouTube",
                        "kind": "builtin", "probe": "youtube"}]),
    ("valid_https", [{"id": "site", "title": "Сайт", "kind": "https",
                      "target": "https://example.com", "expect": {"status": "2xx",
                                                                  "contains": "ok"}}]),
    ("valid_tcp", [{"id": "port", "title": "Порт", "kind": "tcp",
                    "target": "example.com:443"}]),
    ("no_id", [{"title": "Без id", "kind": "builtin", "probe": "youtube"}]),
    ("unknown_kind", [{"id": "x", "title": "X", "kind": "weird"}]),
    ("unknown_probe", [{"id": "x", "title": "X", "kind": "builtin",
                        "probe": "нет-такой"}]),
    ("broken_https_target", [{"id": "x", "title": "X", "kind": "https",
                              "target": "не-адрес"}]),
    ("broken_tcp_target", [{"id": "x", "title": "X", "kind": "tcp",
                            "target": "хост:abc"}]),
    ("duplicate_id", [{"id": "x", "title": "X1", "kind": "builtin",
                       "probe": "youtube"},
                      {"id": "x", "title": "X2", "kind": "builtin",
                       "probe": "telegram"}]),
    ("non_dict_entry", ["мусор"]),
    ("show_check_consistency", [{"id": "x", "title": "X", "kind": "builtin",
                                 "probe": "youtube", "check": False}]),
    ("too_many_custom", [{"id": f"c{i}", "title": f"C{i}", "kind": "tcp",
                          "target": f"example.com:{443 + i}"} for i in range(12)]),
    ("timeout_garbage", [{"id": "x", "title": "X", "kind": "builtin",
                          "probe": "youtube", "timeout": "мусор"}]),
    ("level_override", [{"id": "telegram", "title": "Telegram",
                         "kind": "builtin", "probe": "telegram",
                         "level": "critical"}]),
]

#: Входы ``normalise_expect``.
EXPECT_CASES: list[object] = [
    None,
    "мусор",
    {},
    {"status": "2xx"},
    {"status": "ANY"},
    {"status": "200"},
    {"status": "99"},
    {"status": True},
    {"status": 404},
    {"status": 999},
    {"contains": "x" * 300},
    {"contains": 42},
]

#: Входы ``health_text``/``health_bool``/``health_timeout``/``health_via``.
TEXT_CASES: list[tuple[object, int]] = [
    ("  example.com  ", 64),
    (None, 64),
    (42, 8),
    ("x" * 100, 10),
]
BOOL_CASES: list[tuple[object, bool]] = [
    (True, True), (False, False), (1, True), (0, False), ("мусор", True),
    (None, False),
]
TIMEOUT_CASES: list[object] = [
    5, "5", 0.4, 100, -10, "мусор", None, 2.6,
]
VIA_CASES: list[object] = [
    "auto", "proxy", "direct", "PROXY", "мусор", None, "",
]
LEVEL_CASES: list[tuple[str, object, str]] = [
    ("youtube", "critical", "builtin"),
    ("youtube", None, "builtin"),
    ("telegram", None, "builtin"),
    ("telegram", "critical", "builtin"),
    ("custom", None, "https"),
    ("custom", "critical", "https"),
    ("x", "мусор", "builtin"),
]
HTTPS_TARGET_CASES: list[str] = [
    "https://example.com", "http://example.com/x", "ftp://example.com",
    "example.com", "https://", "", "https://[bad",
]
TCP_TARGET_CASES: list[str] = [
    "example.com:443", "example.com:0", "example.com:65536",
    "example.com:abc", "example.com", ":443", "host::443",
]

# -------------------------------------------------------------- omarchy

#: Входы ``liveness_changed``: (previous, current).
LIVENESS_CHANGED_CASES: list[tuple[object, object]] = [
    ("same", {"vpn": "up", "zapret": "on"}, {"vpn": "up", "zapret": "on"}),
    ("vpn_diff", {"vpn": "up"}, {"vpn": "down"}),
    ("zapret_diff", {"zapret": "on"}, {"zapret": "off"}),
    ("vpn_reason_diff", {"vpn_reason": "a"}, {"vpn_reason": "b"}),
    ("new_key", {}, {"vpn": "up"}),
    ("previous_not_mapping", "мусор", {"vpn": "up"}),
    ("previous_none", None, {"vpn": "up"}),
    ("time_keys_ignored", {"checked_wall": 1, "vpn": "up"},
     {"checked_wall": 2, "vpn": "up"}),
    ("mono_ignored", {"mono": 1.0, "zapret_intent": "on"},
     {"mono": 2.0, "zapret_intent": "on"}),
    ("all_keys_diff", {"vpn": "a", "vpn_reason": "b", "vpn_confident": True,
                       "vpn_mode": "tun", "vpn_tun": True, "zapret": "c",
                       "zapret_reason": "d", "zapret_intent": "e"},
     {"vpn": "z", "vpn_reason": "y", "vpn_confident": False,
      "vpn_mode": "proxy", "vpn_tun": False, "zapret": "x",
      "zapret_reason": "w", "zapret_intent": "v"}),
]
