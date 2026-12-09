"""PR #2: CLI/health contracts without live services or privileged commands."""

import json
import subprocess

import pytest

from test_fix_tun_health import REPO, _load


@pytest.fixture
def vpn(sandbox, monkeypatch):
    monkeypatch.setenv("HOME", str(sandbox))
    monkeypatch.setenv("OMAVPN_SYSTEM_BIN", str(sandbox / "system-bin"))
    mod = _load("omavpn_pr2", "bin/omavpn")
    monkeypatch.setattr(mod.os, "umask", lambda mode: None)
    for binary in (mod.XRAY_BIN, mod.SB_BIN):
        assert binary.is_relative_to(sandbox)
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.touch()
    mod.ensure_dirs()
    mod.set_settings(mode="tun", stack="system")
    mod._session_on(0, -1, "tun")
    mod.save_json(mod.RUNTIME, {"running": True, "mode": "tun"})
    stubs = {
        "_run_out": lambda *a: "inactive",
        "get_configs": lambda: [{}],
        "node_outbounds": lambda cfg: [{}],
        "nodes": lambda profile: [{}],
        "build_xray": lambda *a: {},
        "validate": lambda *a, **k: "",
        "server_endpoints": lambda profile: ([], []),
        "telegram_outbound": lambda: {"outbound": "direct"},
        "refilter_rules": lambda: ([], []),
        "proxy_domains": lambda: [],
        "direct_domains": lambda *a, **k: [],
        "bootstrap_doh_ip": lambda: "",
        "save_singbox_config": lambda cfg: "",
        "wait_default_route": lambda: True,
        "stop_proc": lambda *a: None,
        "spawn": lambda *a, **k: object(),
        "wait_port": lambda *a: True,
        # 10810 может слушать настоящий Xray машины разработчика — тест не
        # должен зависеть от этого (проверка свободного порта в `_cmd_on`).
        "_listen_inodes": lambda port: set(),
        "wait_iface": lambda *a: True,
        "_proxy_ok": lambda: True,
        "_tun_ok": lambda: True,
        "route_via_tun": lambda cidr: False,
        "profiles": lambda: [{"name": "fixture"}],
    }
    for name, stub in stubs.items():
        monkeypatch.setattr(mod, name, stub)
    return mod


def test_restart_proceeds_with_active_zapret(vpn, monkeypatch, capsys):
    """4.0.1: активный zapret — не повод отказывать в restart/on."""
    monkeypatch.setattr(vpn, "_run_out", lambda *a: "active")

    vpn.main(["--json", "restart"])
    out = json.loads(capsys.readouterr().out)
    assert out["ok"] is True and out["running"] is True
    assert "zapret" not in json.dumps(out).lower()


@pytest.mark.parametrize("command, fails, state_at_spawn", [
    ("restart", False, "off"),
    ("restart", True, "off"),
    ("on", True, "on"),
])
def test_session_boundary_at_spawn(vpn, monkeypatch, command, fails, state_at_spawn):
    old = vpn._session_read()
    seen = []

    def spawn(*args, **_kwargs):
        seen.append(vpn._session_read()["state"])
        if fails:
            raise RuntimeError("mock launch failure")
        return object()

    monkeypatch.setattr(vpn, "spawn", spawn)
    if fails:
        with pytest.raises(SystemExit) as exc:
            vpn.main(["--json", command])
        assert exc.value.code == 1
    else:
        assert vpn.main(["--json", command]) == 0
    assert seen and set(seen) == {state_at_spawn}
    new = vpn._session_read()
    if fails:
        assert new["state"] == state_at_spawn and new["generation"] == old["generation"]
    else:
        assert new["state"] == "on" and new["generation"] != old["generation"]


