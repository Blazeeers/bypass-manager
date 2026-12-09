"""Сетевая карта: путь YouTube/Discord/Telegram/заблокированных и маршрутов."""

from __future__ import annotations

import pytest

from omavpn_core.netmap import build_map, entry_path


def _state(**extra) -> dict:
    state = {
        "vpn": {"state": "on", "tun_iface": "omavpn0", "node_name": "nl-2"},
        "zapret": {"active": True, "strategy": "11"},
        "tgwsproxy": {"running": True},
        "refilter": {"enabled": True, "loaded": True},
        "routes": {"entries": [], "overrides": [], "youtube_path": {}, "telegram_path": {}},
        "direct": {},
    }
    state.update(extra)
    return state


def _target(result: dict, target_id: str) -> dict:
    return next(item for item in result["targets"] if item["id"] == target_id)


def test_nodes_and_edges_shape():
    result = build_map(_state(), {"youtube_via_vpn": True})

    ids = [node["id"] for node in result["nodes"]]
    assert ids == ["wan", "tun", "direct", "dpi", "vpn"]
    assert {"from": "tun", "to": "vpn"} in result["edges"]
    assert result["vpn_on"] is True
    assert result["zapret_active"] is True


def test_youtube_via_vpn_true_goes_to_vpn():
    result = build_map(_state(), {"youtube_via_vpn": True})

    assert _target(result, "youtube")["path"] == "vpn"


def test_youtube_without_vpn_uses_dpi_when_zapret_alive():
    state = _state()
    state["routes"]["youtube_path"] = {"path": "direct", "reason": "обход работает"}

    result = build_map(state, {"youtube_via_vpn": False})

    assert _target(result, "youtube")["path"] == "dpi"


def test_youtube_without_vpn_and_zapret_down_goes_direct():
    state = _state(zapret={"active": False, "strategy": ""})
    state["routes"]["youtube_path"] = {"path": "direct"}

    result = build_map(state, {"youtube_via_vpn": False})

    assert _target(result, "youtube")["path"] == "direct"


def test_discord_via_zapret_is_dpi():
    result = build_map(_state(), {"youtube_via_vpn": True, "discord_via": "zapret"})

    assert _target(result, "discord")["path"] == "dpi"


def test_discord_via_vpn_is_vpn():
    result = build_map(_state(), {"youtube_via_vpn": True, "discord_via": "vpn"})

    assert _target(result, "discord")["path"] == "vpn"


def test_blocked_goes_vpn_when_zapret_and_vpn_on():
    """Re:filter маршрутизирует заблокированные через VPN, а не через DPI."""
    result = build_map(_state(), {"youtube_via_vpn": True})

    blocked = _target(result, "blocked")
    assert blocked["intended"] == "vpn"
    assert blocked["path"] == "vpn"


def test_blocked_goes_vpn_when_zapret_off():
    state = _state(zapret={"active": False, "strategy": ""})

    result = build_map(state, {"youtube_via_vpn": True})

    assert _target(result, "blocked")["path"] == "vpn"


def test_blocked_without_refilter_is_direct():
    state = _state(refilter={"enabled": False, "loaded": False})

    result = build_map(state, {"youtube_via_vpn": True})

    assert _target(result, "blocked")["path"] == "direct"


def test_direct_domain_from_routes_stays_direct():
    state = _state(
        routes={
            "entries": [
                {"domain": "webdav.yandex.ru", "path": "direct", "source": "override"},
                {"domain": "example.com", "path": "proxy", "source": "override"},
            ],
            "overrides": [],
            "youtube_path": {},
            "telegram_path": {},
        }
    )

    result = build_map(state, {"youtube_via_vpn": True})

    assert result["paths"]["webdav.yandex.ru"]["path"] == "direct"
    # webdav.yandex.ru — категория «Яндекс» (домен в её списке, не отдельный target).
    assert _target(result, "svc:yandex")["path"] == "direct"
    assert "webdav.yandex.ru" in _target(result, "svc:yandex")["domains"]
    assert result["paths"]["example.com"]["path"] == "vpn"


def test_telegram_proxy_goes_to_vpn():
    state = _state()
    state["routes"]["telegram_path"] = {"setting": "auto", "now": "proxy"}

    result = build_map(state, {"youtube_via_vpn": True})

    assert _target(result, "telegram")["path"] == "vpn"


