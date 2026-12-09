"""Агрегатор статуса: маппинг JSON и устойчивость к битым ответам.

Скрипты не запускаются: ``subprocess.run`` подменяется фикстурой с реальными
формами ответов (без секретов). Это и есть песочница — в рабочий VPN и
настоящие пути тест не ходит.
"""

from __future__ import annotations

import json
import subprocess
from types import SimpleNamespace

from omavpn_core import status as status_mod

# --- формы ответов (сокращены до нужных полей) ------------------------------

OMAVPN_STATUS = {
    "ok": True,
    "installed": True,
    "running": True,
    "xray_alive": True,
    "sbox_alive": True,
    "caps_ok": True,
    "mode": "tun",
    "strict_route": False,
    "profile_index": 3,
    "profile_name": "Нидерланды",
    "settings_error": "",
    "node_index": 2,
    "node_name": "nl-2",
    "uptime": 4000,
    "rx": 1250000,
    "tx": 340000,
    "socks_port": 10808,
    "http_port": 10809,
    "tun_iface": "omavpn0",
    "last_error": "",
    "updated": 1796500000,
    "profiles": [],
    "nodes": [],
    "probe": {},
    "youtube_path": {"path": "proxy", "source": "override", "reason": "аудит"},
    "telegram_path": {"setting": "auto", "now": "proxy", "direct_ok": False},
}

BYPASS = {
    "ok": True,
    "app": "omavpn",
    "cli": "/usr/bin/omavpn",
    "vpn": {
        "installed": True,
        "running": True,
        "xray_alive": True,
        "sbox_alive": True,
        "caps_ok": True,
        "mode": "tun",
        "profile": "Нидерланды",
        "node": "nl-2",
        "uptime": 4000,
        "rx": 1250000,
        "tx": 340000,
        "error": "",
        "settings_error": "",
    },
    "zapret": {
        "service": "active",
        "autotune": "inactive",
        "timer": "active",
        "iface": "wlan0",
        "network": "wifi-home",
        "mode": "11",
        "testing": False,
        "retry_seconds": 600,
        "retry_in": 0,
        "direct": "",
    },
    "tgwsproxy": {
        "running": True,
        "pid": 999,
        "port": 1443,
        "listening": True,
        "churn": {"fd": 12, "close_wait": 0, "verdict": "ok"},
    },
    "direct": {"file": "", "count": 24},
    "updates": {
        "checked": 1796500000.0,
        "zapret": {"installed": "72.13", "latest": "72.13", "update": False},
        "tgwsproxy": {"installed": "1.12.0", "latest": "1.13.0", "update": True},
    },
    "youtube": {},
    "health": {
        "ok": True,
        "checked": 1796500100.0,
        "verdict": "ok",
        "summary": "всё работает",
        "items": [
            {"id": "vpn", "name": "VPN", "state": "ok", "detail": "выход"},
            {"id": "youtube", "name": "YouTube", "state": "ok", "detail": "видео"},
        ],
        "stale": False,
        "age": 30,
    },
    "route_audit": {
        "ok": True,
        "checked": 1796499000.0,
        "verdict": "ok",
        "count": 7,
        "fixed": 1,
        "probes": [{"domain": "example.com", "path": "direct", "after": True}],
        "stale": False,
    },
    "vpn_test": {},
}

ROUTES = {
    "ok": True,
    "file": "routes.json",
    "overrides": [
        {"domain": "youtube.com", "path": "proxy", "reason": "аудит", "ts": 1796451043},
    ],
    "always_direct": ["max.ru", "deepseek.com"],
    "always_proxy": ["youtubei.googleapis.com"],
    "routes": [
        {"domain": "youtube.com", "path": "proxy", "source": "override", "ts": 1},
        {"domain": "max.ru", "path": "direct", "source": "always", "ts": 0},
        {"domain": "deepseek.com", "path": "direct", "source": "always", "ts": 0},
    ],
}

