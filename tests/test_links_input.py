"""Импорт VPN: классификация вставки, ссылки, серверы, пределы.

Порт tests/test_vpn_import.py из bypass-tray (pytest-стиль). Сеть не
используется.
"""

from __future__ import annotations

import base64
import json

from bypass_manager.core.domain.links import (
    MAX_INPUT_BYTES,
    NO_SERVERS_ERROR,
    decode_subscription,
    parse_input,
)

UUID = "11111111-2222-3333-4444-555555555555"


def b64(text: str) -> str:
    return base64.b64encode(text.encode("utf-8")).decode("ascii")


def vless(host: str = "de.example.com", name: str = "DE") -> str:
    return (f"vless://{UUID}@{host}:443?type=ws&security=tls"
            f"&sni={host}&path=%2Fws&fp=chrome#{name}")


def trojan() -> str:
    return ("trojan://secret@tj.example.com:443?security=tls"
            "&sni=tj.example.com&type=grpc&serviceName=svc#TJ")


def ss() -> str:
    return "ss://" + b64("aes-256-gcm:sspass") + "@ss.example.com:8388#SS"


def vmess() -> str:
    payload = {
        "v": "2", "ps": "VM", "add": "vm.example.com", "port": "2053",
        "id": UUID, "aid": "0", "scy": "auto", "net": "ws",
        "type": "none", "host": "cdn.example.com", "path": "/ray",
        "tls": "tls", "sni": "cdn.example.com", "fp": "chrome",
    }
    return "vmess://" + b64(json.dumps(payload, ensure_ascii=False))


def outbounds_json() -> str:
    return json.dumps({
        "outbounds": [
            {"protocol": "vless", "tag": "DE",
             "settings": {"vnext": [{"address": "de.example.com", "port": 443,
                                     "users": [{"id": UUID}]}]}},
            {"protocol": "trojan", "tag": "TJ",
             "settings": {"servers": [{"address": "tj.example.com",
                                       "port": 443, "password": "secret"}]}},
            {"protocol": "shadowsocks", "tag": "SS",
             "settings": {"servers": [{"address": "ss.example.com",
                                       "port": 8388,
                                       "method": "aes-256-gcm",
                                       "password": "sspass"}]}},
            {"protocol": "vmess", "tag": "VM",
             "settings": {"vnext": [{"address": "vm.example.com",
                                     "port": 2053,
                                     "users": [{"id": UUID}]}]}},
            {"protocol": "freedom", "tag": "direct"},
        ]
    })