def test_entry_path_normalizes_cli_values():
    assert entry_path("proxy") == "vpn"
    assert entry_path("direct") == "direct"
    assert entry_path("zapret") == "dpi"
    assert entry_path("") == "direct"
    assert entry_path(None) == "direct"


# --- telegram_via: фактический клиентский путь (аддитивно к path) ---------

@pytest.mark.parametrize("client, via", [
    ("tgws", "tgws"),
    ("socks5", "vpn"),
    ("direct", "direct"),
    # Пусто и незнакомое значение — не догадка: «unknown».
    ("", "unknown"),
    ("weird", "unknown"),
])
def test_telegram_via_follows_client(client, via):
    state = _state()
    state["routes"]["telegram_path"] = {"client": client, "source": "socks5"}

    result = build_map(state, {"youtube_via_vpn": True})

    assert result["telegram_via"] == via


def test_telegram_via_unknown_without_snapshot_path():
    result = build_map(_state(), {})

    assert result["telegram_via"] == "unknown"
    assert result["telegram_reason"] == ""


def test_telegram_via_does_not_change_path():
    """Новые поля не переигрывают существующий путь Telegram."""
    state = _state()
    state["routes"]["telegram_path"] = {"setting": "auto", "now": "proxy",
                                        "client": "socks5", "source": "socks5"}

    result = build_map(state, {"youtube_via_vpn": True})

    assert _target(result, "telegram")["path"] == "vpn"
    assert result["telegram_via"] == "vpn"


def test_telegram_via_falls_back_to_direct_copy():
    """При ручном снапшоте путь бывает только в direct.telegram."""
    state = _state(direct={"telegram": {"client": "tgws", "source": "tgws"}})

    result = build_map(state, {})

    assert result["telegram_via"] == "tgws"
    assert result["telegram_reason"] == "tgws"


def test_telegram_reason_prefers_bridge_probe():
    state = _state(tgwsproxy={"running": True, "working": None,
                              "reason": "прямой Telegram недоступен"})
    state["routes"]["telegram_path"] = {"client": "tgws", "source": "tgws"}

    result = build_map(state, {})

    assert result["telegram_reason"] == "прямой Telegram недоступен"


def test_telegram_reason_falls_back_to_source():
    state = _state(tgwsproxy={"running": False})
    state["routes"]["telegram_path"] = {"client": "direct", "source": "override"}

    result = build_map(state, {})

    assert result["telegram_via"] == "direct"
    assert result["telegram_reason"] == "override"


def test_active_profiles_listed_and_domains_not_duplicated():
    state = _state()
    state["routes"]["entries"] = [
        {"domain": "twitch.tv", "path": "proxy", "reason": "profile:twitch"},
        {"domain": "ttvnw.net", "path": "proxy", "reason": "profile:twitch"},
        {"domain": "rtmp.example.ru", "path": "direct", "reason": "profile:obs"},
    ]
    settings = {
        "youtube_via_vpn": False,
        "discord_via": "zapret",
        "profiles": [
            {"id": "twitch", "name": "Twitch-стрим", "kind": "site",
             "path": "proxy", "enabled": True},
            {"id": "obs", "name": "Мой OBS", "kind": "site",
             "path": "direct", "enabled": True},
            {"id": "off", "name": "Выключен", "kind": "site",
             "path": "direct", "enabled": False},
        ],
    }
    result = build_map(state, settings)

    profiles = {item["id"]: item for item in result["profiles"]}
    assert set(profiles) == {"twitch", "obs"}
    assert profiles["twitch"]["path"] == "vpn"
    assert profiles["twitch"]["count"] == 2
    assert profiles["obs"]["path"] == "direct"
    # Домены активных профилей не дублируются как отдельные маршруты.
    target_ids = [item["id"] for item in result["targets"]]
    assert "route:twitch.tv" not in target_ids
    assert "route:rtmp.example.ru" not in target_ids


def _state_vpn_off(**extra) -> dict:
    state = _state(**extra)
    state["vpn"] = {"state": "off", "tun_iface": "omavpn0", "node_name": ""}
    return state


