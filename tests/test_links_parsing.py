"""Разбор ссылок: vless/vmess/trojan/ss, base64-подписки, JSON-конфиги.

Порт tests/test_link_parsing.py из bypass-tray. Адаптация: проверки через
``build_config`` убраны — генерация конфига Xray появится в фазе 3 вместе
с golden-тестами (PLAN.md §9); предупреждение ``_warn_once`` в домене нет
(D-005), flow без tcp отбрасывается молча. Сеть не используется.
"""

from __future__ import annotations

import base64
import json

import pytest

from bypass_manager.core.domain.links import (
    links_from_text,
    parse_link,
)

UUID = "11111111-2222-3333-4444-555555555555"


def b64(text: str) -> str:
    return base64.b64encode(text.encode("utf-8")).decode("ascii")


def vless_ws() -> str:
    return (f"vless://{UUID}@de.example.com:443?type=ws&security=tls"
            "&sni=cdn.example.com&path=%2Fws%2Fv1&host=cdn.example.com"
            "&fp=chrome&alpn=h2%2Chttp%2F1.1#DE%20WS")


def vless_tcp() -> str:
    return (f"vless://{UUID}@nl.example.com:8443?type=tcp&security=tls"
            "&sni=nl.example.com&flow=xtls-rprx-vision&fp=chrome#NL")


def vmess_ws() -> str:
    payload = {
        "v": "2", "ps": "VM", "add": "vm.example.com", "port": "2053",
        "id": UUID, "aid": "0", "scy": "auto", "net": "ws",
        "type": "none", "host": "cdn.example.com", "path": "/ray",
        "tls": "tls", "sni": "cdn.example.com",
        "alpn": "h2, http/1.1", "fp": "chrome",
    }
    return "vmess://" + b64(json.dumps(payload, ensure_ascii=False))


def vmess_with_port(port) -> str:
    payload = {
        "v": "2", "ps": "VM", "add": "vm.example.com", "port": port,
        "id": UUID, "aid": "0", "scy": "auto", "net": "tcp",
        "type": "none", "tls": "",
    }
    return "vmess://" + b64(json.dumps(payload, ensure_ascii=False))


def trojan_grpc() -> str:
    return ("trojan://secret@tj.example.com:443?security=tls"
            "&sni=tj.example.com&type=grpc&serviceName=grpcsvc"
            "&alpn=h2%2Chttp%2F1.1&fp=chrome#TJ")


def ss_plain() -> str:
    return "ss://" + b64("aes-256-gcm:sspass") + "@ss.example.com:8388#SS"


def ss_plugin() -> str:
    return ("ss://" + b64("aes-256-gcm:sspass")
            + "@ss4.example.com:8388/?plugin=obfs-local%3Bobfs%3Dhttp"
              "%3Bobfs-host%3Dbing.com#SS%20obfs")


def vless(host: str = "de.example.com", name: str = "DE") -> str:
    return (f"vless://{UUID}@{host}:443?type=ws&security=tls"
            f"&sni={host}&path=%2Fws&fp=chrome#{name}")


def ss_whole_trailing_slash() -> str:
    """Целиком base64, оканчивающийся на «/» (неканонические хвостовые биты).

    У unpadded base64 последний символ с незначащими битами можно заменить на
    «/» — декодер получит те же байты. Старое ``rstrip("/")`` съедало этот
    символ и ломало тело.
    """
    inner = "aes-256-gcm:sspass@ss7a.example.com:8388/"
    encoded = b64(inner).rstrip("=")
    assert encoded.endswith("8"), encoded
    return "ss://" + encoded[:-1] + "/"


def proxy_node(server: dict) -> dict:
    return (server["outbound"]["settings"].get("vnext")
            or server["outbound"]["settings"].get("servers") or [{}])[0]


