"""Регрессии из разбора RC2: TUN, zapret, degraded, tg-ws, auth.

Тесты не запускают реальные VPN/systemctl: только чистые функции и
инъектированные подмены.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
from pathlib import Path

import pytest

from omavpn_core import actions, state as state_mod
from omavpn_core.supervisor import Supervisor

REPO = Path(__file__).resolve().parents[1]


def _load(name: str, relative: str):
    loader = importlib.machinery.SourceFileLoader(name, str(REPO / relative))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture(scope="module")
def cli():
    return _load("omavpn_cli_fix_test", "bin/omavpn")


@pytest.fixture(scope="module")
def status_script():
    return _load("bypass_status_fix_test", "bin/bypass-status")


def test_resolve_server_address_ip_literal(cli):
    assert cli.resolve_server_address("203.0.113.7") == ["203.0.113.7/32"]
    assert cli.resolve_server_address("2001:db8::1") == ["2001:db8::1/128"]


def test_resolve_server_address_resolves_domain(cli, monkeypatch):
    def fake_getaddrinfo(host, port, type=0):
        assert host == "vpn.example"
        return [
            (2, 1, 6, "", ("203.0.113.7", 443)),
            (2, 1, 6, "", ("203.0.113.8", 443)),
            (2, 1, 6, "", ("203.0.113.7", 443)),
        ]

    monkeypatch.setattr(cli.socket, "getaddrinfo", fake_getaddrinfo)
    assert cli.resolve_server_address("vpn.example") == [
        "203.0.113.7/32",
        "203.0.113.8/32",
    ]


def test_server_endpoints_keeps_domain_and_adds_resolved_ip(cli, monkeypatch):
    monkeypatch.setattr(cli, "get_configs", lambda: [{}])
    monkeypatch.setattr(cli, "node_outbounds", lambda cfg: [{"outbound": {}}])
    monkeypatch.setattr(cli, "node_meta", lambda outbound: ("tag", "vpn.example", {}))
    monkeypatch.setattr(
        cli.socket,
        "getaddrinfo",
        lambda host, port, type=0: [(2, 1, 6, "", ("203.0.113.7", 443))],
    )

    ips, domains = cli.server_endpoints(0)
    assert domains == ["vpn.example"]
    assert "203.0.113.7/32" in ips


def test_route_via_tun_detects_tun_and_physical(cli, monkeypatch):
    def fake_run(cmd, timeout):
        assert cmd[:3] == ["ip", "route", "get"] or cmd[:3] == ["ip", "-6", "route"]
        return "203.0.113.7 via 172.19.0.2 dev omavpn0 src 172.19.0.1"

    monkeypatch.setattr(cli, "_run_out", fake_run)
    assert cli.route_via_tun("203.0.113.7") is True

    monkeypatch.setattr(
        cli, "_run_out",
        lambda cmd, timeout: "203.0.113.7 via 192.168.1.1 dev eth0 src 192.168.1.5",
    )
    assert cli.route_via_tun("203.0.113.7") is False


def test_zapret_start_ignores_active_tun(monkeypatch):
    # VPN и системный zapret больше не блокируют друг друга (4.0.1): проверки
    # «omavpn0 поднят» в действии нет, запуск идёт обычным путём.
    monkeypatch.setattr(actions.paths, "_is_sandbox", lambda root: False)
    monkeypatch.setattr(
        actions.os.path, "exists", lambda path: path == "/sys/class/net/omavpn0")
    calls = []

    class _Done:
        returncode = 0
        stdout = ""
        stderr = ""

    def fake_run(command, timeout=0):
        calls.append(list(command))
        return _Done()

    monkeypatch.setattr(actions, "_run_command", fake_run)

    result = actions.zapret("start")
    assert result["ok"] is True
    assert "note" not in result and "error" not in result
    assert calls and calls[0][0] == "systemctl"


def test_on_ignores_active_zapret(cli, monkeypatch, tmp_path):
    """Активный zapret не мешает `on`: ни отказа, ни предупреждения."""
    (tmp_path / "xray").write_text("")
    (tmp_path / "sing-box").write_text("")
    monkeypatch.setattr(cli, "ensure_dirs", lambda: None)
    monkeypatch.setattr(cli, "settings", lambda: {
        "mode": "tun", "profile_index": 0, "node_index": -1,
        "stack": "gvisor", "strict_route": False,
    })
    monkeypatch.setattr(cli, "XRAY_BIN", tmp_path / "xray")
    monkeypatch.setattr(cli, "SB_BIN", tmp_path / "sing-box")
    monkeypatch.setattr(cli, "RUNTIME", tmp_path / "state.json")
    monkeypatch.setattr(cli, "XRAY_CFG", tmp_path / "xray.json")
    monkeypatch.setattr(cli, "SB_CFG", tmp_path / "singbox.json")
    monkeypatch.setattr(cli, "XRAY_PID", tmp_path / "xray.pid")
    monkeypatch.setattr(cli, "SB_PID", tmp_path / "singbox.pid")
    monkeypatch.setattr(cli, "XRAY_LOG", tmp_path / "xray.log")
    monkeypatch.setattr(cli, "SB_LOG", tmp_path / "singbox.log")
    # systemctl is-active отвечал бы active: ядро не должно это спрашивать.
    monkeypatch.setattr(cli, "_run_out", lambda cmd, timeout: "active")
    warned = []
    monkeypatch.setattr(cli, "warn", warned.append)
    monkeypatch.setattr(cli, "get_configs", lambda: [{"outbounds": [{"tag": "proxy"}]}])
    monkeypatch.setattr(cli, "check_profile", lambda index: 0)
    monkeypatch.setattr(cli, "check_node", lambda profile, node: -1)
    monkeypatch.setattr(cli, "node_outbounds", lambda profile: [{"tag": "proxy"}])
    monkeypatch.setattr(cli, "nodes", lambda profile: [{"tag": "proxy"}])
    monkeypatch.setattr(cli, "build_xray", lambda profile, node: {"outbounds": []})
    monkeypatch.setattr(cli, "validate", lambda *a, **k: "")
    monkeypatch.setattr(cli, "server_endpoints", lambda profile: ([], []))
    monkeypatch.setattr(cli, "build_singbox", lambda *a, **k: {
        "inbounds": [{"stack": "gvisor"}], "outbounds": [],
    })
    monkeypatch.setattr(cli, "save_singbox_config", lambda cfg: "")
    monkeypatch.setattr(cli, "set_settings", lambda **k: None)
    monkeypatch.setattr(cli, "wait_default_route", lambda: True)
    monkeypatch.setattr(cli, "_cmd_off", lambda *a, **k: {"ok": True})
    monkeypatch.setattr(cli, "spawn", lambda *a, **k: object())
    monkeypatch.setattr(cli, "wait_port", lambda *a, **k: True)
    monkeypatch.setattr(cli, "wait_iface", lambda *a, **k: True)
    monkeypatch.setattr(cli, "_listen_inodes", lambda port: set())
    monkeypatch.setattr(cli, "log_tail", lambda *a, **k: "")
    monkeypatch.setattr(cli, "_proxy_ok", lambda *a, **k: True)
    monkeypatch.setattr(cli, "_tun_ok", lambda *a, **k: True)
    monkeypatch.setattr(cli, "stop_proc", lambda *a, **k: None)
    monkeypatch.setattr(cli, "profiles", lambda: [{"name": "p0"}])
    monkeypatch.setattr(cli, "_session_on", lambda *a, **k: None)

    result = cli._cmd_on(0, -1, "tun")
    assert result["ok"] is True and result["running"] is True
    assert not any("zapret" in text for text in warned)


def test_supervisor_clears_old_degraded_on_success(sandbox):
    snapshot = state_mod.load_state()
    snapshot["degraded"] = ["bypass_status"]
    state_mod.save_state(snapshot)

    def collector(settings, health=False):
        return {
            "vpn": {"installed": True, "state": "on", "mode": "tun"},
            "zapret": {"installed": True, "service": "inactive"},
            "tgwsproxy": {"running": True},
            "health": {"checked": 100, "verdict": "ok", "items": []},
            "route_audit": {},
            "routes": {},
            "refilter": {},
            "updates": {},
            "direct": {},
            "degraded": [],
        }

    supervisor = Supervisor(
        refresh=0.1,
        status_interval=0.1,
        status_enabled=True,
        health_enabled=False,
        traffic_enabled=False,
        activity_interval=99999,
        collector=collector,
    )
    supervisor.tick(now=100.0)
    assert state_mod.load_state()["degraded"] == []


def test_tgws_proxy_is_unverified_when_telegram_goes_via_tun(
    status_script, sandbox, monkeypatch,
):
    monkeypatch.setattr(status_script, "HOME", str(sandbox))
    cfg = sandbox / ".config" / "omavpn"
    cfg.mkdir(parents=True, exist_ok=True)
    (cfg / "process_overrides.json").write_text(
        json.dumps({"telegram": {"path": "proxy"}}), encoding="utf-8"
    )
    monkeypatch.setattr(status_script, "_tgws_pids", lambda: [123])
    monkeypatch.setattr(status_script, "port_open", lambda port: True)
    monkeypatch.setattr(status_script, "tgws_reachable", lambda: {"reachable": False})
    monkeypatch.setattr(status_script, "_tgws_churn", lambda pids, log: {})

    result = status_script.tgwsproxy_status(tun_running=True)
    assert result["working"] is None
    assert "не проверена" in result["reason"]


def test_preferred_bin_prefers_user_xray(tmp_path, cli, monkeypatch):
    """xray — из пользовательского BIN (его обновляет панель), root — fallback.

    Матрица: обе копии / только user / только system / user не исполняемый.
    sing-box остаётся на прежнем контракте: root-копия с caps приоритетна.
    """
    system = tmp_path / "system"
    user = tmp_path / "user"
    system.mkdir()
    user.mkdir()
    for directory in (system, user):
        for name in ("xray", "sing-box"):
            path = directory / name
            path.write_text("#!/bin/sh\n", encoding="utf-8")
            path.chmod(0o755)
    monkeypatch.setattr(cli, "SYSTEM_BIN", system)
    monkeypatch.setattr(cli, "BIN", user)
    monkeypatch.setattr(cli, "_has_file_caps", lambda path: path == system / "sing-box")

    # Обе копии: рабочий xray — пользовательский, sing-box — root с caps.
    assert cli._preferred_bin("xray") == user / "xray"
    assert cli._preferred_bin("sing-box") == system / "sing-box"

    # Только system/xray — fallback на root-копию.
    (user / "xray").unlink()
    assert cli._preferred_bin("xray") == system / "xray"

    # Только user/xray — системная не перебивает рабочую копию.
    (system / "xray").unlink()
    (user / "xray").write_text("#!/bin/sh\n", encoding="utf-8")
    (user / "xray").chmod(0o755)
    assert cli._preferred_bin("xray") == user / "xray"

    # Ни одной рабочей копии — отдаём пользовательский путь для диагностики.
    (user / "xray").unlink()
    assert cli._preferred_bin("xray") == user / "xray"

    # Не исполняемый пользовательский файл не выбран, пока есть системный.
    (user / "xray").write_text("#!/bin/sh\n", encoding="utf-8")
    (system / "xray").write_text("#!/bin/sh\n", encoding="utf-8")
    (system / "xray").chmod(0o755)
    assert cli._preferred_bin("xray") == system / "xray"

    # Без caps на root-owned sing-box — откат на пользовательский бинарник.
    monkeypatch.setattr(cli, "_has_file_caps", lambda path: False)
    assert cli._preferred_bin("sing-box") == user / "sing-box"


def test_xray_asset_dir_prefers_full_asset_set(tmp_path, cli, monkeypatch):
    """Комплект geosite+geoip важнее порядка: root без dat не перебивает user."""
    system = tmp_path / "system"
    user = tmp_path / "user"
    system.mkdir()
    user.mkdir()
    monkeypatch.setattr(cli, "SYSTEM_BIN", system)
    monkeypatch.setattr(cli, "BIN", user)
    # Рабочий xray — пользовательский, но базы лежат только в системном каталоге
    # и неполные: полного комплекта нет нигде — прежний фолбэк (одна база).
    (user / "xray").write_text("#!/bin/sh\n", encoding="utf-8")
    (user / "xray").chmod(0o755)
    monkeypatch.setattr(cli, "XRAY_BIN", user / "xray")
    (system / "geoip.dat").write_text("geoip", encoding="utf-8")
    assert cli._xray_asset_dir() == system

    (system / "geosite.dat").write_text("geosite", encoding="utf-8")
    assert cli._xray_asset_dir() == system

    # Полный комплект в пользовательском каталоге — он и выигрывает.
    (user / "geoip.dat").write_text("geoip", encoding="utf-8")
    (user / "geosite.dat").write_text("geosite", encoding="utf-8")
    assert cli._xray_asset_dir() == user


def test_update_component_refuses_missing_sha(tmp_path):
    from omavpn_core import updater

    called = []
    result = updater.update_component(
        "zapret",
        root=tmp_path,
        url="https://example.invalid/zapret.zip",
        sha256="",
        downloader=lambda *a, **k: called.append("download"),
        installer=lambda *a, **k: called.append("install"),
    )
    assert result["ok"] is False
    assert "sha256" in result["errors"]["zapret"]
    assert called == []


def test_agent_unit_keeps_vpn_on_restart():
    unit = (REPO / "system" / "omavpn-agent.service").read_text(encoding="utf-8")
    assert "KillMode=process" in unit


def test_installer_ships_root_owned_binaries_and_uses_them_in_hook():
    install = (REPO / "install.sh").read_text(encoding="utf-8")
    assert "/usr/local/libexec/omavpn" in install
    assert 'setcap cap_net_admin,cap_net_raw+ep "$sys_bin/sing-box"' in install
    assert "omavpn-net-rebuild" in install
    hook = (REPO / "system" / "95-omavpn-net").read_text(encoding="utf-8")
    assert "omavpn-net-rebuild.service" in hook
    assert "runuser" in hook


@pytest.fixture(scope="module")
def updater_cli():
    return _load("omavpn_updater_fix_test", "bin/omavpn-updater")


def test_release_ref_pins_tag_and_commit(updater_cli, monkeypatch):
    sha = "a" * 40

    def fake_http(url, api=False):
        if url == updater_cli.RELEASES_API:
            return json.dumps([
                {"tag_name": "v9.9.9", "draft": True},
                {"tag_name": "v4.0.0-rc.2", "draft": False},
            ])
        if url.startswith(updater_cli.COMMIT_BY_REF):
            return json.dumps({"sha": sha})
        return ""

    monkeypatch.setattr(updater_cli, "_http_text", fake_http)
    assert updater_cli._release_ref() == ("v4.0.0-rc.2", sha)


def test_release_ref_requires_release(updater_cli, monkeypatch):
    monkeypatch.setattr(updater_cli, "_http_text", lambda url, api=False: "[]")
    assert updater_cli._release_ref() == ("", "")


def test_gather_updates_uses_release_commit_for_manifest_and_install(
    updater_cli, sandbox, monkeypatch,
):
    sha = "b" * 40
    seen = []

    def fake_http(url, api=False):
        if url == updater_cli.RELEASES_API:
            return json.dumps([{"tag_name": "v4.0.0-rc.2", "draft": False}])
        if url.startswith(updater_cli.COMMIT_BY_REF):
            return json.dumps({"sha": sha})
        seen.append(url)
        if url.endswith("/manifest.json"):
            return json.dumps({"version": "4.0.1"})
        if url.endswith("/install.sh"):
            return 'XRAY_VER="26.3.27"\nSB_VER="1.14.1"\n'
        return ""

    monkeypatch.setattr(updater_cli, "_http_text", fake_http)
    monkeypatch.setattr(updater_cli, "_gh_latest", lambda repo: "1.0.0")
    monkeypatch.setattr(updater_cli, "_components_meta", lambda: {})
    monkeypatch.setattr(updater_cli, "_bin_version", lambda *a, **k: "1.0.0")
    monkeypatch.setattr(updater_cli, "HOME", str(sandbox))
    monkeypatch.setattr(updater_cli, "PLUGIN_DIR", str(sandbox / "plugin"))
    monkeypatch.setattr(updater_cli, "SHARE_BIN", str(sandbox / "bin"))
    monkeypatch.setattr(updater_cli, "SYSTEM_BIN", str(sandbox / "sysbin"))

    updates = updater_cli._gather_updates()
    raw = f"{updater_cli.RAW_BY_SHA}{sha}"
    assert f"{raw}/manifest.json" in seen
    assert f"{raw}/install.sh" in seen
    assert updates["widget"]["release"] == "v4.0.0-rc.2"


def test_engine_path_matches_runtime_contract(sandbox, monkeypatch):
    """Проверка версий выбирает файл по контракту рантайма, а не по isfile.

    xray — user, если исполняем, иначе system; sing-box — system только с
    security.capability, иначе пользовательский.
    """
    mod = _load("omavpn_updater_engine_path", "bin/omavpn-updater")
    share = sandbox / "share-bin"
    system = sandbox / "sysbin"
    share.mkdir()
    system.mkdir()
    monkeypatch.setattr(mod, "SHARE_BIN", str(share))
    monkeypatch.setattr(mod, "SYSTEM_BIN", str(system))
    monkeypatch.setattr(mod, "_has_file_caps", lambda path: False)

    # Только root-копии, обе исполняемы: xray fallback на систему, sing-box
    # без caps не годится для TUN — берём пользовательский путь.
    for name in ("xray", "sing-box"):
        (system / name).write_text("", encoding="utf-8")
        (system / name).chmod(0o755)
    assert mod._engine_path("xray") == str(system / "xray")
    assert mod._engine_path("sing-box") == str(share / "sing-box")

    # Системный sing-box с caps — рабочий путь он.
    monkeypatch.setattr(mod, "_has_file_caps", lambda path: path == str(system / "sing-box"))
    assert mod._engine_path("sing-box") == str(system / "sing-box")

    # Пользовательский xray не исполняем — рабочим остаётся системный.
    user_xray = share / "xray"
    user_xray.write_text("", encoding="utf-8")
    user_xray.chmod(0o644)
    assert mod._engine_path("xray") == str(system / "xray")

    # Исполняемый пользовательский xray перебивает системный.
    user_xray.chmod(0o755)
    assert mod._engine_path("xray") == str(share / "xray")

    # Ничего нет — путь называет каталог, который проверяли (для ошибки).
    user_xray.unlink()
    (system / "xray").unlink()
    assert mod._engine_path("xray") == str(share / "xray")


# --------------------------------------------------------------------------- #
# Путь "default" в статусе: это final сценария, а не отдельное правило
# --------------------------------------------------------------------------- #

def _write_omavpn_settings(home: Path, text: str) -> None:
    conf = home / ".config" / "omavpn"
    conf.mkdir(parents=True, exist_ok=True)
    (conf / "settings.json").write_text(text, encoding="utf-8")


@pytest.mark.parametrize("settings_text,expected", [
    (None, "direct"),                       # файла нет — сценарий по умолчанию
    ("{не json", "direct"),                 # битый файл не роняет аудит
    ('{"routing_mode": "normal"}', "direct"),
    ('{"routing_mode": "all"}', "proxy"),
])
def test_default_path_follows_routing_mode(
        status_script, sandbox, monkeypatch, settings_text, expected):
    """`default` — не «ничего не выбрано», а final: direct в normal, proxy в all."""
    monkeypatch.setattr(status_script, "HOME", str(sandbox))
    if settings_text is not None:
        _write_omavpn_settings(sandbox, settings_text)
    assert status_script._effective_path("default") == expected
    # Явные пути режимом не переписываются.
    assert status_script._effective_path("proxy") == "proxy"
    assert status_script._effective_path("direct") == "direct"


@pytest.mark.parametrize("settings_text,expected", [
    (None, 0),
    ("{не json", 0),
    ('{"routing_mode": "normal"}', 0),
    ('{"routing_mode": "all"}', 1080),
])
def test_probe_transport_for_default_path_follows_routing_mode(
        status_script, sandbox, monkeypatch, settings_text, expected):
    """Проба `default` идёт через SOCKS только когда final = proxy.

    Иначе в режиме «всё через VPN» аудит мерил бы домен напрямую, видел ложный
    провал и дёргал маршруты перезапусками.
    """
    monkeypatch.setattr(status_script, "HOME", str(sandbox))
    if settings_text is not None:
        _write_omavpn_settings(sandbox, settings_text)
    assert status_script._path_socks("default", 1080) == expected
    # direct — всегда «как есть», proxy — всегда через SOCKS, режим не важен.
    assert status_script._path_socks("direct", 1080) == 0
    assert status_script._path_socks("proxy", 1080) == 1080
    assert status_script._path_socks("default", 0) == 0