def test_youtube_falls_back_to_dpi_when_vpn_off_and_zapret_on():
    result = build_map(_state_vpn_off(), {"youtube_via_vpn": True})
    yt = _target(result, "youtube")
    assert yt["intended"] == "vpn"
    assert yt["path"] == "dpi"


def test_youtube_falls_back_to_direct_when_vpn_and_zapret_off():
    state = _state_vpn_off(zapret={"active": False, "strategy": ""})
    yt = _target(build_map(state, {"youtube_via_vpn": True}), "youtube")
    assert yt["path"] == "direct"


def test_blocked_direct_when_vpn_off_even_with_zapret():
    """Zapret активен, но заблокированные идут через Re:filter: без VPN — напрямую."""
    blocked = _target(build_map(_state_vpn_off(), {}), "blocked")
    assert blocked["intended"] == "vpn"
    assert blocked["path"] == "direct"


def test_blocked_direct_when_vpn_and_zapret_off():
    state = _state_vpn_off(zapret={"active": False, "strategy": ""})
    assert _target(build_map(state, {}), "blocked")["path"] == "direct"


def test_discord_falls_back_to_vpn_when_zapret_off():
    state = _state(zapret={"active": False, "strategy": ""})
    discord = _target(build_map(state, {"discord_via": "zapret"}), "discord")
    assert discord["intended"] == "dpi"
    assert discord["path"] == "vpn"


def test_discord_falls_back_to_direct_when_zapret_and_vpn_off():
    state = _state_vpn_off(zapret={"active": False, "strategy": ""})
    discord = _target(build_map(state, {"discord_via": "zapret"}), "discord")
    assert discord["path"] == "direct"


def test_profile_proxy_falls_back_when_vpn_off():
    state = _state_vpn_off()
    state["routes"]["entries"] = [
        {"domain": "twitch.tv", "path": "proxy", "reason": "profile:twitch"},
    ]
    settings = {
        "profiles": [
            {"id": "twitch", "name": "Twitch", "kind": "site",
             "path": "proxy", "enabled": True},
        ],
    }
    result = build_map(state, settings)
    prof = next(p for p in result["profiles"] if p["id"] == "twitch")
    assert prof["intended"] == "vpn"
    assert prof["path"] == "dpi"


def test_telegram_prefers_dpi_when_tgws_off():
    state = _state()
    state["tgwsproxy"] = {"running": False}
    state["routes"]["telegram_path"] = {"now": "direct", "reason": "tg-ws"}
    tg = _target(build_map(state, {}), "telegram")
    assert tg["path"] == "dpi"


def test_telegram_goes_vpn_when_tgws_and_zapret_off():
    state = _state(zapret={"active": False, "strategy": ""})
    state["tgwsproxy"] = {"running": False}
    state["routes"]["telegram_path"] = {"now": "direct", "reason": "tg-ws"}
    tg = _target(build_map(state, {}), "telegram")
    assert tg["path"] == "vpn"


def test_telegram_stays_direct_when_tgws_on():
    state = _state()
    state["routes"]["telegram_path"] = {"now": "direct", "reason": "tg-ws"}
    tg = _target(build_map(state, {}), "telegram")
    assert tg["path"] == "direct"


def test_telegram_falls_back_to_tgws_not_dpi_when_vpn_off():
    """VPN выключен, но жив tg-ws: мост важнее обхода DPI."""
    state = _state_vpn_off()
    state["routes"]["telegram_path"] = {"now": "proxy", "setting": "proxy"}

    tg = _target(build_map(state, {}), "telegram")

    assert tg["intended"] == "vpn"
    assert tg["path"] == "direct"


def test_telegram_uses_dpi_when_vpn_and_tgws_off():
    state = _state_vpn_off()
    state["tgwsproxy"] = {"running": False}
    state["routes"]["telegram_path"] = {"now": "proxy", "setting": "proxy"}

    tg = _target(build_map(state, {}), "telegram")

    assert tg["path"] == "dpi"


