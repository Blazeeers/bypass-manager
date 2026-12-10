"""4I (E5): аддитивные транспорты омальшн в ядерных парсерах (D-025/D-038).

Решение владельца: ядро (tray) wins при конфликте (D-025) + аддитивно
транспорты омальшн (httpupgrade/xhttp/http/tcp-header + h2→http), которых
ядро раньше не покрывало. Хелпер ``_add_monolith_transport`` вызывается
после существующей транспорт-цепочки — существующие ветки (ws/grpc/kcp/tcp/
tls/reality) не тронуты (аддитивность; страховка — существующие goldens
links, 80 тестов).

Три слоя:
1. живое сравнение транспорт-настроек ядра с омальшн ``_stream_settings``
   (защита от дрейфа вендоренного источника; скип на windows — fcntl);
2. замороженные утверждения транспорт-настроек (работают на всех ОС);
3. аддитивность: существующие транспорты хелпером не затронуты.
"""

from __future__ import annotations

import importlib.util
import sys
import urllib.parse
from importlib.machinery import SourceFileLoader
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import links_transport_corpus as corpus  # noqa: E402

from bypass_manager.core.domain.links import parsing as core  # noqa: E402

TRANSPORT_KEYS = ("network", "httpupgradeSettings", "xhttpSettings",
                  "httpSettings", "tcpSettings")


def _core_stream(kind: str, link: str) -> dict:
    return getattr(core, f"parse_{kind}")(link)["outbound"]["streamSettings"]


def _core_transport(kind: str, link: str) -> dict:
    stream = _core_stream(kind, link)
    return {key: stream[key] for key in TRANSPORT_KEYS if key in stream}


def _load_omavpn():
    loader = SourceFileLoader("omavpn_4i_test",
                              str(ROOT / "apps" / "bypass-omarchy" / "bin" /
                                  "omavpn"))
    spec = importlib.util.spec_from_loader("omavpn_4i_test", loader)
    assert spec and spec.loader
    try:
        module = importlib.util.module_from_spec(spec)
        loader.exec_module(module)
    except ImportError as exc:
        pytest.skip(f"вендоренный omavpn не импортируется "
                    f"(fcntl — правило CI windows): {exc}")
    return module


def _om_stream_settings(om, kind: str, link: str) -> dict:
    """Транспорт-настройки омальшн ``_stream_settings`` — параметры как у
    омальшн-парсера: vless/trojan — URL-query (``_qs``), vmess — base64-JSON
    (омальшн ``_parse_vmess`` конструирует p: type=net, sni=sni-or-host,
    headertype=type; security из поля tls)."""
    if kind == "vmess":
        import base64
        import json as _json
        raw = link.split("://", 1)[1].split("#", 1)[0].strip()
        data = _json.loads(base64.b64decode(
            raw + "=" * (-len(raw) % 4)).decode("utf-8", "replace"))
        host = str(data.get("add") or "")
        tls = str(data.get("tls") or "")
        params = {
            "type": str(data.get("net") or "tcp"),
            "path": data.get("path"),
            "host": data.get("host"),
            "sni": data.get("sni") or data.get("host"),
            "headertype": str(data.get("type") or ""),
        }
        net = params["type"]
        security = "tls" if tls in ("tls", "true", "1") else "none"
    else:
        parts = urllib.parse.urlsplit(link)
        params = dict(urllib.parse.parse_qsl(parts.query))
        net = params.get("type") or "tcp"
        security = params.get("security", "none")
        host = parts.hostname or ""
    ss = om._stream_settings(net, security, params, host)
    return {key: ss[key] for key in TRANSPORT_KEYS if key in ss}


# ---------------------------------------------- живое сравнение с омальшн

@pytest.mark.parametrize("name,kind,link", corpus.TRANSPORT_LINKS,
                         ids=[item[0] for item in corpus.TRANSPORT_LINKS])
def test_live_transport_matches_omarchy(name, kind, link) -> None:
    om = _load_omavpn()
    assert _core_transport(kind, link) == _om_stream_settings(om, kind, link), \
        name


# ------------------------------------ замороженные утверждения (все ОС)

def test_frozen_vless_httpupgrade() -> None:
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[0][2])
    assert stream["network"] == "httpupgrade"
    assert stream["httpupgradeSettings"] == {"path": "/x",
                                             "host": "h.example.com"}


def test_frozen_vless_xhttp_with_mode() -> None:
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[1][2])
    assert stream["network"] == "xhttp"
    assert stream["xhttpSettings"] == {"path": "/x",
                                       "host": "h.example.com",
                                       "mode": "auto"}


def test_frozen_vless_xhttp_without_mode() -> None:
    # mode отсутствует — в xhttpSettings его нет (омальшн: if p.get("mode"));
    # host берётся из address-fallback (sni → peer → адрес), как у омальшн
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[2][2])
    assert stream["xhttpSettings"] == {"path": "/x",
                                       "host": "h.example.com"}


def test_frozen_vless_http_host_is_list() -> None:
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[3][2])
    assert stream["network"] == "http"
    assert stream["httpSettings"] == {"path": "/x",
                                      "host": ["h.example.com"]}


def test_frozen_vless_h2_aliases_to_http() -> None:
    # h2→http: network правится на http + httpSettings (омальшн-алиас)
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[5][2])
    assert stream["network"] == "http"
    assert "httpSettings" in stream


def test_frozen_tcp_header() -> None:
    stream = _core_stream("trojan", corpus.TRANSPORT_LINKS[9][2])
    assert stream["network"] == "tcp"
    assert stream["tcpSettings"] == {
        "header": {"type": "http",
                   "request": {"path": ["/x"],
                               "headers": {"Host": ["h.example.com"]}}}}


def test_frozen_vmess_httpupgrade() -> None:
    stream = _core_stream("vmess", corpus.TRANSPORT_LINKS[10][2])
    assert stream["network"] == "httpupgrade"
    assert stream["httpupgradeSettings"] == {"path": "/x",
                                             "host": "h.example.com"}


# ---------------------------------------------------------- аддитивность

@pytest.mark.parametrize("name,kind,link", corpus.EXISTING_TRANSPORT_LINKS,
                         ids=[item[0] for item in corpus.EXISTING_TRANSPORT_LINKS])
def test_existing_transports_untouched(name, kind, link) -> None:
    # хелпер вызывается и на существующих transport-ссылках, но их ветки
    # (ws/grpc/tcp) не тронуты: новых transport-настроек не появилось
    stream = _core_stream(kind, link)
    for key in ("httpupgradeSettings", "xhttpSettings", "httpSettings",
                "tcpSettings"):
        assert key not in stream, f"{name}: {key} появился (не аддитивно?)"


def test_tcp_without_headertype_has_no_tcp_settings() -> None:
    # tcp без headertype — без tcpSettings (хелпер трогает только header)
    stream = _core_stream("vless", corpus.TRANSPORT_LINKS[7][2])
    assert stream["network"] == "tcp"
    assert "tcpSettings" not in stream
