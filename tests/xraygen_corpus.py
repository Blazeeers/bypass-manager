"""Корпус кейсов генерации конфига Xray — единый источник для теста и захвата.

Не ``test_*.py`` — pytest не собирает; импортируется ``test_xraygeneration``
и ``tools/capture_goldens_xraygeneration.py`` (единый источник входов,
иначе goldens и живое сравнение разъедутся).
"""

from __future__ import annotations


def _server(name: str = "DE", host: str = "de.example.com",
            link: str | None = None) -> dict:
    # encryption="none" — требует живое xray -test (3D): у реальных
    # vless-ссылок поле всегда есть (parse_link его проставляет).
    user = {"id": "u-" + name, "encryption": "none"}
    server = {"name": name, "host": host, "port": 443,
              "outbound": {"tag": "proxy", "protocol": "vless",
                           "settings": {"vnext": [{"address": host,
                                                   "port": 443,
                                                   "users": [user]}]}}}
    if link is not None:
        server["link"] = link
    return server


SERVER = _server()
SERVERS = [SERVER,
           _server("NL", "nl.example.com")]

CASES = [
    ("blocked_default", {}),
    ("all_mode", {"routing_mode": "all"}),
    ("tun", {"tun_enabled": True}),
    ("youtube_via_proxy", {"stream_via_proxy": True}),
    ("discord_via_vpn", {"discord_via": "vpn"}),
    ("discord_via_vpn_and_proxy_flag",
     {"discord_via": "vpn", "discord_via_proxy": True}),
    ("game_via_proxy", {"game_via_proxy": True}),
    ("stream_fallback", {"stream_fallback": True}),
    ("priority_domains", {"priority_proxy_domains": ["domain:example.com"]}),
    ("dns_hosts", {"dns_hosts": {"de.example.com": ["1.2.3.4"]}}),
    ("custom_ports", {"droute_port": 10900, "xray_stats_port": 10086}),
    ("direct_domains_audit", {"direct_domains": ["audit.example.com",
                                                 "games.example.com"]}),
    ("extra_domains", {"extra_domains": ["domain:extra.example.com"]}),
    ("user_routes_empty", {"user_routes": {}}),
    ("unknown_server_rule",
     {"user_routes": {"x.example.com": {"route": "proxy",
                                        "server": "НЕТ-ТАКОГО"}}}),
    # server_from_link — особый кейс: список серверов и правило строятся
    # в _case_inputs (сервер без готового outbound — разбор из ссылки).
    ("server_from_link", {}),
]


def case_inputs(name: str, overrides: dict) -> tuple[dict, dict]:
    """Единый источник входов кейса: ``(server, kwargs)`` для build_config."""
    server = SERVER
    kwargs = {"port": 10808, "servers": SERVERS, "current_server": server,
              "user_routes": {"ads.example.com": "direct",
                              "games.example.com": {"route": "proxy",
                                                    "server": "NL"}},
              "blocked_rule": "geosite:category-ads-all",
              "routing_mode": "blocked", "xray_stats_port": 10085}
    kwargs.update(overrides)
    if name == "server_from_link":
        # Сервер БЕЗ готового outbound в списке — _server_outbound вынужден
        # разбирать ссылку (ядро: core parse_link; tray: свой — эквивалентность
        # фазы 0). Правило указывает на этот сервер.
        # security=tcp в ссылке не бывает (у Xray security — none/tls/
        # reality; живое xray -test в 3D это подтвердил) — как в жизни.
        link_server = _server("NL2", "nl2.example.com",
                              link="vless://u@nl2.example.com:443"
                                   "?type=tcp#NL2")
        del link_server["outbound"]
        kwargs.update({"servers": [SERVER, link_server],
                       "user_routes": {"games2.example.com": {
                           "route": "proxy", "server": "NL2"}}})
    return server, kwargs