class TestVless:
    def test_ws_keeps_host_and_alpn(self) -> None:
        stream = parse_link(vless_ws())["outbound"]["streamSettings"]
        assert stream["wsSettings"]["headers"]["Host"] == "cdn.example.com"
        assert stream["tlsSettings"]["alpn"] == ["h2", "http/1.1"]

    def test_flow_is_dropped_without_tcp(self) -> None:
        link = (f"vless://{UUID}@wsw.example.com:443?type=ws&security=tls"
                "&path=%2Fws&host=wsw.example.com"
                "&flow=xtls-rprx-vision#WS")
        user = proxy_node(parse_link(link))["users"][0]
        assert user["flow"] == ""

    def test_flow_kept_on_tcp(self) -> None:
        user = proxy_node(parse_link(vless_tcp()))["users"][0]
        assert user["flow"] == "xtls-rprx-vision"

    def test_bad_port_message(self) -> None:
        with pytest.raises(ValueError) as caught:
            parse_link(f"vless://{UUID}@h.example.com:abc?type=tcp#x")
        assert "неверный порт в ссылке vless" in str(caught.value)

    def test_i05_vmess_non_integer_port_rejected(self) -> None:
        # Аудит d5d0ed4, I05: «1.5» и «2.1e3» не целые порты — отклоняются
        # до преобразований (раньше int(float(...)) давал 1 и 2100).
        for bad in ("1.5", "2.1e3"):
            with pytest.raises(ValueError) as caught:
                parse_link(vmess_with_port(bad))
            assert "неверный порт" in str(caught.value)

    def test_i05_vmess_integer_port_accepted(self) -> None:
        # Целый порт (строкой и числом) принимается; 443.0 из чужого JSON —
        # целое значение, тоже принимается.
        for good in ("2053", 2053, 443.0):
            server = parse_link(vmess_with_port(good))
            assert proxy_node(server)["users"], server


class TestAlpn:
    def test_trojan_tls_alpn(self) -> None:
        stream = parse_link(trojan_grpc())["outbound"]["streamSettings"]
        assert stream["tlsSettings"]["alpn"] == ["h2", "http/1.1"]

    def test_vmess_tls_alpn(self) -> None:
        stream = parse_link(vmess_ws())["outbound"]["streamSettings"]
        # Пробелы в «h2, http/1.1» обрезаются.
        assert stream["tlsSettings"]["alpn"] == ["h2", "http/1.1"]


class TestShadowsocks:
    def test_plugin_obfs_local(self) -> None:
        node = proxy_node(parse_link(ss_plugin()))
        assert node["plugin"] == "obfs"
        assert node["pluginOpts"] == "obfs=http;host=bing.com"

    def test_unknown_plugin_raises(self) -> None:
        link = ("ss://" + b64("aes-256-gcm:sspass")
                + "@ss.example.com:8388/?plugin=kcptun#X")
        with pytest.raises(ValueError) as caught:
            parse_link(link)
        assert "неподдерживаемый плагин Shadowsocks: kcptun" in str(
            caught.value)

    def test_whole_base64_ending_with_slash(self) -> None:
        link = ss_whole_trailing_slash()
        assert link.endswith("/")
        server = parse_link(link)
        node = proxy_node(server)
        assert server["host"] == "ss7a.example.com"
        assert server["port"] == 8388
        assert node["method"] == "aes-256-gcm"


class TestJsonConfig:
    def test_outbounds_become_links(self) -> None:
        body = json.dumps({
            "outbounds": [{
                "tag": "proxy", "protocol": "vless",
                "settings": {"vnext": [{
                    "address": "json.example.com", "port": 443,
                    "users": [{"id": UUID, "encryption": "none",
                               "flow": "xtls-rprx-vision"}]}]},
                "streamSettings": {"network": "tcp", "security": "tls",
                                   "tlsSettings": {
                                       "serverName": "json.example.com"}},
            }, {"tag": "direct", "protocol": "freedom"}],
        })
        found = links_from_text(body)
        assert len(found) == 1
        server = parse_link(found[0])
        assert server["outbound"]["protocol"] == "vless"
        assert server["host"] == "json.example.com"
        assert server["port"] == 443
        json.dumps(server["outbound"], ensure_ascii=False)

    def test_servers_become_links(self) -> None:
        body = json.dumps({"servers": [
            {"name": "JSON SS", "protocol": "shadowsocks",
             "address": "jsonss.example.com", "port": 8388,
             "method": "aes-256-gcm", "password": "jsonpass"},
            {"name": "JSON SS 2", "protocol": "shadowsocks",
             "address": "jsonss2.example.com", "port": 8389,
             "method": "chacha20-ietf-poly1305", "password": "pass2"},
        ]})
        found = links_from_text(body)
        assert len(found) == 2
        hosts = [parse_link(link)["host"] for link in found]
        assert hosts == ["jsonss.example.com", "jsonss2.example.com"]

    def test_i03_vmess_grpc_service_name_in_link(self) -> None:
        # Аудит c2dbaa8, I03: VMess c grpc-транспортом через JSON — ссылка
        # обязана нести grpcSettings.serviceName в пути, а не пустое значение
        # (раньше путь читался из wsSettings независимо от транспорта).
        body = json.dumps({"outbounds": [{
            "tag": "proxy", "protocol": "vmess",
            "settings": {"vnext": [{
                "address": "vm.example.com", "port": 443,
                "users": [{"id": UUID, "alterId": 0}]}]},
            "streamSettings": {"network": "grpc",
                               "grpcSettings": {"serviceName": "gtest"},
                               "security": "none"},
        }]})
        found = links_from_text(body)
        assert len(found) == 1
        link = found[0]
        assert link.startswith("vmess://")
        encoded = link[len("vmess://"):].split("#", 1)[0]
        encoded += "=" * (-len(encoded) % 4)
        payload = json.loads(base64.b64decode(encoded))
        assert payload["net"] == "grpc"
        assert payload["path"] == "gtest"