@pytest.mark.parametrize("failure", ["no-interface", "no-traffic"])
def test_fallback_reuses_endpoint_snapshot(vpn, monkeypatch, failure):
    answers = iter([(["203.0.113.7/32"], ["vpn.example"]),
                    (["203.0.113.8/32"], ["other.example"])])
    looked_up, configs, checked = [], [], []

    def endpoints(profile):
        looked_up.append(profile)
        return next(answers)

    monkeypatch.setattr(vpn, "server_endpoints", endpoints)
    monkeypatch.setattr(vpn, "save_singbox_config", lambda cfg: configs.append(cfg) or "")
    monkeypatch.setattr(vpn, "route_via_tun", lambda cidr: checked.append(cidr) or False)
    attempts = iter([False, True])
    if failure == "no-interface":
        monkeypatch.setattr(vpn, "wait_iface", lambda *a: next(attempts))
    else:
        monkeypatch.setattr(vpn, "_tun_ok", lambda: next(attempts))

    assert vpn.cmd_on(None, None, None)["ok"]
    assert looked_up == [0], "fallback не должен разрешать адрес сервера повторно"
    assert checked == ["203.0.113.7/32"]
    assert [cfg["inbounds"][0]["stack"] for cfg in configs] == ["system", "gvisor"]
    for cfg in configs:
        assert "203.0.113.7/32" in cfg["inbounds"][0]["route_exclude_address"]
        assert any("vpn.example" in rule.get("domain", []) for rule in cfg["dns"]["rules"])


@pytest.mark.parametrize("running, mode, working, reason", [
    # Прямой Telegram заблокирован провайдером — это не поломка моста:
    # настроенный путь и доступность напрямую работу моста не подтверждают.
    (False, "tun", None, "прямой Telegram недоступен"),
    (True, "proxy", None, "прямой Telegram недоступен"),
    (True, "tun", None, "не проверена"),
], ids=["off", "proxy", "tun"])
def test_proxy_setting_does_not_confirm_bridge(sandbox, monkeypatch, running, mode, working, reason):
    status = _load("bypass_status_pr2", "bin/bypass-status")
    monkeypatch.setattr(status, "HOME", str(sandbox))
    config = sandbox / ".config/omavpn/process_overrides.json"
    config.parent.mkdir(parents=True)
    config.write_text(json.dumps({"telegram": {"path": "proxy"}}))

    def http(url, *args):
        assert "api.telegram.org" not in url, "не пробуем Bot API при слушающем мосте"
        return 200, 0, ""

    stubs = {
        "resolve_cli": lambda: (str(sandbox), "fixture"),
        "wan_iface": lambda: "fixture0",
        "agent_vpn_selecting": lambda: False,
        "vpn_status": lambda cli: {"installed": True, "running": running, "mode": mode},
        "zapret_status": lambda iface: {"mode": "off"},
        "_tgws_pids": lambda: [123],
        "port_open": lambda port: True,
        "tgws_reachable": lambda: {"reachable": False},
        "_tgws_churn": lambda *a: {},
        "youtube_status": lambda **kw: {"ok": True},
        "_http": http,
        "socks_port": lambda app: 10808,
        "_proxy_port": lambda app: 10809,
        "run": lambda *a, **kw: "200",
    }
    for name in ("direct_status", "cached_updates", "cached_youtube",
                 "cached_health", "cached_route_audit", "read_vpn_test"):
        stubs[name] = lambda app: {}
    for name, stub in stubs.items():
        monkeypatch.setattr(status, name, stub)

    bridge = status.collect(False)["tgwsproxy"]
    assert bridge["working"] is working
    assert reason in bridge["reason"]
    items, health = status.health_items(str(sandbox), "fixture")
    assert health["tgwsproxy"]["working"] is working
    selected = {row["id"]: row for row in items}
    for name in ("telegram", "tgwsproxy"):
        assert selected[name]["state"] == "idle"
        assert reason in selected[name]["detail"]


ROOT_FILES = [
    "/etc/NetworkManager/dispatcher.d/95-omavpn-net",
    "/usr/lib/systemd/system-sleep/omavpn-net",
    "/usr/local/libexec/omavpn/omavpn",
    "/usr/local/libexec/omavpn/xray",
    "/usr/local/libexec/omavpn/sing-box",
    "/etc/polkit-1/rules.d/49-omavpn.rules",
]


