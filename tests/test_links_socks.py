"""links: socks/socks5 и явные ошибки (фаза 3, подшаг 3A.2, D-025).

Эквивалентность с монолитом — структурная, только для НОВОЙ в ядре части
(``parse_socks``): вениль/vmess/trojan/ss эталон остался tray (ядро, фаза 0,
эквивалентность проверена), расхождения монолита задокументированы в D-025
и здесь не заявляются. ``parse_share_links`` сверяется по семантике
строк/ошибок (форма результата — дескрипторы ядра, не полные конфиги).
"""

from __future__ import annotations

import base64
import importlib.util
import json
from importlib.machinery import SourceFileLoader
from pathlib import Path

import pytest

from bypass_manager.core.domain.links import (
    SHARE_LINK_UNSUPPORTED,
    SUPPORTED_SCHEMES,
    links_from_text,
    parse_input,
    parse_link,
    parse_share_links,
    parse_socks,
)

ROOT = Path(__file__).resolve().parents[1]
MONOLITH = ROOT / "apps" / "bypass-omarchy" / "bin" / "omavpn"

SOCKS_LINKS = [
    "socks://127.0.0.1:1080#doma",
    "socks5://user:pass@de.example.com:1080#DE",
    "socks://nl.example.com",
    "socks5://ru@example.com",
]


class TestParseSocks:
    def test_basic(self) -> None:
        server = parse_socks("socks://de.example.com:1080#Dom")
        assert server["host"] == "de.example.com"
        assert server["port"] == 1080
        assert server["name"] == "Dom"
        outbound = server["outbound"]
        assert outbound["protocol"] == "socks"
        assert outbound["streamSettings"] == {"network": "tcp",
                                              "security": "none"}

    def test_auth_users(self) -> None:
        server = parse_socks("socks5://user%40dom:pa%20ss@de.example.com:1080")
        users = server["outbound"]["settings"]["servers"][0]["users"]
        assert users == [{"user": "user@dom", "pass": "pa ss"}]

    def test_default_port_1080(self) -> None:
        assert parse_socks("socks://nl.example.com")["port"] == 1080

    def test_name_fallback(self) -> None:
        server = parse_socks("socks://ru@example.com")
        assert server["name"] == "socks-example.com"

    def test_bad_port_is_value_error(self) -> None:
        with pytest.raises(ValueError, match="неверный порт"):
            parse_socks("socks://de.example.com:abc")

    def test_empty_host_is_value_error(self) -> None:
        # Ужесточение ядра над монолитом (D-025): пустой адрес не уходит
        # в конфиг.
        with pytest.raises(ValueError, match="нет адреса"):
            parse_socks("socks://:1080")

    def test_in_supported_schemes(self) -> None:
        assert "socks" in SUPPORTED_SCHEMES and "socks5" in SUPPORTED_SCHEMES
        assert "shadowsocks" in SUPPORTED_SCHEMES

    def test_shadowsocks_alias(self) -> None:
        body = base64.b64encode(b"aes-256-gcm:pass").decode()
        link = f"shadowsocks://{body}@ss.example.com:8388#SS"
        assert parse_link(link)["outbound"]["protocol"] == "shadowsocks"


class TestSocksInPipeline:
    def test_links_from_text_extracts_socks(self) -> None:
        text = "\n".join([SOCKS_LINKS[0], "hysteria2://x", SOCKS_LINKS[1]])
        assert links_from_text(text) == [SOCKS_LINKS[0], SOCKS_LINKS[1]]

    def test_parse_input_reports_socks_servers(self) -> None:
        result = parse_input("\n".join(SOCKS_LINKS))
        assert result["ok"] and result["kind"] == "links"
        # Протокол в сервере — схема ссылки (как у других протоколов).
        protocols = {server["protocol"] for server in result["servers"]}
        assert protocols == {"socks", "socks5"}

    def test_parse_input_warns_on_truly_unsupported(self) -> None:
        result = parse_input("tuic://x\nwireguard://y")
        assert not result["ok"]
        assert any("не поддерживается" in warning
                   for warning in result["warnings"])