def test_routing_mode_all_forces_vpn_targets():
    state = _state(zapret={"active": False, "strategy": ""})
    settings = {
        "routing_mode": "all",
        "youtube_via_vpn": False,
        "discord_via": "zapret",
    }
    result = build_map(state, settings)

    for target_id in ("youtube", "discord", "blocked", "telegram"):
        item = _target(result, target_id)
        assert item["intended"] == "vpn", target_id
        assert item["path"] == "vpn", target_id


def test_routing_mode_all_with_vpn_off_keeps_reserve():
    state = _state_vpn_off(zapret={"active": False, "strategy": ""})
    settings = {"routing_mode": "all", "youtube_via_vpn": False}

    result = build_map(state, settings)

    assert _target(result, "youtube")["path"] == "direct"


# --- категории адресатов ------------------------------------------------
_YT_DOMAINS = [
    "googlevideo.com", "youtu.be", "youtube-nocookie.com", "youtube.com",
    "youtube.googleapis.com", "youtubeeducation.com", "youtubegaming.com",
    "youtubei.googleapis.com", "youtubekids.com", "youtubemusic.com",
    "ytimg.com", "ytstatic.com",
]
_YA_DOMAINS = [
    "webdav.yandex.ru", "ya.ru", "yandex-team.ru", "yandex.com",
    "yandex.net", "yandex.ru", "yastatic.net",
]


def _routes(*pairs) -> dict:
    return {
        "entries": [{"domain": d, "path": p, "reason": "маршрут"} for d, p in pairs],
        "overrides": [],
        "youtube_path": {},
        "telegram_path": {},
    }


def test_youtube_domains_grouped_into_single_target():
    state = _state(routes=_routes(*[(d, "proxy") for d in _YT_DOMAINS]))
    result = build_map(state, {"youtube_via_vpn": True})

    yt = _target(result, "youtube")
    assert yt["label"] == "YouTube"
    assert yt["path"] == "vpn"
    assert yt["count"] == len(_YT_DOMAINS)
    assert yt["domains"] == _YT_DOMAINS
    # Категория одна: ни route-таргетов, ни второго «YouTube».
    assert [t["id"] for t in result["targets"]].count("youtube") == 1
    assert not [t for t in result["targets"] if t["id"].startswith("route:")]


def test_yandex_domains_grouped_into_single_target():
    state = _state(routes=_routes(*[(d, "direct") for d in _YA_DOMAINS]))
    result = build_map(state, {"youtube_via_vpn": True})

    ya = _target(result, "svc:yandex")
    assert ya["label"] == "Яндекс"
    assert ya["path"] == "direct"
    assert ya["count"] == len(_YA_DOMAINS)
    assert ya["domains"] == _YA_DOMAINS
    assert [t["id"] for t in result["targets"]].count("svc:yandex") == 1


def test_deepseek_tailscale_max_are_categories():
    state = _state(
        routes=_routes(
            ("deepseek.ai", "direct"),
            ("deepseek.com", "direct"),
            ("tailscale.com", "direct"),
            ("tailscale.io", "direct"),
            ("ts.net", "direct"),
            ("max.ru", "direct"),
        )
    )
    result = build_map(state, {"youtube_via_vpn": True})

    assert _target(result, "svc:deepseek")["count"] == 2
    assert _target(result, "svc:deepseek")["label"] == "DeepSeek"
    assert _target(result, "svc:tailscale")["count"] == 3
    assert _target(result, "svc:tailscale")["label"] == "Tailscale"
    assert _target(result, "svc:max")["domains"] == ["max.ru"]
    assert _target(result, "svc:max")["label"] == "MAX"


def test_same_path_domains_share_one_category_target():
    state = _state(
        routes=_routes(
            ("yandex.ru", "direct"),
            ("yandex.net", "direct"),
            ("deepseek.com", "direct"),
        )
    )
    result = build_map(state, {"youtube_via_vpn": True})

    by_cat = [t for t in result["targets"] if t["id"] in ("svc:yandex", "svc:deepseek")]
    assert len(by_cat) == 2
    assert result["paths"]["yandex.ru"]["path"] == "direct"
    assert result["paths"]["yandex.net"]["path"] == "direct"