class TestParseInput:
    def test_url_is_subscription(self) -> None:
        url = "https://sub.example.com/api/v1/abc?token=1"
        result = parse_input(url)
        assert result["ok"]
        assert result["kind"] == "subscription"
        assert result["subscription"] == url
        assert result["links"] == []
        assert result["error"] == ""

    def test_i05_subscription_zero_port_rejected(self) -> None:
        # Аудит d5d0ed4, I05: порт 0 синтаксически валиден, но не рабочий —
        # подписка с таким портом не принимается.
        assert not parse_input("https://example.test:0/path")["ok"]

    def test_five_links_and_junk_line(self) -> None:
        links = [vless(), trojan(), ss(), vmess(),
                 vless("nl.example.com", "NL")]
        text = "\n".join([
            links[0], links[1], "это не ссылка", links[2], links[3], links[4],
        ])
        result = parse_input(text)
        assert result["ok"]
        assert result["kind"] == "links"
        assert result["links"] == links  # байт-в-байт, как ввели
        assert len(result["servers"]) == 5
        assert [s["protocol"] for s in result["servers"]] == \
            ["vless", "trojan", "ss", "vmess", "vless"]
        assert any("строка 3" in w for w in result["warnings"]), \
            result["warnings"]
        assert result["error"] == ""

    def test_json_outbounds_become_servers(self) -> None:
        result = parse_input(outbounds_json())
        assert result["ok"]
        assert result["kind"] == "json"
        assert len(result["servers"]) == 4
        protocols = {s["protocol"] for s in result["servers"]}
        assert protocols == {"vless", "trojan", "ss", "vmess"}
        assert len(result["links"]) == 4

    def test_base64_subscription(self) -> None:
        body = b64("\n".join([vless(), trojan()]))
        result = parse_input(body)
        assert result["ok"]
        assert result["kind"] == "links"
        assert len(result["links"]) == 2
        assert len(result["servers"]) == 2
        assert result["error"] == ""

    def test_empty_input_is_not_error(self) -> None:
        result = parse_input("   \r\n\ufeff ")
        assert result["kind"] == "empty"
        assert result["error"] == ""
        assert not result["ok"]
        assert result["links"] == []

    def test_garbage_is_error(self) -> None:
        result = parse_input("просто какой-то текст")
        assert not result["ok"]
        assert result["kind"] == "links"
        assert result["error"] == NO_SERVERS_ERROR
        assert result["links"] == []
        assert any("строка 1" in w for w in result["warnings"])

    def test_one_valid_link_plus_garbage_keeps_valid(self) -> None:
        link = vless()
        result = parse_input(f"{link}\nмусор вместо ссылки")
        assert result["ok"]
        assert result["links"] == [link]
        assert len(result["servers"]) == 1
        assert any("строка 2" in w for w in result["warnings"]), \
            result["warnings"]

    def test_links_without_parsed_servers_is_refusal(self) -> None:
        # Ссылка распознана по схеме, но сервер из неё не собрался:
        # сохранять пустой список нельзя — прежние серверы должны остаться.
        bad = f"vless://{UUID}@de.example.com:99999?type=tcp#BadPort"
        result = parse_input(bad)
        assert not result["ok"]
        assert result["links"] == [bad]
        assert result["servers"] == []
        assert result["error"] == NO_SERVERS_ERROR

    def test_limit_500_links(self) -> None:
        text = "\n".join(vless(f"h{i}.example.com", f"S{i}")
                         for i in range(501))
        result = parse_input(text)
        assert len(result["links"]) == 500
        assert len(result["servers"]) == 500
        assert any("500" in w and "501" in w for w in result["warnings"]), \
            result["warnings"]

    def test_unsupported_plugin_is_warning_not_crash(self) -> None:
        bad = ("ss://" + b64("aes-256-gcm:sspass")
               + "@ss.example.com:8388/?plugin=unknown-plugin%3Bobfs%3Dhttp#Bad")
        result = parse_input(bad)
        assert len(result["links"]) == 1
        assert result["servers"] == []
        assert any("плагин" in w for w in result["warnings"]), \
            result["warnings"]
        assert not result["ok"]
        assert result["error"] == NO_SERVERS_ERROR

    def test_bad_port_is_warning(self) -> None:
        bad = f"vless://{UUID}@de.example.com:99999?type=tcp#BadPort"
        result = parse_input(bad)
        assert len(result["links"]) == 1
        assert result["servers"] == []
        assert any("порт" in w for w in result["warnings"]), \
            result["warnings"]

    def test_input_limit_truncates(self) -> None:
        filler = "x" * (MAX_INPUT_BYTES + 100)
        result = parse_input(filler)
        assert any("512 КБ" in w for w in result["warnings"]), \
            result["warnings"]


class TestDecodeSubscription:
    def test_plain_text_with_bom_and_crlf(self) -> None:
        links = [vless(), trojan()]
        text = "\ufeff" + links[0] + "\r\n" + links[1] + "\r\n"
        assert decode_subscription(text) == links

    def test_base64_without_padding(self) -> None:
        links = [vless(), trojan()]
        body = b64("\n".join(links)).rstrip("=")
        assert decode_subscription(body) == links


class TestAuditC2dbaa8I01:
    def test_unsupported_transport_rejected(self) -> None:
        # type=http — Xray 26.3.27 отвергает кодом 23; импорт не принимает
        # такой транспорт в профиль.
        link = (f"vless://{UUID}@h.example.com:443?type=http"
                f"&path=%2Fx&security=none")
        result = parse_input(link)
        assert result["servers"] == []
        assert not result["ok"]
        assert any("не поддерживается" in w for w in result["warnings"]), \
            result["warnings"]

    def test_h2_alias_rejected(self) -> None:
        # Алиас h2→http ядро выполняет само — он тоже вне списка движка.
        link = (f"vless://{UUID}@h.example.com:443?type=h2"
                f"&path=%2Fx&security=none")
        result = parse_input(link)
        assert result["servers"] == []
        assert not result["ok"]

    def test_quic_transport_rejected(self) -> None:
        link = f"vless://{UUID}@h.example.com:443?type=quic&security=none"
        result = parse_input(link)
        assert result["servers"] == []
        assert not result["ok"]

    def test_supported_transport_accepted(self) -> None:
        # Контроль: поддерживаемый транспорт (ws) принимается.
        result = parse_input(vless())
        assert len(result["servers"]) == 1
        assert result["ok"]

    def test_mixed_keeps_supported(self) -> None:
        # Битый транспорт — предупреждение, остальные серверы импорта
        # сохраняются.
        bad = (f"vless://{UUID}@bad.example.com:443?type=quic"
               f"&security=none")
        result = parse_input(f"{vless()}\n{bad}")
        hosts = [s["host"] for s in result["servers"]]
        assert "de.example.com" in hosts
        assert "bad.example.com" not in hosts
