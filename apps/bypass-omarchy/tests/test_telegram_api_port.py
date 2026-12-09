"""Жизненный цикл входа Bot API (127.0.0.1:10810): fail closed.

Вход Bot API живёт в том же Xray, что SOCKS/HTTP. Значит:
- перед стартом Xray порт обязательно свободен, иначе Xray не встанет, а
  API-клиент молча попадёт в чужой прокси;
- после старта вход обязан открыться, иначе Xray гасится (нет «VPN включён
  без API»);
- отдельного слушателя на `off`/`panic` нет — 10810 закрывается вместе с Xray.

Все тесты на подменах: реальные xray/sing-box и живые порты не используются,
`spawn`/`wait_port`/`_listen_inodes`/`stop_proc` подменяются.
"""

from __future__ import annotations

import pytest

from test_fix_tun_health import _load


class FakeProc:
    """Минимальный Popen: жив (poll() → None) и с pid для wait_port."""

    pid = 4242

    def poll(self):
        return None


@pytest.fixture
def vpn(sandbox, monkeypatch):
    """CLI как модуль в песочнице; старт без процессов и сети."""
    monkeypatch.setenv("HOME", str(sandbox))
    monkeypatch.setenv("OMAVPN_SYSTEM_BIN", str(sandbox / "system-bin"))
    mod = _load("omavpn_tgapi_port", "bin/omavpn")
    monkeypatch.setattr(mod.os, "umask", lambda mode: None)
    for binary in (mod.XRAY_BIN, mod.SB_BIN):
        assert binary.is_relative_to(sandbox)
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.touch()
    mod.ensure_dirs()
    mod.set_settings(mode="tun", stack="gvisor")
    mod._session_on(0, -1, "tun")
    mod.save_json(mod.RUNTIME, {"running": True, "mode": "tun"})

    mod.spawn_calls = []
    stops = []
    stubs = {
        "_run_out": lambda *a: "inactive",
        "get_configs": lambda: [{}],
        "node_outbounds": lambda cfg: [{}],
        "nodes": lambda profile: [{}],
        "build_xray": lambda *a: {"outbounds": []},
        "validate": lambda *a, **k: "",
        "server_endpoints": lambda profile: ([], []),
        "build_singbox": lambda *a, **k: {"inbounds": [{"stack": "gvisor"}],
                                          "outbounds": []},
        "save_singbox_config": lambda cfg: "",
        "refilter_rules": lambda: ([], []),
        "proxy_domains": lambda: [],
        "direct_domains": lambda *a, **k: [],
        "bootstrap_doh_ip": lambda: "",
        "wait_default_route": lambda: True,
        "stop_proc": lambda pidfile, marker, timeout=6.0: stops.append((pidfile, marker)),
        "wait_port": lambda port, timeout, proc=None: True,
        "wait_iface": lambda *a, **k: True,
        # 10810 на машине разработчика может быть занят настоящим Xray —
        # тесты не должны зависеть от этого. Кто занят/свободен, задаёт тест.
        "_listen_inodes": lambda port: set(),
        "log_tail": lambda *a, **k: "tail-of-xray-log",
        "_proxy_ok": lambda *a, **k: True,
        "_tun_ok": lambda *a, **k: True,
        "route_via_tun": lambda cidr: False,
        "profiles": lambda: [{"name": "fixture"}],
        "set_settings": lambda **k: None,
        "warn": lambda *a, **k: None,
    }
    for name, stub in stubs.items():
        monkeypatch.setattr(mod, name, stub)
    mod.stop_calls = stops

    def spawn(cmd, logfile, pidfile, env=None):
        mod.spawn_calls.append(cmd)
        return FakeProc()

    monkeypatch.setattr(mod, "spawn", spawn)
    return mod


# --------------------------------------------------------------------------- #
# Порт занят до старта
# --------------------------------------------------------------------------- #