def test_category_does_not_spread_across_paths():
    """Домены одной категории с разными путями — отдельные таргеты по веткам."""
    state = _state(
        routes=_routes(
            ("yandex.ru", "direct"),
            ("yandex-team.ru", "proxy"),
        )
    )
    result = build_map(state, {"youtube_via_vpn": True})

    ya = [t for t in result["targets"] if t["id"] == "svc:yandex"]
    assert sorted(t["path"] for t in ya) == ["direct", "vpn"]
    for item in ya:
        assert item["count"] == len(item["domains"]) == 1


def test_unknown_domain_is_its_own_category():
    state = _state(routes=_routes(("example.com", "direct")))
    result = build_map(state, {"youtube_via_vpn": True})

    item = _target(result, "dom:example.com")
    assert item["label"] == "example.com"
    assert item["domains"] == ["example.com"]
    assert item["count"] == 1


def test_domain_classification_ignores_case():
    from omavpn_core.netmap import classify_domain

    assert classify_domain("YOUTU.BE") == ("svc:youtube", "YouTube")
    assert classify_domain("WWW.Yandex.RU") == ("svc:yandex", "Яндекс")
    assert classify_domain("Chat.DeepSeek.com") == ("svc:deepseek", "DeepSeek")
    assert classify_domain("login.tailscale.com") == ("svc:tailscale", "Tailscale")
    assert classify_domain("max.ru") == ("svc:max", "MAX")
    # Неизвестный домен группируется по eTLD+1, а не по полному имени.
    assert classify_domain("vendor.example.org") == ("dom:example.org", "example.org")
    assert classify_domain("API.SteamPowered.COM") == ("svc:steam", "Steam")
    assert classify_domain("cdn.discordapp.com") == ("svc:discord", "Discord")


def test_registrable_domain_etld_plus_one():
    from omavpn_core.netmap import registrable_domain

    assert registrable_domain("api.steampowered.com") == "steampowered.com"
    assert registrable_domain("a.b.example.com") == "example.com"
    assert registrable_domain("shop.example.co.uk") == "example.co.uk"
    assert registrable_domain("example.com.") == "example.com"
    assert registrable_domain("localhost") == "localhost"
    # IP-адрес — не домен: не режем последние две метки.
    assert registrable_domain("203.0.113.7") == "203.0.113.7"
    assert registrable_domain("") == ""


def test_steam_domains_are_one_service_row():
    """Десяток доменов Steam — одна строка «Steam» со счётчиком."""
    domains = [
        "steampowered.com",
        "api.steampowered.com",
        "steamcommunity.com",
        "steamstatic.com",
        "steamusercontent.com",
        "steamcdn-a.akamaihd.net",
    ]
    state = _state(routes=_routes(*[(d, "direct") for d in domains]))
    result = build_map(state, {"youtube_via_vpn": True})

    steam = [t for t in result["targets"] if t["id"] == "svc:steam"]
    assert len(steam) == 1
    assert steam[0]["label"] == "Steam"
    assert steam[0]["path"] == "direct"
    assert steam[0]["count"] == len(domains)
    assert steam[0]["domains"] == domains


def test_service_brands_from_profiles_grouped():
    from omavpn_core.netmap import classify_domain

    assert classify_domain("epicgames.dev") == ("svc:epic", "Epic Games")
    assert classify_domain("fortnite.com") == ("svc:epic", "Epic Games")
    assert classify_domain("origin.com") == ("svc:ea", "EA")
    assert classify_domain("ubi.com") == ("svc:ubisoft", "Ubisoft")
    assert classify_domain("battle.net") == ("svc:battlenet", "Battle.net")
    assert classify_domain("leagueoflegends.com") == ("svc:riot", "Riot Games")
    assert classify_domain("xboxlive.com") == ("svc:xbox", "Xbox")
    assert classify_domain("jtvnw.net") == ("svc:twitch", "Twitch")


def test_single_unknown_subdomain_keeps_full_label():
    """Одиночный домен — та же строка, что и раньше, без обрезки до eTLD+1."""
    state = _state(routes=_routes(("api.example.com", "direct")))
    result = build_map(state, {"youtube_via_vpn": True})

    item = _target(result, "dom:example.com")
    assert item["label"] == "api.example.com"
    assert item["domains"] == ["api.example.com"]
    assert item["count"] == 1