REFILTER = {
    "ok": True,
    "enabled": True,
    "loaded": True,
    "files": {
        "domain": {"path": "domain.srs", "bytes": 100, "ok": True, "error": ""},
        "ip": {"path": "ip.srs", "bytes": 50, "ok": True, "error": ""},
    },
    "total_bytes": 150,
    "updated": 1796490000,
}

HEALTH_BAD = {
    "ok": False,
    "checked": 1796500500.0,
    "verdict": "bad",
    "summary": "не работает: VPN",
    "items": [{"id": "vpn", "name": "VPN", "state": "bad", "detail": "нет трафика"}],
}


def _fake_run(payloads: dict[str, dict | str | Exception], seen: list | None = None):
    """Подменить ``subprocess.run``: ключ — подкоманда после имени скрипта."""

    def runner(command, **kwargs):
        args = [str(part) for part in command]
        if seen is not None:
            seen.append(args)
        key = " ".join(args[1:])
        payload = payloads.get(key)
        if payload is None:
            payload = payloads.get("*")
        if isinstance(payload, Exception):
            raise payload
        if isinstance(payload, str):
            stdout = payload
        else:
            stdout = json.dumps(payload, ensure_ascii=False)
        return SimpleNamespace(returncode=0, stdout=stdout, stderr="")

    return runner


def _paths() -> dict[str, str]:
    return {"omavpn": "/repo/bin/omavpn", "bypass_status": "/repo/bin/bypass-status"}


def test_collect_maps_all_sections(monkeypatch):
    seen: list = []
    monkeypatch.setattr(
        subprocess,
        "run",
        _fake_run(
            {
                "--json": BYPASS,
                "--json status": OMAVPN_STATUS,
                "--json route list": ROUTES,
                "--json refilter status": REFILTER,
            },
            seen,
        ),
    )

    result = status_mod.collect_state(
        {"stack": "gvisor", "blocked_list_enabled": True},
        scripts=_paths(),
        now=1796500400.0,
    )

    assert result["degraded"] == []
    assert result["sources"] == {
        "bypass_status": True,
        "vpn_cli": True,
        "routes": True,
        "refilter": True,
    }

    vpn = result["vpn"]
    assert vpn["state"] == "on"
    assert vpn["uptime"] == 4000
    assert vpn["started_at"] == 1796500400 - 4000
    assert vpn["profile_name"] == "Нидерланды"
    assert vpn["node_name"] == "nl-2"
    assert vpn["stack"] == "gvisor"

    assert result["zapret"]["active"] is True
    assert result["zapret"]["strategy"] == "11"
    assert result["zapret"]["autotune"] == "idle"

    assert result["tgwsproxy"]["running"] is True
    assert result["tgwsproxy"]["churn"]["fd"] == 12

    assert result["health"]["level"] == "ok"
    assert len(result["health"]["items"]) == 2

    assert result["route_audit"]["count"] == 7
    assert result["route_audit"]["fixed"] == 1

    assert len(result["routes"]["overrides"]) == 1
    assert result["routes"]["direct_count"] == 2
    assert result["routes"]["youtube_path"]["path"] == "proxy"

    assert result["refilter"] == {
        "enabled": True,
        "loaded": True,
        "updated": 1796490000.0,
        "total_bytes": 150,
    }

    assert result["updates"]["outdated"] == ["tgwsproxy"]
    assert result["updates"]["components"]["zapret"]["update"] is False

    assert result["direct"]["count"] == 24
    # Все четыре команды действительно вызваны, без флагов-действий.
    flat = [" ".join(args) for args in seen]
    assert any("--json route list" in line for line in flat)
    assert not any(
        word in line
        for line in flat
        for word in (" on", " off", " restart", " heal", " best", " probe")
    )