class TestSocksJsonReimportChain:
    """Аудит c2dbaa8, I02: цепочка «ссылка → JSON → импорт» для SOCKS.

    SOCKS-outbound из JSON раньше падал в ветку shadowsocks (требовались
    method/password) и повторный импорт давал пустой список. Теперь своя
    ветка: socks-outbound → socks://-ссылка → parse_link.
    """

    def test_socks_outbound_with_auth_roundtrip(self) -> None:
        server = parse_socks("socks5://user:pass@de.example.com:1080#DE")
        links = links_from_text(json.dumps({"outbounds": [server["outbound"]]}))
        assert len(links) == 1
        assert links[0].startswith("socks://")
        reparsed = parse_link(links[0])
        assert reparsed["outbound"]["protocol"] == "socks"
        assert reparsed["host"] == "de.example.com"
        assert reparsed["port"] == 1080
        users = reparsed["outbound"]["settings"]["servers"][0]["users"]
        assert users == [{"user": "user", "pass": "pass"}]

    def test_socks_outbound_without_auth_roundtrip(self) -> None:
        server = parse_socks("socks://nl.example.com:1080#NL")
        links = links_from_text(json.dumps({"outbounds": [server["outbound"]]}))
        assert len(links) == 1
        reparsed = parse_link(links[0])
        assert reparsed["host"] == "nl.example.com"
        assert reparsed["port"] == 1080

    def test_socks_outbound_missing_host_dropped(self) -> None:
        # Запись без адреса — не ссылка (молча отбрасывается, не падает).
        item = {"protocol": "socks",
                "settings": {"servers": [{"port": 1080}]}}
        assert links_from_text(json.dumps({"outbounds": [item]})) == []

    def test_freedom_outbound_not_a_link(self) -> None:
        # Служебный outbound (freedom) ссылкой не считается.
        item = {"protocol": "freedom", "tag": "direct"}
        assert links_from_text(json.dumps({"outbounds": [item]})) == []


class TestParseShareLinks:
    def test_mixed_corpus(self) -> None:
        text = "\n".join([
            "# комментарий",
            "",
            SOCKS_LINKS[0],
            "hysteria2://x",
            SOCKS_LINKS[1],
            "wireguard://y",
            "не ссылка",
        ])
        servers = parse_share_links(text)
        assert [item["host"] for item in servers] == [
            "127.0.0.1", "de.example.com"]

    def test_crlf_and_comments(self) -> None:
        text = "socks://h.example.com:1080\r\n#x\r\n\r\n"
        assert len(parse_share_links(text)) == 1

    def test_runtime_error_lists_schemes_sorted(self) -> None:
        text = "hysteria2://x\nwireguard://y\ntuic://z"
        with pytest.raises(RuntimeError) as caught:
            parse_share_links(text)
        assert str(caught.value) == (
            "не удалось разобрать ссылки; неподдерживаемые схемы: "
            "hysteria2, tuic, wireguard")

    def test_unsupported_constant_matches_monolith_set(self) -> None:
        assert SHARE_LINK_UNSUPPORTED == {
            "hysteria2", "hy2", "hysteria", "tuic", "wireguard", "wg"}

    def test_empty_text_is_empty_list(self) -> None:
        assert parse_share_links("") == []
        assert parse_share_links("   \n# только комментарий\n") == []

    def test_parser_errors_propagate(self) -> None:
        # Семантика монолита: ошибка парсера не глотается.
        with pytest.raises(ValueError):
            parse_share_links("vmess://не-база64")


def _load_monolith(monkeypatch):
    # Монолит — linux-CLI (fcntl на уровне модуля): на Windows загрузка
    # невозможна — честный скип (урок CI windows, прогон ee59739).
    monkeypatch.setenv("HOME", "/golden-home-links")
    loader = SourceFileLoader("omavpn_links", str(MONOLITH))
    spec = importlib.util.spec_from_loader("omavpn_links", loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    try:
        loader.exec_module(module)
    except ImportError as exc:
        pytest.skip(f"вендоренный монолит не импортируется на этой платформе: {exc}")
    return module


@pytest.mark.skipif(not MONOLITH.is_file(), reason="нет вендоренного монолита")
class TestSocksEquivalenceWithMonolith:
    """Новая в ядре часть обязана совпадать с монолитом структурно."""

    def test_parse_socks_same_outbound_and_name(self, monkeypatch) -> None:
        module = _load_monolith(monkeypatch)
        for link in SOCKS_LINKS:
            monolith = module._parse_socks(link)
            core = parse_socks(link)
            assert monolith["outbounds"][0] == core["outbound"], link
            assert monolith["remarks"] == core["name"], link
            assert monolith["inbounds"] == module._default_inbounds()

    def test_share_links_line_semantics(self, monkeypatch) -> None:
        # Семантика строк/ошибок монолита на socks-корпусе: тот же список
        # нод (форма конфига у монолита иная — сравниваем имена).
        module = _load_monolith(monkeypatch)
        text = "\n".join(SOCKS_LINKS)
        monolith_names = [module._parse_socks(link)["remarks"]
                          for link in SOCKS_LINKS]
        core_names = [item["name"] for item in parse_share_links(text)]
        assert monolith_names == core_names