def test_subdomains_share_registrable_group_order_stable():
    domains = ["b.example.com", "a.example.com", "cdn.example.com"]
    state = _state(routes=_routes(*[(d, "direct") for d in domains]))
    result = build_map(state, {"youtube_via_vpn": True})

    item = _target(result, "dom:example.com")
    assert item["label"] == "example.com"
    assert item["domains"] == domains  # порядок первого появления
    assert item["count"] == 3


def test_profile_services_grouped_and_order_stable():
    from omavpn_core.netmap import group_services

    services = group_services(
        [
            "steampowered.com",
            "twitch.tv",
            "steamcommunity.com",
            "api.example.com",
            "example.com",
            "ttvnw.net",
        ]
    )

    assert [s["id"] for s in services] == ["svc:steam", "svc:twitch", "dom:example.com"]
    assert [s["label"] for s in services] == ["Steam", "Twitch", "example.com"]
    assert services[0]["domains"] == ["steampowered.com", "steamcommunity.com"]
    assert services[2]["count"] == 2
    # Повторный вызов на тех же данных даёт тот же порядок.
    assert group_services(["steampowered.com", "twitch.tv"]) == [
        {"id": "svc:steam", "label": "Steam", "count": 1, "domains": ["steampowered.com"]},
        {"id": "svc:twitch", "label": "Twitch", "count": 1, "domains": ["twitch.tv"]},
    ]


def test_profile_services_attached_to_netmap_profiles():
    state = _state()
    state["routes"]["entries"] = [
        {"domain": "steampowered.com", "path": "direct", "reason": "profile:steam-remoteplay"},
        {"domain": "steamcommunity.com", "path": "direct", "reason": "profile:steam-remoteplay"},
        {"domain": "steamusercontent.com", "path": "direct", "reason": "profile:steam-remoteplay"},
    ]
    settings = {
        "youtube_via_vpn": False,
        "profiles": [
            {"id": "steam-remoteplay", "name": "Steam Remote Play", "kind": "stream",
             "path": "direct", "enabled": True},
        ],
    }

    result = build_map(state, settings)

    profile = result["profiles"][0]
    assert profile["count"] == 3
    assert profile["services"] == [
        {
            "id": "svc:steam",
            "label": "Steam",
            "count": 3,
            "domains": ["steampowered.com", "steamcommunity.com", "steamusercontent.com"],
        }
    ]


def test_leaf_targets_have_empty_domains():
    result = build_map(_state(), {"youtube_via_vpn": True})

    for target_id in ("discord", "telegram", "blocked"):
        item = _target(result, target_id)
        assert item["domains"] == []
        assert item["count"] == 0


def test_no_duplicate_youtube_with_named_target():
    """Именованный YouTube и его route-домены — один target, а не два."""
    state = _state(zapret={"active": False, "strategy": ""})
    state["routes"]["entries"] = [
        {"domain": "youtube.com", "path": "proxy", "reason": "маршрут"},
        {"domain": "youtu.be", "path": "proxy", "reason": "маршрут"},
    ]

    result = build_map(state, {"youtube_via_vpn": True})

    yt = [t for t in result["targets"] if t["id"] == "youtube"]
    assert len(yt) == 1
    assert yt[0]["path"] == "vpn"
    assert yt[0]["count"] == 2
    assert yt[0]["domains"] == ["youtube.com", "youtu.be"]


def test_normalize_host_strips_port_and_case():
    from omavpn_core.netmap import normalize_host

    assert normalize_host("  SteamPowered.COM:443  ") == "steampowered.com"
    assert normalize_host("steampowered.com") == "steampowered.com"
    assert normalize_host("203.0.113.7:8080") == "203.0.113.7"
    assert normalize_host("[2001:db8::1]:8080") == "2001:db8::1"
    assert normalize_host("[2001:db8::1]") == "2001:db8::1"
    assert normalize_host("2001:db8::1") == "2001:db8::1"
    assert normalize_host("example.com.") == "example.com"


def test_normalize_host_discards_empty_and_broken():
    from omavpn_core.netmap import normalize_host

    for broken in ("", "   ", ".", "http://example.com", "host:abc", "host:", "[]",
                   "[2001:db8::1]8080", "999.1.1.1", "a..example.com"):
        assert normalize_host(broken) == "", broken