def test_broken_and_empty_output_degrade_without_crash(monkeypatch):
    seen: list = []

    def flaky(command, **kwargs):
        args = [str(part) for part in command]
        seen.append(args)
        if "status" in args:
            raise subprocess.TimeoutExpired(cmd=command, timeout=1)
        return SimpleNamespace(returncode=1, stdout="<html>error</html>", stderr="сбой")

    monkeypatch.setattr(subprocess, "run", flaky)

    result = status_mod.collect_state({}, scripts=_paths(), now=100.0)

    assert set(result["degraded"]) == {"bypass_status", "vpn_cli", "routes", "refilter"}
    assert result["vpn"]["state"] == "off"
    assert result["vpn"]["installed"] is False
    assert result["health"]["level"] == "unknown"
    assert result["health"]["stale"] is True
    assert result["zapret"]["installed"] is False
    assert result["routes"]["overrides"] == []


def test_health_flag_uses_fresh_probe_not_cache(monkeypatch):
    monkeypatch.setattr(
        subprocess,
        "run",
        _fake_run(
            {
                "--json": BYPASS,
                "--json status": OMAVPN_STATUS,
                "--json route list": ROUTES,
                "--json refilter status": REFILTER,
                "--health-json": HEALTH_BAD,
            }
        ),
    )

    result = status_mod.collect_state({}, scripts=_paths(), health=True)

    assert result["health"]["verdict"] == "bad"
    assert result["health"]["level"] == "down"
    assert result["health"]["checked"] == 1796500500.0
    assert [item["state"] for item in result["health"]["items"]] == ["bad"]


def test_missing_scripts_are_degraded(monkeypatch):
    def missing(command, **kwargs):
        raise FileNotFoundError(2, "No such file", command[0])

    monkeypatch.setattr(subprocess, "run", missing)

    result = status_mod.collect_state({}, scripts=_paths())

    assert "bypass_status" in result["degraded"]
    assert "vpn_cli" in result["degraded"]
    assert result["vpn"]["mode"] == "tun"
    assert result["refilter"]["enabled"] is True


# --- telegram_path: новые поля доезжают без срезки -------------------------

def test_telegram_path_client_and_usage_pass_through(monkeypatch):
    """``usage``/``client`` из CLI попадают в routes и direct как есть."""
    status = dict(OMAVPN_STATUS)
    status["telegram_path"] = {
        "setting": "auto", "now": "proxy", "direct_ok": False,
        "probed": True, "ts": 1796490000, "source": "socks5",
        "usage": "socks5", "client": "socks5",
    }
    monkeypatch.setattr(
        subprocess,
        "run",
        _fake_run(
            {
                "--json": BYPASS,
                "--json status": status,
                "--json route list": ROUTES,
                "--json refilter status": REFILTER,
            }
        ),
    )

    result = status_mod.collect_state({}, scripts=_paths(), now=1796500400.0)

    assert result["degraded"] == []
    routes_path = result["routes"]["telegram_path"]
    assert routes_path["client"] == "socks5"
    assert routes_path["usage"] == "socks5"
    assert routes_path["now"] == "proxy"
    # Вторая копия (для карточки Telegram) — тот же словарь целиком.
    assert result["direct"]["telegram"]["client"] == "socks5"
    assert result["direct"]["telegram"]["usage"] == "socks5"


def test_telegram_path_missing_or_broken_status_is_safe(monkeypatch):
    """Пустой и битый ``--json status`` не роняют сбор и не выдумывают поля."""
    for payload in ({}, "<html>error</html>"):
        def runner(command, **kwargs):
            args = [str(part) for part in command]
            if " ".join(args[1:]) == "--json status":
                stdout = payload if isinstance(payload, str) else json.dumps(payload)
            else:
                table = {"--json": BYPASS, "--json route list": ROUTES,
                         "--json refilter status": REFILTER}
                stdout = json.dumps(table[" ".join(args[1:])], ensure_ascii=False)
            return SimpleNamespace(returncode=0, stdout=stdout, stderr="")

        monkeypatch.setattr(subprocess, "run", runner)

        result = status_mod.collect_state({}, scripts=_paths(), now=1.0)

        assert result["routes"]["telegram_path"] == {}
        assert result["direct"]["telegram"] == {}
        assert isinstance(result["vpn"], dict)
