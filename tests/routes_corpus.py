"""Корпуса входов golden-тестов routes (фаза 4, подшаг 4B).

Не ``test_*.py`` — pytest не собирает; импортируется ``test_routes_core.py``
и ``tools/capture_goldens_routes.py`` (единый источник входов теста и
захвата — паттерн 3C, иначе goldens и живое сравнение разъедутся).

Стороны и расхождения (D-031): tray-база (clean_domain и др.) и атомы
omarchy (omarchy_norm_domain и др.) — разные по построению семантики;
корпуса раздельные, каждая сторона сверяется со своим эталоном.
"""

from __future__ import annotations

# ---------------------------------------------------------------- tray

#: Входы ``clean_domain``: хост из URL/порта/``*.``, префиксы Xray как есть.
CLEAN_DOMAIN_CASES: list = [
    "Example.COM",
    "  example.com  ",
    "*.example.com",
    "https://sub.Example.com:8443/path?q=1#frag",
    "example.com:443",
    "example.com:abc",          # не-числовой порт — остаётся в имени
    "geosite:category-ru",
    "domain:example.com",
    r"regexp:\.example\.com",
    "full:example.com",
    "keyword:exаmpле".replace("а", "a"),  # латиница в keyword:
    "",
    None,
    "  ",
    "Пример.РФ",
    "https://[bad",             # ValueError внутри urlsplit — ветка split
]

#: Входы ``normalize_user_domain``: www./IDN/префиксы.
NORMALIZE_USER_DOMAIN_CASES: list = [
    "Example.COM",
    "www.example.com",
    "https://WWW.Example.com/path",
    "*.example.com",
    "geosite:category-ads-all",
    r"regexp:\.example\.com",
    "ext:file.dat:CAT",
    "keyword:youtube",
    "пример.рф",                # IDN → punycode
    "xn--e1afmkfd.xn--p1ai",    # уже punycode
    "\U0001f600.com",           # emoji: IDN не получится — имя как есть
    "",
    None,
    "  ",
    "www.",                      # после strip www. остаётся ""
]

#: Входы ``is_valid_domain``: валидные/отказы и причины.
IS_VALID_DOMAIN_CASES: list = [
    "example.com",
    "https://example.com/path",
    "*.example.com",
    "geosite:category-ru",
    "regexp:",                   # пустой шаблон
    "geosite:",                  # пустой payload префикса
    "",
    None,
    "..example.com",
    "a..b",
    "nodot",
    "-bad.com",
    "bad-.com",
    "a" * 64 + ".com",           # метка > 63
    "x.co1",                     # TLD без букв
    "example.com." ,
    "пример.рф",                # IDN валидный
    "\U0001f600.com",           # emoji — IDN не получится
    "with space.com",
    "slash.com/path",
    "a." * 63 + "com",           # длина ~253
    "ex_ample.com",              # недопустимый символ метки (_)
    "a." * 130 + "com",          # длина > 253
]

#: Входы ``normalise_routes``: v1/v2, конфликты, мусор.
NORMALISE_ROUTES_CASES: list[tuple[str, object]] = [
    ("v1_strings", {"ads.example.com": "direct",
                    "games.example.com": "proxy"}),
    ("v2_objects", {"games.example.com": {"route": "proxy", "server": "NL"},
                    "ads.example.com": {"route": "direct", "server": "NL"}}),
    ("conflict_direct_wins", {"x.com": "proxy", "x.com2": "direct"}),
    ("conflict_same_domain", {"X.com": "proxy", "x.com": "direct"}),
    # direct ПЕРВЫМ: разные литералы одного домена после нормализации —
    # первое правило (direct) должно остаться. Литерал {"x.com": ..., "x.com":
    # ...} бессмыслен: словарь сворачивается до одного ключа (F601 ruff).
    ("conflict_direct_first", {"x.com": "direct", "X.com": "proxy"}),
    ("unknown_route_skipped", {"x.com": "weird"}),
    ("object_without_route", {"x.com": {"server": "NL"}}),
    ("server_non_string", {"x.com": {"route": "proxy", "server": 42}}),
    ("server_empty", {"x.com": {"route": "proxy", "server": "  "}}),
    ("nested_config", {"xray_routes": {"x.com": "proxy"}}),
    ("non_dict_source", "мусор"),
    ("empty", {}),
    ("duplicate_www", {"WWW.x.com": "proxy", "x.com": "direct"}),
    ("uppercase_route", {"x.com": " PROXY "}),
]