def test_port_does_not_split_service_or_ip():
    from omavpn_core.netmap import classify_domain, registrable_domain

    # Порт не мешает узнать сервис Steam и не режет IP по точкам.
    assert classify_domain("steampowered.com:443") == ("svc:steam", "Steam")
    assert classify_domain("203.0.113.7:8080") == ("dom:203.0.113.7", "203.0.113.7")
    assert registrable_domain("203.0.113.7:8080") == "203.0.113.7"
    assert registrable_domain("[2001:db8::1]:8080") == "2001:db8::1"


def test_route_with_port_joins_steam_group():
    state = _state(routes=_routes(
        ("steampowered.com:443", "direct"),
        ("SteamCommunity.COM:443", "direct"),
    ))
    result = build_map(state, {"youtube_via_vpn": True})

    steam = _target(result, "svc:steam")
    assert steam["count"] == 2
    # Показываем исходное имя, дедуп — по нормализованному ключу.
    assert steam["domains"] == ["steampowered.com", "SteamCommunity.COM"]
    # Порт не теряется в ключах paths.
    assert result["paths"]["steampowered.com:443"]["path"] == "direct"
    assert result["paths"]["steamcommunity.com:443"]["path"] == "direct"


def test_dedup_is_case_insensitive_and_port_insensitive():
    state = _state(routes=_routes(
        ("Example.com", "direct"),
        ("example.COM", "direct"),
        ("example.com:443", "direct"),
    ))
    result = build_map(state, {"youtube_via_vpn": True})

    item = _target(result, "dom:example.com")
    # Три записи схлопнулись в один домен; в показе — имя первого входа.
    assert item["domains"] == ["Example.com"]
    assert item["count"] == 1
    assert [t["id"] for t in result["targets"]].count("dom:example.com") == 1
    # Разные порты не склеиваются в paths, беспортовый — отдельный ключ.
    assert set(result["paths"]) == {"example.com", "example.com:443"}


def test_profile_dedup_case_and_port():
    state = _state()
    state["routes"]["entries"] = [
        {"domain": "SteamPowered.com:443", "path": "direct", "reason": "profile:steam-remoteplay"},
        {"domain": "steampowered.com", "path": "direct", "reason": "profile:steam-remoteplay"},
        {"domain": "SteamCommunity.COM", "path": "direct", "reason": "profile:steam-remoteplay"},
    ]
    settings = {
        "youtube_via_vpn": False,
        "profiles": [
            {"id": "steam-remoteplay", "name": "Steam Remote Play", "kind": "stream",
             "path": "direct", "enabled": True},
        ],
    }

    result = build_map(state, settings)

    profile = result["profiles"][0]
    assert profile["domains"] == ["SteamPowered.com", "SteamCommunity.COM"]
    assert profile["count"] == 2
    assert profile["services"][0]["id"] == "svc:steam"
    assert profile["services"][0]["count"] == 2


def test_service_and_domain_id_spaces_are_separate():
    from omavpn_core.netmap import classify_domain

    # Домен с именем «steam» — не сервис Steam: разные пространства id.
    assert classify_domain("steam") == ("dom:steam", "steam")
    assert classify_domain("steampowered.com") == ("svc:steam", "Steam")

    state = _state(routes=_routes(("steam", "direct"), ("steampowered.com", "direct")))
    result = build_map(state, {"youtube_via_vpn": True})

    ids = [t["id"] for t in result["targets"]]
    assert "dom:steam" in ids and "svc:steam" in ids
    assert _target(result, "dom:steam")["label"] == "steam"
    assert _target(result, "dom:steam")["count"] == 1
    assert _target(result, "svc:steam")["count"] == 1


def test_ipv6_route_is_not_cut_and_stays_alone():
    state = _state(routes=_routes(("[2001:db8::1]:8443", "direct")))
    result = build_map(state, {"youtube_via_vpn": True})

    # id IPv6 — в скобках: читаемый ключ раскрытия, без «dom:::».
    item = _target(result, "dom:[2001:db8::1]")
    assert item["label"] == "[2001:db8::1]"
    assert item["domains"] == ["[2001:db8::1]"]
    assert result["paths"]["[2001:db8::1]:8443"]["path"] == "direct"


