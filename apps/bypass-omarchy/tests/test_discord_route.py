"""Discord: ``discord_via`` управляет маршрутом всего клиента, а не одного домена.

07.12.2026 клиент висел на «подключение»: discord.com был уведён в туннель
оверрайдом, а gateway.discord.gg и cdn.discordapp.com остались в direct-правиле
(DEFAULT_DIRECT_DOMAINS) и молчали SYN-таймаутом. Настройка ``discord_via=vpn``
при этом нигде не читалась при сборке конфига — только в диагностике.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
OMAVPN = REPO_ROOT / "bin" / "omavpn"

# Минимум, без которого клиент не входит в сеть: API, шлюз WebSocket, CDN, медиа.
CLIENT_DOMAINS = (
    "discord.com",
    "discord.gg",
    "discordapp.com",
    "discordapp.net",
    "discordcdn.com",
    "discord.media",
)


@pytest.fixture()
def mod(tmp_path):
    """bin/omavpn как модуль; пути настроек — в песочнице tmp_path.

    Скрипт считает HOME на импорте и OMAVPN_ROOT не знает, поэтому файлы
    настроек и оверрайдов подменяются явно: иначе тест читал бы рабочий
    ~/.config/omavpn и мог сломать живой VPN.
    """
    loader = importlib.machinery.SourceFileLoader("omavpn_discord", str(OMAVPN))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    module.SETTINGS = tmp_path / "settings.json"
    module.ROUTE_OVERRIDES_FILE = tmp_path / "route_overrides.json"
    module.SETTINGS.write_text("{}", encoding="utf-8")
    return module


def _write(module, data: dict) -> None:
    module.SETTINGS.write_text(json.dumps(data), encoding="utf-8")


def test_vpn_puts_whole_client_into_tunnel(mod):
    _write(mod, {"discord_via": "vpn"})
    proxied = set(mod.proxy_domains())
    direct = set(mod.direct_domains())
    for domain in CLIENT_DOMAINS:
        assert domain in proxied, f"{domain} не попал в proxy-правило"
        assert domain not in direct, f"{domain} остался в direct-правиле"


def test_zapret_keeps_client_direct(mod):
    _write(mod, {"discord_via": "zapret"})
    proxied = set(mod.proxy_domains())
    direct = set(mod.direct_domains())
    for domain in CLIENT_DOMAINS:
        assert domain not in proxied
        assert domain in direct


def test_missing_setting_means_zapret(mod):
    _write(mod, {})
    assert "discord.gg" not in set(mod.proxy_domains())
    assert "discord.gg" in set(mod.direct_domains())


def test_direct_override_beats_discord_via_vpn(mod):
    _write(mod, {"discord_via": "vpn"})
    mod.ROUTE_OVERRIDES_FILE.write_text(json.dumps({
        "discord.com": {"path": "direct", "reason": "руками", "ts": 1},
    }), encoding="utf-8")
    proxied = set(mod.proxy_domains())
    direct = set(mod.direct_domains())
    assert "discord.com" not in proxied
    assert "discord.com" in direct
    # Остальные домены клиента решение по одному домену не отменяет.
    assert "discord.gg" in proxied


def test_route_list_shows_setting_as_source(mod):
    _write(mod, {"discord_via": "vpn"})
    rows = {row["domain"]: row for row in mod.route_entries()}
    for domain in CLIENT_DOMAINS:
        assert rows[domain]["path"] == "proxy"
        assert rows[domain]["source"] == "setting"