#: Входы ``routes_payload``: обратная сторона normalise_routes.
ROUTES_PAYLOAD_CASES: list[tuple[str, dict, dict | None]] = [
    ("no_server", {"ads.example.com": "direct", "games.example.com": "proxy"},
     None),
    ("with_server", {"games.example.com": "proxy"},
     {"games.example.com": "NL"}),
    ("server_by_raw", {"GAMES.example.com": "proxy"},
     {"GAMES.example.com": " NL "}),
    ("unknown_route", {"x.com": "weird"}, None),
    ("empty_domain", {"": "direct"}, None),
    ("none_map", None, None),
]

#: Входы ``user_routes``: (direct, proxy) из cfg.
USER_ROUTES_CASES: list[tuple[str, dict]] = [
    ("v1", {"xray_routes": {"ads.example.com": "direct",
                            "games.example.com": "proxy"}}),
    ("v2", {"xray_routes": {"games.example.com": {"route": "proxy",
                                                  "server": "NL"}}}),
    ("empty_cfg", {}),
    ("none_cfg", None),
]

#: Комбинации ``decide``/``decide_route``.
DECIDE_CASES: list[tuple[bool, bool]] = [
    (True, True), (True, False), (False, True), (False, False),
]
DECIDE_ROUTE_CASES: list[tuple[bool, bool, bool]] = [
    (True, True, True), (True, True, False), (True, False, False),
    (False, True, True), (False, True, False), (False, False, True),
    (False, False, False),
]

STREAM_DOMAIN_BLOCKED = {"youtube.com", "discord.com"}
#: Входы ``_is_stream_domain``.
STREAM_DOMAIN_CASES: list[tuple[str, set]] = [
    ("youtube.com", STREAM_DOMAIN_BLOCKED),
    ("sub.youtube.com", STREAM_DOMAIN_BLOCKED),
    ("notyoutube.com", STREAM_DOMAIN_BLOCKED),
    ("youtube.com.evil.net", STREAM_DOMAIN_BLOCKED),
    ("discord.com", STREAM_DOMAIN_BLOCKED),
    ("example.com", STREAM_DOMAIN_BLOCKED),
    ("youtube.com", set()),
]

# -------------------------------------------------------------- omarchy

#: Входы ``omarchy_norm_domain`` (простой strip — URL НЕ извлекается).
OMARCHY_NORM_DOMAIN_CASES: list = [
    "Example.COM",
    "  example.com  ",
    "example.com.",
    "example.com..",
    "https://sub.example.com/path",   # omarchy не извлекает хост — как есть
    "",
    "   ",
]

#: Входы ``omarchy_valid_domain`` (строго, без починки).
OMARCHY_VALID_DOMAIN_CASES: list = [
    "example.com",
    "EXAMPLE.com",
    " example.com ",
    "example.com.",
    ".example.com",
    "..example.com",
    "a..b",
    "nodot",
    "",
    "   ",
    "x.co1",
    "a" * 64 + ".com",
    "-bad.com",
    "bad-.com",
    "пример.рф",
]

#: Входы ``parse_route_overrides`` (рантайм-форма omarchy).
PARSE_ROUTE_OVERRIDES_CASES: list[tuple[str, object]] = [
    ("short_form", {"example.com": "proxy"}),
    ("full_object", {"example.com": {"path": "direct", "reason": "причина",
                                     "ts": 12345}}),
    ("unknown_path", {"example.com": {"path": "weird"}}),
    ("non_object_entry", {"example.com": 42}),
    ("empty_key", {"": "proxy"}),
    ("ts_garbage", {"example.com": {"path": "proxy", "ts": "мусор"}}),
    ("ts_missing", {"example.com": {"path": "proxy"}}),
    ("path_case", {"example.com": {"path": " PROXY "}}),
    ("reason_missing", {"example.com": {"path": "proxy"}}),
    ("raw_not_dict", "мусор"),
    ("raw_list", [1, 2]),
    ("empty_dict", {}),
]

#: Входы ``omarchy_routing_mode``.
OMARCHY_ROUTING_MODE_CASES: list = [
    "normal",
    "all",
    "NORMAL",
    "  all  ",
    "мусор",
    None,
    "",
    42,
]

#: Входы ``omarchy_discord_via_is_vpn``.
OMARCHY_DISCORD_VIA_CASES: list = [
    "vpn",
    "zapret",
    "VPN",
    None,
    "",
    "мусор",
    42,
]