def test_idn_domain_is_kept_and_displayed_as_entered():
    from omavpn_core.netmap import classify_domain, normalize_host

    # Классификация — по нижнему регистру, без выброса кириллицы.
    assert normalize_host("Пример.РФ") == "пример.рф"
    assert classify_domain("Пример.РФ") == ("dom:пример.рф", "пример.рф")

    state = _state(routes=_routes(("Пример.РФ", "direct")))
    result = build_map(state, {"youtube_via_vpn": True})

    item = _target(result, "dom:пример.рф")
    assert item["label"] == "Пример.РФ"
    assert item["domains"] == ["Пример.РФ"]
    assert item["count"] == 1
    assert result["paths"]["пример.рф"]["path"] == "direct"


def test_idn_in_profile_services_keeps_display_name():
    from omavpn_core.netmap import group_services

    services = group_services(["Пример.РФ", "пример.рф", "api.Пример.РФ"])
    assert len(services) == 1
    assert services[0]["id"] == "dom:пример.рф"
    assert services[0]["domains"] == ["Пример.РФ", "api.Пример.РФ"]


def test_ipv6_loopback_id_is_readable():
    from omavpn_core.netmap import classify_domain

    assert classify_domain("::1") == ("dom:[::1]", "::1")
    assert classify_domain("[::1]:8080") == ("dom:[::1]", "::1")


def test_ports_stay_separate_in_paths():
    state = _state(routes=_routes(
        ("example.com:443", "direct"),
        ("example.com:8080", "proxy"),
        ("example.com", "proxy"),
        ("[2001:db8::1]:8443", "direct"),
    ))
    result = build_map(state, {"youtube_via_vpn": True})

    assert set(result["paths"]) == {
        "example.com:443",
        "example.com:8080",
        "example.com",
        "[2001:db8::1]:8443",
    }
    assert result["paths"]["example.com:443"]["path"] == "direct"
    assert result["paths"]["example.com:8080"]["path"] == "vpn"
    # Один хост — одна строка группы, порты живут только в paths.
    assert _target(result, "dom:example.com")["count"] == 1


def _steam_hosts() -> list[str]:
    """Домены из шаблонов Steam + реальные CDN-хосты Remote Play/загрузок."""
    from omavpn_core import profiles

    hosts: list[str] = []
    for template_id in ("steam-remoteplay", "steam-downloads"):
        item = profiles.template(template_id)
        assert item is not None
        hosts.extend(item["domains"])
    hosts.extend(
        [
            "steamcommunity-a.akamaihd.net",
            "shared.akamai.steamstatic.com",
            "steam-chat.com",
            "steampipe.steamcontent.com",
        ]
    )
    return hosts


def test_steam_cdn_hosts_all_group_into_one_row():
    from omavpn_core.netmap import classify_domain

    hosts = _steam_hosts()
    for host in hosts:
        assert classify_domain(host) == ("svc:steam", "Steam"), host

    state = _state(routes=_routes(*[(host, "direct") for host in hosts]))
    result = build_map(state, {"youtube_via_vpn": True})

    steam = [t for t in result["targets"] if t["id"] == "svc:steam"]
    assert len(steam) == 1
    assert steam[0]["label"] == "Steam"
    assert steam[0]["count"] == len(hosts)
    # Порядок — как в профилях/наборе, без сортировки.
    assert steam[0]["domains"] == hosts


def test_foreign_akamaihd_domain_is_not_steam():
    from omavpn_core.netmap import classify_domain

    # Весь akamaihd.net не забираем: чужие CDN остаются своими.
    assert classify_domain("eaassets-a.akamaihd.net") == ("dom:akamaihd.net", "akamaihd.net")
    assert classify_domain("chat.example.com") == ("dom:example.com", "example.com")

    state = _state(routes=_routes(
        ("eaassets-a.akamaihd.net", "direct"),
        ("steamcommunity-a.akamaihd.net", "direct"),
    ))
    result = build_map(state, {"youtube_via_vpn": True})

    steam = _target(result, "svc:steam")
    assert steam["domains"] == ["steamcommunity-a.akamaihd.net"]
    assert _target(result, "dom:akamaihd.net")["label"] == "eaassets-a.akamaihd.net"