def test_foreign_listener_blocks_start_before_spawn(vpn, monkeypatch):
    """10810 держит чужой процесс — отказ с подсказкой, Xray не запускается."""
    monkeypatch.setattr(vpn, "TELEGRAM_API_FREE_WAIT", 0.15)   # короткий цикл
    monkeypatch.setattr(vpn, "_listen_inodes",
                        lambda port: {"1"} if port == vpn.TELEGRAM_API_PORT else set())

    with pytest.raises(RuntimeError) as exc:
        vpn._cmd_on(0, -1, "tun")

    message = str(exc.value)
    assert str(vpn.TELEGRAM_API_PORT) in message
    assert "занят посторонним процессом" in message
    assert f"ss -ltnp | grep :{vpn.TELEGRAM_API_PORT}" in message
    assert vpn.spawn_calls == [], "Xray не должен запускаться на занятом порту"
    assert vpn._runtime_dict()["running"] is False


def test_wait_port_free_tolerates_slow_release(vpn, monkeypatch):
    """Старый Xray выходит не мгновенно — ждём, а не падаем сразу."""
    calls = {"n": 0}

    def listen(port):
        calls["n"] += 1
        return {"7"} if calls["n"] <= 2 else set()

    monkeypatch.setattr(vpn, "_listen_inodes", listen)
    assert vpn._wait_port_free(vpn.TELEGRAM_API_PORT, 2.0) is True
    assert calls["n"] == 3


def test_wait_port_free_reports_permanent_holder(vpn, monkeypatch):
    monkeypatch.setattr(vpn, "_listen_inodes", lambda port: {"7"})
    assert vpn._wait_port_free(vpn.TELEGRAM_API_PORT, 0.2) is False


# --------------------------------------------------------------------------- #
# Успешный старт: 10810 открывается вторым, после SOCKS
# --------------------------------------------------------------------------- #

@pytest.mark.parametrize("mode", ["tun", "proxy"])
def test_success_requires_telegram_api_port(vpn, monkeypatch, mode):
    asked = []

    def wait_port(port, timeout, proc=None):
        asked.append(port)
        return True

    monkeypatch.setattr(vpn, "wait_port", wait_port)

    result = vpn._cmd_on(0, -1, mode)

    assert result["ok"] is True and result["running"] is True
    assert vpn.SOCKS_PORT in asked
    assert vpn.TELEGRAM_API_PORT in asked
    assert asked.index(vpn.SOCKS_PORT) < asked.index(vpn.TELEGRAM_API_PORT), \
        "вход Bot API проверяется после основного SOCKS"


# --------------------------------------------------------------------------- #
# Порт не открылся при живом SOCKS — гасим Xray
# --------------------------------------------------------------------------- #

def test_missing_telegram_api_port_stops_xray(vpn, monkeypatch):
    monkeypatch.setattr(vpn, "wait_port",
                        lambda port, timeout, proc=None: port != vpn.TELEGRAM_API_PORT)

    with pytest.raises(RuntimeError) as exc:
        vpn._cmd_on(0, -1, "tun")

    message = str(exc.value)
    assert f"127.0.0.1:{vpn.TELEGRAM_API_PORT}" in message
    assert "tail-of-xray-log" in message, "в ошибке должен быть хвост лога"
    assert (vpn.XRAY_PID, "xray") in vpn.stop_calls, "Xray обязан быть погашен"
    state = vpn._runtime_dict()
    assert state["running"] is False, "нельзя оставлять «VPN включён» без API"
    assert str(vpn.TELEGRAM_API_PORT) in str(state.get("last_error"))


# --------------------------------------------------------------------------- #
# off: отдельного слушателя нет, 10810 закрывается вместе с Xray
# --------------------------------------------------------------------------- #

def test_off_closes_telegram_api_port_with_xray(vpn, monkeypatch):
    listening = {vpn.TELEGRAM_API_PORT: {"99"}}
    monkeypatch.setattr(vpn, "_listen_inodes",
                        lambda port: set(listening.get(port, set())))

    def stop_proc(pidfile, marker, timeout=6.0):
        if pidfile == vpn.XRAY_PID:
            listening.pop(vpn.TELEGRAM_API_PORT, None)

    monkeypatch.setattr(vpn, "stop_proc", stop_proc)

    assert vpn._listen_inodes(vpn.TELEGRAM_API_PORT), "перед off порт занят Xray"
    vpn._cmd_off(quiet=True)
    assert vpn._listen_inodes(vpn.TELEGRAM_API_PORT) == set()
    # 10810 — не основной порт: socks/http остаются как были
    assert vpn.TELEGRAM_API_PORT not in (vpn.SOCKS_PORT, vpn.HTTP_PORT)