def test_health_summary_only_lists_confirmed_checks(sandbox, monkeypatch):
    status = _load("bypass_status_pr2_summary", "bin/bypass-status")
    monkeypatch.setattr(status, "HEALTH_LOCK", str(sandbox / "health.lock"))
    monkeypatch.setattr(status, "resolve_cli", lambda: ("", ""))
    items = [
        {"id": "vpn", "name": "VPN", "state": "ok"},
        {"id": "telegram", "name": "Telegram API", "state": "idle"},
        {"id": "tgwsproxy", "name": "tg-ws-proxy", "state": "idle"},
        {"id": "youtube", "name": "YouTube", "state": "ok"},
    ]
    monkeypatch.setattr(status, "health_items", lambda *a: (items, {}))

    health = status.run_health(heal_vpn=False)
    assert health["verdict"] == "ok"
    assert health["summary"] == "работает: VPN, YouTube"
    assert health["items"] == items


@pytest.fixture
def mock_uninstall(tmp_path):
    """Empty PATH except logging stubs: no real rm, pkexec, ps or systemctl."""
    fakebin = tmp_path / "bin"
    fakebin.mkdir()
    home = tmp_path / "home"
    cli = home / ".local/bin/omavpn"
    cli.parent.mkdir(parents=True)
    log = tmp_path / "calls"
    # Redirect the absolute system CLI fallback as well as HOME: no test may
    # execute a system copy, even when the fake user CLI is absent.
    script = tmp_path / "uninstall.sh"
    sys_bin = tmp_path / "system-bin"
    source = (REPO / "uninstall.sh").read_text()
    system_assignment = "SYS_BIN=/usr/local/libexec/omavpn"
    assert source.count(system_assignment) == 1
    script.write_text(source.replace(system_assignment, f'SYS_BIN="{sys_bin}"'))
    stub = """#!/bin/bash
name=${0##*/}
{ printf '%s' "$name"; printf '\\t%s' "$@"; printf '\\n'; } >> "$CALLS"
case "$name:$*" in
    omavpn:off) exit "$OFF_RC" ;;
    ps:*) printf '%s\\n' "$PS_OUTPUT" ;;
    'systemctl:--user stop omavpn-refilter.service')
        [[ "$REFILTER_ACTIVE" = 0 ]] || exit 1
        exit "$UNITS_MISSING" ;;
    'systemctl:--user show -p ActiveState --value omavpn-refilter.service')
        if [[ "$REFILTER_ACTIVE" = 1 ]]; then printf 'active\\n'; else printf 'inactive\\n'; fi ;;
    systemctl:*disable*|systemctl:*stop*) exit "$UNITS_MISSING" ;;
    systemctl:*LoadState*) printf 'not-found\\n' ;;
    systemctl:*ActiveState*) printf 'inactive\\n' ;;
    rm:*--\\ /etc/*|rm:*--\\ "$SYS_BIN"/*) exit 1 ;;
    rm:"-f $HOME/.local/bin/omavpn")
        if [[ -f "$HOME/.local/bin/omavpn" ]]; then
            /usr/bin/unlink "$HOME/.local/bin/omavpn"
        fi ;;
    timeout:*) shift; "$@" ;;
    pkexec:*) exit "$PKEXEC_RC" ;;
esac
"""
    for path in [cli, *(fakebin / name for name in
                        ("systemctl", "rm", "ps", "timeout", "pkexec"))]:
        path.write_text(stub)
        path.chmod(0o700)

    def run(pkexec_rc, *, off_rc=0, ps_output="", units_missing=False, refilter_active=False):
        log.write_text("")
        result = subprocess.run(
            ["/bin/bash", str(script)], timeout=5,
            capture_output=True, text=True, cwd=tmp_path,
            env={"PATH": str(fakebin), "HOME": str(home), "CALLS": str(log),
                 "DBUS_SESSION_BUS_ADDRESS": f"unix:path={tmp_path}/no-bus",
                 "PKEXEC_RC": str(pkexec_rc), "OFF_RC": str(off_rc),
                 "PS_OUTPUT": ps_output.replace("/usr/local/libexec/omavpn", str(sys_bin))
                 .replace("$HOME", str(home)), "SYS_BIN": str(sys_bin),
                 "UNITS_MISSING": str(int(units_missing)),
                 "REFILTER_ACTIVE": str(int(refilter_active))},
        )
        calls = log.read_text().replace(str(sys_bin), "/usr/local/libexec/omavpn")
        return result, [line.split("\t") for line in calls.splitlines()], home

    return run


