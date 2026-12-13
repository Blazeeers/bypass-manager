"""Маршрутная доменная логика ядра (фаза 4, подшаг 4B, D-031).

Три слоя сверки (паттерн 3C):
1. замороженные goldens (``tests/goldens/routes_corpus.json`` — захват
   ``tools/capture_goldens_routes.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными источниками (tray routes — импортом;
   omavpn-атомы — SourceFileLoader; ImportError → skip, правило CI
   windows);
3. юниты слияния: документированные расхождения сторон (D-031) и
   замена копий в ``xraygeneration``.
"""

from __future__ import annotations

import importlib.util
import json
import sys
import tempfile
from importlib.machinery import SourceFileLoader
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import routes_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import config as core_config  # noqa: E402
from bypass_manager.core.domain import routes as core_routes  # noqa: E402
from bypass_manager.core.domain import xraygeneration  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "routes_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["tray"]["clean_domain"],
                         ids=[str(item["input"]) for item
                             in GOLDEN["tray"]["clean_domain"]])
def test_golden_clean_domain(case) -> None:
    assert core_routes.clean_domain(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["normalize_user_domain"],
                         ids=[str(item["input"]) for item
                             in GOLDEN["tray"]["normalize_user_domain"]])
def test_golden_normalize_user_domain(case) -> None:
    assert core_routes.normalize_user_domain(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["is_valid_domain"],
                         ids=[str(item["input"]) for item
                             in GOLDEN["tray"]["is_valid_domain"]])
