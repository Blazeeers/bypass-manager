"""Постоянные контракты между API и CLI.

Это не временный файл под 4.0.5: проверки закрепляют поведение, которое не
должно откатиться. Каждый тест — регрессия, найденная в 4.0.5 и исправленная
в 4.0.6.
"""

import importlib.machinery
import importlib.util
import json
import subprocess
import sys
from pathlib import Path

import pytest

from omavpn_core import config, paths, profiles
from omavpn_core.api import Api


@pytest.fixture
def cli(sandbox, monkeypatch):
    monkeypatch.setenv("HOME", str(sandbox))
    path = Path(__file__).resolve().parents[1] / "bin" / "omavpn"
    loader = importlib.machinery.SourceFileLoader("omavpn_contract_cli", str(path))
    module = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
    loader.exec_module(module)
    # Делаем сетевые наблюдения детерминированными; правила собирает сам CLI.
    monkeypatch.setattr(module, "telegram_outbound",
                        lambda force=False: {"outbound": "direct"})
    monkeypatch.setattr(module, "bootstrap_doh_ip", lambda: "")
    monkeypatch.setattr(module, "youtube_confirmed", lambda: False)
    return module


def _build(cli):
    return cli.build_singbox(0, cli.settings()["strict_route"], endpoints=([], []))


def test_max_routes_public_smtp_over_vpn(sandbox, cli):
    assert Api(sandbox).call("preset.apply", {"id": "max"})["ok"]
    route = _build(cli)["route"]
    assert not any(587 in r.get("port", []) and r.get("outbound") == "direct" for r in route["rules"])


def test_just_default_outbound_is_direct(sandbox, cli):
    assert Api(sandbox).call("preset.apply", {"id": "just"})["ok"]
    assert _build(cli)["route"]["final"] == "direct"


def test_refilter_off_survives_unrelated_theme_change(sandbox, cli):
    cli.refilter_set(False, restart=False)
    assert cli.refilter_enabled() is False
    assert Api(sandbox).call("theme.set", {"value": "auto"})["ok"]
    assert cli.refilter_enabled() is False


def test_empty_profile_becomes_domain_profile(sandbox):
    api = Api(sandbox)
    profile = api.call("profile.create", {"name": "Test", "kind": "game", "path": "proxy", "domains": []})["profile"]
    updated = api.call("profile.update", {"id": profile["id"], "domains": ["example.org"]})
    assert updated["ok"]
    assert updated["profile"]["process_only"] is False


def test_imported_mtu_reaches_tun(sandbox, cli):
    result = Api(sandbox).call("transfer.import", {"payload": {"version": 1, "settings": {"mtu": 1380}}})
    assert result["applied"] == ["mtu"]
    assert cli.settings()["mtu"] == 1380
    assert _build(cli)["inbounds"][0]["mtu"] == 1380


def test_profile_apply_preserves_concurrent_cli_setting(sandbox, cli, monkeypatch):
    api = Api(sandbox)
    profile = api.call("profile.create", {
        "name": "Test", "kind": "game", "path": "proxy", "domains": ["example.org"],
    })["profile"]
    monkeypatch.setattr(profiles, "_overrides", lambda **kw: ({}, ""))

    def set_route(*args, **kwargs):
        # Между чтением профиля и сохранением enabled второй процесс меняет
        # настройку через штатный writer CLI. Реальные маршруты не трогаем.
        subprocess.run([
            sys.executable, "-c",
            "import runpy,sys; runpy.run_path(sys.argv[1])['set_settings'](strict_route=True)",
            cli.__file__,
        ], check=True, timeout=5)
        return True, ""

    monkeypatch.setattr(profiles, "_route_set", set_route)
    assert api.call("profile.apply", {"id": profile["id"]})["ok"]
    assert cli.settings()["strict_route"] is True


def _write_raw_settings(root, payload: dict) -> None:
    path = paths.settings_path(root)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")


def test_v405_disabled_refilter_survives_upgrade(sandbox, cli):
    """Файл 4.0.5: тема включила блок-лист, старый CLI его выключил.

    На v4.0.6 копия сырых ключей затирала `refilter=false`, и фильтр включался
    сам. После миграции и записи другим компонентом выбор обязан остаться «выкл».
    """
    _write_raw_settings(sandbox, {
        "theme": "auto", "blocked_list_enabled": True, "refilter": False,
    })
    assert config.load_settings(sandbox).data["blocked_list_enabled"] is False
    assert Api(sandbox).call("theme.set", {"value": "dark"})["ok"]
    assert cli.refilter_enabled() is False
    cli.set_settings(strict_route=True)
    assert cli.refilter_enabled() is False
    disk = json.loads(paths.settings_path(sandbox).read_text(encoding="utf-8"))
    assert disk["blocked_list_enabled"] is False
    assert "refilter" not in disk


def test_v405_refilter_only_survives_unrelated_write(sandbox, cli):
    """Только `refilter=false`: запись strict_route не должна добавить true."""
    _write_raw_settings(sandbox, {"refilter": False})
    cli.set_settings(strict_route=True)
    assert cli.refilter_enabled() is False
    disk = json.loads(paths.settings_path(sandbox).read_text(encoding="utf-8"))
    assert disk["blocked_list_enabled"] is False
    assert "refilter" not in disk