def test_uninstall_removes_triggers_before_stopping_worker_and_deleting(mock_uninstall):
    result, calls, home = mock_uninstall(0)
    assert result.returncode == 0, result.stderr
    hooks = calls.index(["pkexec", "rm", "-f", "--", *ROOT_FILES[:2]])
    binaries = calls.index(["pkexec", "rm", "-f", "--", *ROOT_FILES[2:]])
    worker = calls.index(["systemctl", "--user", "stop", "omavpn-net-rebuild.service"])
    off = calls.index(["omavpn", "off"])
    for name in ("omavpn-route-audit", "omavpn-route-recheck"):
        timer = calls.index(["systemctl", "--user", "disable", "--now", name + ".timer"])
        svc = calls.index(["systemctl", "--user", "stop", name + ".service"])
        assert timer < svc < off
    user_rm = [i for i, call in enumerate(calls)
               if call[0] == "rm" and any(arg.startswith(f"{home}/") for arg in call)]
    assert user_rm and hooks < worker < off < binaries < min(user_rm)
    for path in (".config/systemd/user/omavpn-net-rebuild.service",
                 ".local/bin/omavpn-net-rebuild"):
        assert any(str(home / path) in calls[i] for i in user_rm)


def test_uninstall_stops_refilter_between_disabling_timer_and_off(mock_uninstall):
    result, calls, _ = mock_uninstall(0)
    assert result.returncode == 0, result.stderr
    disable = calls.index(["systemctl", "--user", "disable", "--now", "omavpn-refilter.timer"])
    stop = calls.index(["systemctl", "--user", "stop", "omavpn-refilter.service"])
    assert disable < stop < calls.index(["omavpn", "off"])


def test_uninstall_aborts_if_refilter_cannot_stop_and_is_active(mock_uninstall):
    result, calls, home = mock_uninstall(0, refilter_active=True)
    assert result.returncode == 1
    assert "Не удалось остановить omavpn-refilter.service" in result.stderr
    assert ["systemctl", "--user", "show", "-p", "ActiveState", "--value",
            "omavpn-refilter.service"] in calls
    assert not any(call[0] in ("omavpn", "rm", "pkexec") for call in calls)
    assert (home / ".local/bin/omavpn").exists()


def test_uninstall_pkexec_refusal_preserves_user_files(mock_uninstall):
    result, calls, home = mock_uninstall(126)
    assert result.returncode == 1
    assert ["pkexec", "rm", "-f", "--", *ROOT_FILES[:2]] in calls
    assert "Пользовательские файлы не удалены" in result.stderr
    assert ["omavpn", "off"] not in calls
    assert not any(call[0] == "rm" and any(arg.startswith(f"{home}/") for arg in call)
                   for call in calls)


@pytest.mark.parametrize("off_rc, ps_output", [
    (1, ""),
    (0, "/usr/local/libexec/omavpn/sing-box run -c /mock/config.json"),
    (0, "$HOME/.local/share/omavpn/bin/xray run -c /mock/config.json"),
])
def test_uninstall_unconfirmed_off_preserves_files(mock_uninstall, off_rc, ps_output):
    result, calls, home = mock_uninstall(0, off_rc=off_rc, ps_output=ps_output)
    assert result.returncode == 1
    assert "Пользовательские файлы не удалены" in result.stderr
    assert ["pkexec", "rm", "-f", "--", *ROOT_FILES[2:]] not in calls
    assert not any(call[0] == "rm" and any(arg.startswith(f"{home}/") for arg in call)
                   for call in calls)