def test_golden_is_valid_domain(case) -> None:
    assert list(core_routes.is_valid_domain(case["input"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["normalise_routes"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["normalise_routes"]])
def test_golden_normalise_routes(case) -> None:
    assert core_routes.normalise_routes(case["source"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["routes_payload"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["routes_payload"]])
def test_golden_routes_payload(case) -> None:
    assert core_routes.routes_payload(case["routes_map"],
                                      case["servers"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["user_routes"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["user_routes"]])
def test_golden_user_routes(case) -> None:
    direct, proxy = core_routes.user_routes(case["cfg"])
    assert [list(direct), list(proxy)] == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["decide"])
def test_golden_decide(case) -> None:
    assert core_routes.decide(case["direct_ok"], case["proxy_ok"]) == \
        case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["decide_route"])
def test_golden_decide_route(case) -> None:
    assert core_routes.decide_route(case["direct_ok"],
                                    case["proxy_checked"],
                                    case["proxy_ok"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["_is_stream_domain"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["_is_stream_domain"]])
def test_golden_is_stream_domain(case) -> None:
    assert core_routes._is_stream_domain(case["name"],
                                         set(case["blocked"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["omarchy_norm_domain"],
                         ids=[str(item["input"]) for item
                             in GOLDEN["omarchy"]["omarchy_norm_domain"]])
def test_golden_omarchy_norm_domain(case) -> None:
    assert core_routes.omarchy_norm_domain(case["input"]) == case["output"]


@pytest.mark.parametrize("case",
                         GOLDEN["omarchy"]["omarchy_valid_domain"],
                         ids=[str(item["input"]) for item
                             in GOLDEN["omarchy"]["omarchy_valid_domain"]])
def test_golden_omarchy_valid_domain(case) -> None:
    assert core_routes.omarchy_valid_domain(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["parse_route_overrides"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["parse_route_overrides"]])
def test_golden_parse_route_overrides(case) -> None:
    notes: list[str] = []
    result = core_routes.parse_route_overrides(case["raw"], notes)
    assert result == case["result"]
    assert notes == case["notes"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["omarchy_routing_mode"],
                         ids=[repr(item["input"]) for item
                              in GOLDEN["omarchy"]["omarchy_routing_mode"]])
def test_golden_omarchy_routing_mode(case) -> None:
    assert core_config.omarchy_routing_mode(case["input"]) == case["output"]


@pytest.mark.parametrize("case",
                         GOLDEN["omarchy"]["omarchy_discord_via_is_vpn"],
                         ids=[repr(item["input"]) for item
                             in GOLDEN["omarchy"]["omarchy_discord_via_is_vpn"]])
def test_golden_omarchy_discord_via_is_vpn(case) -> None:
    assert core_config.omarchy_discord_via_is_vpn(case["input"]) == case["output"]


# ------------------------------------------------------------ живое сравнение

def _load_tray_routes():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import routes  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray routes не импортируется: {exc}")
    return routes


def _load_omavpn():
    loader = SourceFileLoader("omavpn_routes_live",
                              str(ROOT / "apps" / "bypass-omarchy" / "bin" /
                                  "omavpn"))
    spec = importlib.util.spec_from_loader("omavpn_routes_live", loader)
    assert spec and spec.loader
    try:
        module = importlib.util.module_from_spec(spec)
        loader.exec_module(module)
    except ImportError as exc:
        pytest.skip(f"вендоренный omavpn не импортируется "
                    f"(fcntl — правило CI windows): {exc}")
    return module


def test_live_tray_routes_match_core() -> None:
    tray = _load_tray_routes()
    for case in corpus.CLEAN_DOMAIN_CASES:
        assert tray.clean_domain(case) == core_routes.clean_domain(case)
    for case in corpus.NORMALIZE_USER_DOMAIN_CASES:
        assert tray.normalize_user_domain(case) == \
            core_routes.normalize_user_domain(case)
    for case in corpus.IS_VALID_DOMAIN_CASES:
        assert tray.is_valid_domain(case) == core_routes.is_valid_domain(case)
    for _name, source in corpus.NORMALISE_ROUTES_CASES:
        assert tray.normalise_routes(source) == \
            core_routes.normalise_routes(source)
    for _name, routes_map, servers in corpus.ROUTES_PAYLOAD_CASES:
        assert tray.routes_payload(routes_map, servers) == \
            core_routes.routes_payload(routes_map, servers)
    for _name, cfg in corpus.USER_ROUTES_CASES:
        assert tray.user_routes(cfg) == core_routes.user_routes(cfg)
    for direct_ok, proxy_ok in corpus.DECIDE_CASES:
        assert tray.decide(direct_ok, proxy_ok) == \
            core_routes.decide(direct_ok, proxy_ok)
    for direct_ok, checked, proxy_ok in corpus.DECIDE_ROUTE_CASES:
        assert tray.decide_route(direct_ok, checked, proxy_ok) == \
            core_routes.decide_route(direct_ok, checked, proxy_ok)
    for name, blocked in corpus.STREAM_DOMAIN_CASES:
        assert tray._is_stream_domain(name, blocked) == \
            core_routes._is_stream_domain(name, blocked)


def test_live_omarchy_atoms_match_core() -> None:
    cli = _load_omavpn()
    for case in corpus.OMARCHY_NORM_DOMAIN_CASES:
        assert cli.norm_domain(case) == core_routes.omarchy_norm_domain(case)
    for case in corpus.OMARCHY_VALID_DOMAIN_CASES:
        assert cli.valid_domain(case) == core_routes.omarchy_valid_domain(case)

    with tempfile.TemporaryDirectory(prefix="routes-live-") as tmp:
        overrides_file = Path(tmp) / "route_overrides.json"
        original_file = cli.ROUTE_OVERRIDES_FILE
        try:
            for _name, raw in corpus.PARSE_ROUTE_OVERRIDES_CASES:
                warnings: list[str] = []
                # привязка через аргумент по умолчанию — B023 (late binding)
                cli.warn = lambda text, _w=warnings: _w.append(str(text))
                cli.ROUTE_OVERRIDES_FILE = overrides_file
                overrides_file.write_text(json.dumps(raw, ensure_ascii=False),
                                          encoding="utf-8")
                vendored = cli.route_overrides()
                prefix = f"{overrides_file}: "
                notes = [item[len(prefix):] if item.startswith(prefix)
                         else item for item in warnings]
                core_notes: list[str] = []
                assert vendored == core_routes.parse_route_overrides(
                    raw, core_notes), _name
                assert notes == core_notes, _name
        finally:
            cli.ROUTE_OVERRIDES_FILE = original_file

    for case in corpus.OMARCHY_ROUTING_MODE_CASES:
        original_settings = cli.settings
        try:
            cli.settings = lambda _c=case: {"routing_mode": _c}
            cli._ROUTING_MODE_WARNED = False
            vendored = cli.routing_mode()
        finally:
            cli.settings = original_settings
        assert vendored == core_config.omarchy_routing_mode(case)

    for case in corpus.OMARCHY_DISCORD_VIA_CASES:
        original_settings = cli.settings
        try:
            cli.settings = lambda _c=case: {"discord_via": _c}
            vendored = cli.discord_via_vpn()
        finally:
            cli.settings = original_settings
        assert vendored == core_config.omarchy_discord_via_is_vpn(case)


# ------------------------------------------------------- юниты слияния (D-031)

def test_clean_domain_extracts_host_omarchy_does_not() -> None:
    # расхождение по построению: tray извлекает хост, omarchy — нет
    assert core_routes.clean_domain("https://sub.example.com:443/path") == \
        "sub.example.com"
    assert core_routes.omarchy_norm_domain("https://sub.example.com:443/path") \
        == "https://sub.example.com:443/path"


def test_omarchy_valid_domain_rejects_without_repair() -> None:
    # расхождение по построению (D-031): omarchy отклоняет без починки,
    # tray ЧИНИТ ведущую точку (clean_domain делает strip(".")) и
    # валидирует уже починенное значение.
    assert core_routes.omarchy_valid_domain(".example.com") is False
    assert core_routes.omarchy_valid_domain("a..b") is False
    assert core_routes.is_valid_domain(".example.com")[0] is True   # починка
    assert core_routes.is_valid_domain("example.com")[0] is True
    assert core_routes.omarchy_valid_domain("example.com") is True


def test_routing_mode_vocabularies_differ() -> None:
    # tray: blocked/all; omarchy: normal/all — разные словари (D-031)
    assert core_config.ROUTING_MODES == ("blocked", "all")
    assert core_config.OMARCHY_ROUTING_MODES == ("normal", "all")
    assert core_config.normalise_routing_mode("normal") == "blocked"
    assert core_config.omarchy_routing_mode("blocked") == "normal"


def test_discord_via_shapes() -> None:
    # tray — строка режима; omarchy — bool «через туннель»; дефолт zapret
    assert core_config.normalise_discord_via("vpn") == "vpn"
    assert core_config.normalise_discord_via(None) == "zapret"
    assert core_config.omarchy_discord_via_is_vpn("vpn") is True
    assert core_config.omarchy_discord_via_is_vpn(None) is False


def test_xraygeneration_uses_core_routes_not_copies() -> None:
    # шов 3B №3 закрыт: копии в xraygeneration заменены импортами ядра
    assert xraygeneration.clean_domain is core_routes.clean_domain
    assert xraygeneration.normalise_routes is core_routes.normalise_routes
    assert xraygeneration.SERVICE_DOMAINS is core_routes.SERVICE_DOMAINS
    assert xraygeneration.normalise_routing_mode is \
        core_config.normalise_routing_mode
    assert xraygeneration.normalise_discord_via is \
        core_config.normalise_discord_via


def test_service_domains_match_tray_vocabulary() -> None:
    # SERVICE_DOMAINS — копия tray (эскалация надзирателя), состав тот же
    assert set(core_routes.SERVICE_DOMAINS) == {"youtube", "discord",
                                                "telegram"}
    assert "api.telegram.org" in core_routes.SERVICE_DOMAINS["telegram"]


class TestAuditC2dbaa8R05:
    """IP-адреса и сети не должны искажаться нормализацией (R05)."""

    def test_cidr_keeps_prefix_length(self) -> None:
        assert core_routes.clean_domain("192.0.2.0/24") == "192.0.2.0/24"
        assert core_routes.normalize_user_domain("192.0.2.0/24") \
            == "192.0.2.0/24"
        rules = core_routes.normalise_routes({"192.0.2.0/24": "proxy"})
        assert "192.0.2.0/24" in rules

    def test_ipv6_survives_normalisation(self) -> None:
        # Раньше «2001:db8::1» превращалось в «2001:db8:» — Xray отвергал
        # такой конфиг с кодом 23.
        assert core_routes.clean_domain("2001:db8::1") == "2001:db8::1"
        assert core_routes.normalize_user_domain("2001:db8::1") \
            == "2001:db8::1"

    def test_plain_ip_and_validator_agree(self) -> None:
        assert core_routes.clean_domain("192.0.2.1") == "192.0.2.1"
        assert core_routes.is_valid_domain("192.0.2.0/24")[0] is True
        assert core_routes.is_valid_domain("2001:db8::1")[0] is True
        assert core_routes.is_valid_domain("192.0.2.1")[0] is True

    def test_geoip_private_control(self) -> None:
        # Служебный префикс Xray — контроль: проходит как есть.
        assert core_routes.clean_domain("geoip:private") == "geoip:private"
        assert core_routes.is_valid_domain("geoip:private")[0] is True

    def test_build_config_keeps_cidr_in_ip_field(self) -> None:
        server = {"host": "de.example.com", "name": "DE", "port": 443,
                  "outbound": {"protocol": "vless", "tag": "proxy",
                               "settings": {"vnext": [
                                   {"address": "de.example.com", "port": 443,
                                    "users": [{"encryption": "none",
                                               "id": "u-DE"}]}]}}}
        built = xraygeneration.build_config(
            server, port=10808, user_routes={"192.0.2.0/24": "proxy"})
        ip_rules = [rule for rule in built["routing"]["rules"]
                    if "ip" in rule and "192.0.2.0/24" in rule["ip"]]
        assert ip_rules, "CIDR обязан дойти до поля ip без искажения"

    def test_i05_build_config_rejects_zero_port(self) -> None:
        # Аудит c2dbaa8, I05: единый контракт портов — build_config отвергает
        # port=0 и значения вне 1..65535 (раньше принимал молча).
        server = {"host": "de.example.com", "name": "DE", "port": 443,
                  "outbound": {"protocol": "vless", "tag": "proxy",
                               "settings": {"vnext": [
                                   {"address": "de.example.com", "port": 443,
                                    "users": [{"encryption": "none",
                                               "id": "u-DE"}]}]}}}
        with pytest.raises(ValueError):
            xraygeneration.build_config(server, port=0)
        with pytest.raises(ValueError):
            xraygeneration.build_config(server, port=10808, droute_port=0)
        with pytest.raises(ValueError):
            xraygeneration.build_config(server, port=70000)