class TestHealthyExamples:
    def test_all_protocols(self) -> None:
        cases = [
            (vless_ws(), "vless", 443, "ws"),
            (vmess_ws(), "vmess", 2053, "ws"),
            (trojan_grpc(), "trojan", 443, "grpc"),
            (ss_plain(), "shadowsocks", 8388, None),
        ]
        for link, protocol, port, network in cases:
            server = parse_link(link)
            assert server["outbound"]["protocol"] == protocol
            assert server["port"] == port
            stream = server["outbound"].get("streamSettings") or {}
            assert stream.get("network") == network


class TestLinksFromText:
    def test_multiple_links_one_line(self) -> None:
        text = vless() + "," + trojan_grpc()
        found = links_from_text(text)
        assert found == [vless(), trojan_grpc()]

    def test_duplicates_removed_order_kept(self) -> None:
        text = "\n".join([trojan_grpc(), vless(), trojan_grpc()])
        assert links_from_text(text) == [trojan_grpc(), vless()]

    def test_double_base64(self) -> None:
        inner = "\n".join([vless(), trojan_grpc()])
        assert links_from_text(b64(b64(inner))) == [vless(), trojan_grpc()]

    def test_garbage_returns_empty(self) -> None:
        assert links_from_text("просто текст") == []
        assert links_from_text("") == []
        assert links_from_text(None) == []  # type: ignore[arg-type]


class TestAuditC2dbaa8I04:
    """Единое соответствие режимов gRPC в ядре (аудит c2dbaa8, I04)."""

    def test_vless_grpc_mode_multi(self) -> None:
        link = (f"vless://{UUID}@h.example.com:443?type=grpc"
                f"&serviceName=svc&mode=multi&security=none")
        stream = parse_link(link)["outbound"]["streamSettings"]
        assert stream["grpcSettings"]["multiMode"] is True

    def test_vless_grpc_mode_gun_is_not_multi(self) -> None:
        # Раньше ядро ставило multiMode=True для «gun» — соответствие
        # инвертировано относительно Omarchy.
        link = (f"vless://{UUID}@h.example.com:443?type=grpc"
                f"&serviceName=svc&mode=gun&security=none")
        stream = parse_link(link)["outbound"]["streamSettings"]
        assert stream["grpcSettings"]["multiMode"] is False

    def test_vless_grpc_mode_absent(self) -> None:
        link = (f"vless://{UUID}@h.example.com:443?type=grpc"
                f"&serviceName=svc&security=none")
        stream = parse_link(link)["outbound"]["streamSettings"]
        assert stream["grpcSettings"]["multiMode"] is False

    def test_trojan_grpc_carries_mode(self) -> None:
        # Trojan-ветка раньше не переносила режим вовсе.
        link = ("trojan://pw@h.example.com:443?type=grpc"
                "&serviceName=svc&mode=multi&security=none")
        stream = parse_link(link)["outbound"]["streamSettings"]
        assert stream["grpcSettings"]["multiMode"] is True