def test_uninstall_can_run_again_without_cli_or_units(mock_uninstall):
    first, first_calls, home = mock_uninstall(0)
    assert first.returncode == 0, first.stderr
    assert ["omavpn", "off"] in first_calls
    assert not (home / ".local/bin/omavpn").exists()

    second, calls, _ = mock_uninstall(0, units_missing=True)
    assert second.returncode == 0, second.stderr
    assert not any(call[0] == "omavpn" for call in calls)
    assert any(call[0] == "ps" for call in calls)


# --- youtube check: пропущенная медиа-проба --------------------------------

WAN_IP = "192.0.2.2"
PAGE_BODY = "<html><body>youtube ytimg</body></html>"


def _youtube_probe(monkeypatch):
    """bin/omavpn без сети: проба идёт «через WAN», медиа подменяется в тесте."""
    mod = _load("omavpn_youtube_skip", "bin/omavpn")
    monkeypatch.setattr(mod, "zapret_service_active", lambda: True)
    monkeypatch.setattr(mod, "_strategy_mode", lambda: None)
    monkeypatch.setattr(mod, "youtube_path_now",
                        lambda: {"path": "proxy", "source": "final"})
    monkeypatch.setattr(mod, "youtube_group_state", lambda over=None: {
        "group": ["youtube.com"], "proxied": ["youtube.com"],
        "ours": [], "zapret_active": True})
    monkeypatch.setattr(mod, "_youtube_wan", lambda: ("eth0", "net-1"))
    monkeypatch.setattr(mod, "_wan_ipv4", lambda iface: WAN_IP)
    return mod


def _http_stub(mod, *, page, icon, cdn):
    replies = {mod.YOUTUBE_PAGE_URL: page, mod.YOUTUBE_ICON_URL: icon,
               mod.YOUTUBE_CDN_URL: cdn}
    return lambda url, *a, **k: dict(replies[url])


def _page_ok(**over):
    data = {"code": 200, "ctype": "text/html", "size": 40_000,
            "local_ip": WAN_IP, "body": PAGE_BODY}
    data.update(over)
    return data


def _skip_media():
    return {"ok": False, "skip": True, "code": 0, "size": 0, "local_ip": "",
            "why": "yt-dlp не установлен"}


def test_youtube_check_media_skip_trusts_page_and_icon(monkeypatch):
    mod = _youtube_probe(monkeypatch)
    monkeypatch.setattr(mod, "_yt_media_probe", lambda iface: _skip_media())
    monkeypatch.setattr(mod, "_probe_http", _http_stub(
        mod, page=_page_ok(),
        icon={"code": 200, "ctype": "image/png", "size": 2048,
              "local_ip": WAN_IP, "body": ""},
        cdn={"code": 204, "ctype": "", "size": 0, "local_ip": WAN_IP, "body": ""}))
    res = mod.youtube_direct_ok()
    assert res["probed"] is True
    assert res["media_skipped"] is True
    assert res["direct_ok"] is True, res["reason"]
    assert "не проверялся" in res["checks"]["cdn"]
    assert "CDN" in res["reason"], "пропуск медиа-пробы должен быть виден в reason"


@pytest.mark.parametrize("dead,reason_part", [
    ("page", "страница"),
    ("icon", "фавикон"),
])
def test_youtube_check_media_skip_still_needs_live_page_and_icon(
        monkeypatch, dead, reason_part):
    mod = _youtube_probe(monkeypatch)
    monkeypatch.setattr(mod, "_yt_media_probe", lambda iface: _skip_media())
    page = _page_ok(code=0, size=0, local_ip="", body="") if dead == "page" else _page_ok()
    icon = ({"code": 0, "ctype": "", "size": 0, "local_ip": "", "body": ""}
            if dead == "icon" else
            {"code": 200, "ctype": "image/png", "size": 2048,
             "local_ip": WAN_IP, "body": ""})
    monkeypatch.setattr(mod, "_probe_http", _http_stub(
        mod, page=page, icon=icon,
        cdn={"code": 204, "ctype": "", "size": 0, "local_ip": WAN_IP, "body": ""}))
    res = mod.youtube_direct_ok()
    assert res["direct_ok"] is False
    assert res["media_skipped"] is True
    assert reason_part in res["reason"]
