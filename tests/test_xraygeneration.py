"""xraygeneration: живое сравнение с tray ``build_config`` (фаза 3, подшаг 3B).

Механика goldens — как в 3A (xrayconfig): ядро и вендоренный bypass-tray
вызываются на одинаковых входах, выход (конфиг + предупреждения) обязан
совпадать побайтово. Tray импортируется из apps/bypass-tray/src — его сьют
гоняется на обеих ОС, поэтому импорт работает и там, и там.

Шов 1 (D-026): ``servers`` передаётся ЯВНО — в ядре нет кэша приложения
``cached_servers()``, поэтому кейс ``servers=None`` несравним и не
покрывается; приложение передаёт свой кэш явно (фаза 3E).
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"

from bypass_manager.core.domain import xraygeneration as core_gen  # noqa: E402

pytestmark = pytest.mark.skipif(not TRAY_SRC.is_dir(),
                                reason="нет вендоренного bypass-tray")


@pytest.fixture(scope="module")
def tray_xray():
    if str(TRAY_SRC) not in sys.path:
        sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import xray
    return xray


def _server(name: str = "DE", host: str = "de.example.com",
            link: str | None = None) -> dict:
    server = {"name": name, "host": host, "port": 443,
              "outbound": {"tag": "proxy", "protocol": "vless",
                           "settings": {"vnext": [{"address": host,
                                                   "port": 443,
                                                   "users": [{"id": "u-" + name}]}]}}}
    if link is not None:
        server["link"] = link
    return server


SERVER = _server()
SERVERS = [SERVER,
           _server("NL", "nl.example.com")]


def _run(tray_xray, server: dict, **overrides) -> tuple[dict, list, dict, list]:
    kwargs = {"port": 10808, "servers": SERVERS, "current_server": server,
              "user_routes": {"ads.example.com": "direct",
                              "games.example.com": {"route": "proxy",
                                                    "server": "NL"}},
              "blocked_rule": "geosite:category-ads-all",
              "routing_mode": "blocked", "xray_stats_port": 10085}
    kwargs.update(overrides)
    tray_out = tray_xray.build_config(server, **kwargs)
    core_out = core_gen.build_config(server, **kwargs)
    return (dict(tray_out), list(tray_out.warnings),
            dict(core_out), list(core_out.warnings))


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
    # в тесте (сервер без готового outbound — разбор из ссылки).
    ("server_from_link", {}),
]


@pytest.mark.parametrize("name,overrides", CASES,
                         ids=[name for name, _ in CASES])
def test_build_config_matches_tray(tray_xray, name: str, overrides: dict) -> None:
    server = SERVER
    if name == "server_from_link":
        # Сервер БЕЗ готового outbound в списке — _server_outbound вынужден
        # разбирать ссылку (ядро: core parse_link; tray: свой — эквивалентность
        # фазы 0). Правило указывает на этот сервер.
        link_server = _server("NL2", "nl2.example.com",
                              link="vless://u@nl2.example.com:443"
                                   "?type=tcp&security=tcp#NL2")
        del link_server["outbound"]
        overrides = {"servers": [SERVER, link_server],
                     "user_routes": {"games2.example.com": {
                         "route": "proxy", "server": "NL2"}}}
    tray_cfg, tray_warnings, core_cfg, core_warnings = _run(
        tray_xray, server, **overrides)
    assert core_cfg == tray_cfg, name
    assert core_warnings == tray_warnings, name
    if name == "server_from_link":
        # отдельный outbound из разобранной ссылки действительно появился
        extra = [out for out in core_cfg["outbounds"]
                 if out.get("tag", "").startswith("proxy-nl2-")]
        assert len(extra) == 1, core_cfg["outbounds"]


def test_rules_order_telegram_above_ru(tray_xray) -> None:
    # geoip:telegram обязана стоять выше geoip:ru (часть подсетей Telegram
    # — российские) — проверяем прямо в выводе, а не только равенством.
    _, _, core_cfg, _ = _run(tray_xray, SERVER)
    rules = core_cfg["routing"]["rules"]
    telegram_idx = next(i for i, rule in enumerate(rules)
                        if rule.get("ip") == ["geoip:telegram"])
    ru_idx = next(i for i, rule in enumerate(rules)
                  if "geoip:ru" in (rule.get("ip") or []))
    assert telegram_idx < ru_idx


def test_servers_none_seam_graceful() -> None:
    # Шов 1 (D-026): в ядре нет кэша приложения — servers=None означает
    # пустой список; правило с именованным сервером честно откатывается
    # на текущий с предупреждением, конфиг собирается.
    server = {"name": "DE", "host": "de.example.com", "port": 443,
              "outbound": {"tag": "proxy", "protocol": "vless",
                           "settings": {}}}
    out = core_gen.build_config(
        server, port=10808,
        user_routes={"x.example.com": {"route": "proxy", "server": "NL"}})
    assert out["outbounds"][0]["tag"] == "direct"
    assert len(out.warnings) == 1
    assert "не найден" in out.warnings[0]


def test_first_outbound_is_default_route(tray_xray) -> None:
    # blocked: первым outbound идёт direct; all: proxy (catch-all правила нет).
    _, _, blocked_cfg, _ = _run(tray_xray, SERVER)
    assert blocked_cfg["outbounds"][0]["tag"] == "direct"
    _, _, all_cfg, _ = _run(tray_xray, SERVER, routing_mode="all")
    assert all_cfg["outbounds"][0]["tag"] == "proxy"
