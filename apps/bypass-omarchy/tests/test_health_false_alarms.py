"""Ложные тревоги health на живой машине (4.0.12).

1. zapret2 — обход ведёт он: legacy-строка ``zapret`` не может быть bad.
2. Прямой Telegram заблокирован провайдером — мост обязан слушать и работать,
   а не «ломаться» из-за блокировки (working=None, не False).
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
STATUS = REPO / "bin" / "bypass-status"


def _load(name: str):
    loader = importlib.machinery.SourceFileLoader(name, str(STATUS))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def _health_stubs(mod, monkeypatch) -> None:
    """Всё, кроме zapret, — заведомо здоровое и без сети."""
    monkeypatch.setattr(mod, "resolve_cli", lambda: ("", ""))
    monkeypatch.setattr(mod, "wan_iface", lambda: "wlan0")
    monkeypatch.setattr(mod, "vpn_status", lambda cli: {"running": False})
    monkeypatch.setattr(mod, "youtube_status",
                        lambda check_video=True: {"ok": True, "page": 200, "video": {}})
    monkeypatch.setattr(mod, "tgwsproxy_status", lambda **kwargs: {
        "listening": True, "working": True, "port": 1443})
    monkeypatch.setattr(mod, "versions_item", lambda: {
        "id": "versions", "name": "Версии", "state": "idle", "detail": ""})
    monkeypatch.setattr(mod, "_http", lambda *args, **kwargs: (200, 0.0, ""))
    monkeypatch.setattr(mod, "_omavpn_settings", lambda: {})


@pytest.mark.parametrize("zapret, expected_state, detail, verdict", [
    # Живой случай: служба активна → строка нейтральна, поломки нет.
    ({"service": "active", "mode": "", "testing": False},
     "idle", "обход ведёт zapret2", "ok"),
    # Подбор стратегии — штатная работа, не в вердикт.
    ({"service": "inactive", "mode": "", "testing": True},
     "tuning", "подбор", "tuning"),
    # autotune отключил обход намеренно.
    ({"service": "inactive", "mode": "off", "testing": False},
     "idle", "сеть чистая", "ok"),
    ({"service": "inactive", "mode": "vpn", "testing": False},
     "idle", "режим VPN", "ok"),
    # Подбор отработал и стратегии для этой сети нет: это не авария службы.
    ({"service": "inactive", "mode": "no-strategy", "testing": False},
     "warn", "обход не находится", "warn"),
    # Мёртвый zapret2 не маскируется: сигнал остаётся в health.
    ({"service": "inactive", "mode": "", "testing": False},
     "bad", "zapret2 не работает", "bad"),
])
def test_legacy_zapret_line_follows_zapret2(
        sandbox, monkeypatch, zapret, expected_state, detail, verdict):
    """При zapret2 legacy-строка отражает его состояние, а не гасит его."""
    mod = _load(f"bypass_status_legacy_zapret_{expected_state}_{zapret['mode']}")
    _health_stubs(mod, monkeypatch)
    monkeypatch.setattr(mod, "zapret2_present", lambda: True)
    monkeypatch.setattr(mod, "zapret_status", lambda iface: dict(zapret))

    result = mod.run_health(heal_vpn=False)

    item = next(i for i in result["items"] if i["id"] == "zapret")
    assert item["state"] == expected_state, item
    assert detail in item["detail"], item
    assert result["verdict"] == verdict, result["summary"]


@pytest.mark.parametrize("zapret, expected_state, verdict", [
    # Без zapret2 работают прежние ветки legacy zapret.
    ({"service": "active", "mode": "3"}, "ok", "ok"),
    ({"service": "inactive", "mode": "", "testing": False}, "bad", "bad"),
    ({"service": "inactive", "mode": "off"}, "ok", "ok"),
    ({"service": "inactive", "mode": "vpn"}, "idle", "ok"),
    ({"service": "inactive", "mode": "", "testing": True}, "tuning", "tuning"),
])
def test_legacy_zapret_line_without_zapret2(
        sandbox, monkeypatch, zapret, expected_state, verdict):
    mod = _load(f"bypass_status_no_z2_{expected_state}_{zapret['mode']}_{zapret['service']}")
    _health_stubs(mod, monkeypatch)
    monkeypatch.setattr(mod, "zapret2_present", lambda: False)
    monkeypatch.setattr(mod, "zapret_status", lambda iface: dict(zapret))

    result = mod.run_health(heal_vpn=False)

    item = next(i for i in result["items"] if i["id"] == "zapret")
    assert item["state"] == expected_state, item
    assert result["verdict"] == verdict, result["summary"]


def test_zapret2_off_is_idle_when_vpn_covers_dpi(sandbox, monkeypatch):
    """YouTube/Discord через VPN: выключенный обход — режим, а не сбой."""
    mod = _load("bypass_status_zapret2_via_vpn")
    _health_stubs(mod, monkeypatch)
    monkeypatch.setattr(mod, "zapret2_present", lambda: True)
    monkeypatch.setattr(mod, "zapret_status",
                        lambda iface: {"service": "inactive", "mode": "",
                                       "testing": False})
    monkeypatch.setattr(mod, "_omavpn_settings",
                        lambda: {"youtube_via_vpn": True})

    result = mod.run_health(heal_vpn=False)

    item = next(i for i in result["items"] if i["id"] == "zapret")
    assert item["state"] == "idle", item
    assert "через VPN" in item["detail"]
    assert result["verdict"] == "ok", result["summary"]


def _tgws_stubs(mod, monkeypatch, *, pids, listening, reachable, sandbox):
    monkeypatch.setattr(mod, "HOME", str(sandbox))
    monkeypatch.setattr(mod, "_tgws_pids", lambda: pids)
    monkeypatch.setattr(mod, "port_open", lambda port: listening)
    monkeypatch.setattr(mod, "tgws_reachable", lambda: {"reachable": reachable})
    monkeypatch.setattr(mod, "_tgws_churn", lambda pids_, log: {})


def test_blocked_direct_telegram_is_not_a_broken_bridge(sandbox, monkeypatch):
    """Мост слушает, прямой Telegram режет провайдер → working=None."""
    mod = _load("bypass_status_tgws_blocked")
    _tgws_stubs(mod, monkeypatch, pids=[123], listening=True,
                reachable=False, sandbox=sandbox)

    result = mod.tgwsproxy_status()

    assert result["running"] is True
    assert result["listening"] is True
    assert result["reachable"] is False, "факт блокировки не прячем"
    assert result["working"] is None
    assert "не проверена" in result["reason"]


def test_silent_port_still_means_broken_bridge(sandbox, monkeypatch):
    """Нет процесса/порта — вот это настоящая поломка: working=False."""
    mod = _load("bypass_status_tgws_silent")
    _tgws_stubs(mod, monkeypatch, pids=[123], listening=False,
                reachable=False, sandbox=sandbox)
    assert mod.tgwsproxy_status()["working"] is False

    _tgws_stubs(mod, monkeypatch, pids=[], listening=True,
                reachable=False, sandbox=sandbox)
    assert mod.tgwsproxy_status()["working"] is False


def test_reachable_bridge_works_without_vpn(sandbox, monkeypatch):
    mod = _load("bypass_status_tgws_reachable")
    _tgws_stubs(mod, monkeypatch, pids=[123], listening=True,
                reachable=True, sandbox=sandbox)

    result = mod.tgwsproxy_status()

    assert result["working"] is True
    assert result["reason"] == "ok"


# --- Telegram API (VPN): отдельный вход Xray, а не проба туннеля ----------

_XRAY_INBOUNDS = [
    {"tag": "socks-in", "protocol": "socks", "port": 10808, "listen": "127.0.0.1"},
    {"tag": "telegram-api", "protocol": "http", "port": 10810, "listen": "127.0.0.1"},
]


def _telegram_health(mod, monkeypatch, sandbox, *, running, mode="tun",
                     inbounds=_XRAY_INBOUNDS, open_ports=(10810,),
                     http_code=200, client="", listening=False, working=True,
                     reason="ok"):
    """``health_items`` без сети и живых служб: VPN, xray.json и порты — заглушки."""
    monkeypatch.setattr(mod, "HOME", str(sandbox))
    monkeypatch.setattr(mod, "vpn_status", lambda cli: {
        "running": running,
        "mode": mode,
        "telegram_path": {"client": client} if client else {},
    })
    monkeypatch.setattr(mod, "wan_iface", lambda: "wlan0")
    monkeypatch.setattr(mod, "zapret_status",
                        lambda iface: {"service": "inactive", "mode": "off"})
    monkeypatch.setattr(mod, "zapret2_present", lambda: False)
    monkeypatch.setattr(mod, "youtube_status",
                        lambda **kwargs: {"ok": True, "page": 200, "video": {}})
    monkeypatch.setattr(mod, "tgwsproxy_status", lambda **kwargs: {
        "listening": listening, "working": working, "port": 1443,
        "reason": reason})
    monkeypatch.setattr(mod, "versions_item", lambda: {
        "id": "versions", "name": "Версии", "state": "idle", "detail": ""})
    # SOCKS-порт из конфига не открыт: иначе health пошёл бы curl-ом в сеть.
    monkeypatch.setattr(mod, "port_open", lambda port: port in open_ports)
    monkeypatch.setattr(mod, "_omavpn_settings", lambda: {})
    calls: list[dict] = []

    def fake_http(url, *args, **kwargs):
        calls.append({"url": url, "args": args, "kwargs": kwargs})
        return http_code, 0.4, ""

    monkeypatch.setattr(mod, "_http", fake_http)
    if inbounds is not None:
        path = Path(sandbox) / ".local" / "state" / "omavpn" / "xray.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({"inbounds": inbounds}), encoding="utf-8")
    items, data = mod.health_items("omavpn", "fixture")
    return {item["id"]: item for item in items}, data, calls


def _api_calls(calls: list[dict]) -> list[dict]:
    return [call for call in calls if "api.telegram.org" in call["url"]]


def test_telegram_api_idle_when_vpn_off(sandbox, monkeypatch):
    """VPN выключен — вход не слушает, это не поломка и не проба сети."""
    mod = _load("bypass_status_api_idle")
    items, data, calls = _telegram_health(mod, monkeypatch, sandbox, running=False)

    assert items["telegram_api"]["state"] == "idle"
    assert "VPN выключен" in items["telegram_api"]["detail"]
    assert data["telegram_api"]["code"] == 0
    assert not _api_calls(calls), "без VPN Bot API не пробуем"


def test_telegram_api_port_comes_from_xray_config(sandbox, monkeypatch):
    """Порт входа берётся по тегу telegram-api, а не из константы."""
    mod = _load("bypass_status_api_port_config")
    inbounds = [{"tag": "telegram-api", "protocol": "http", "port": 10999}]
    items, data, calls = _telegram_health(
        mod, monkeypatch, sandbox, running=True, inbounds=inbounds,
        open_ports=(10999,))

    assert data["telegram_api"]["port"] == 10999
    assert items["telegram_api"]["state"] == "ok"
    proxies = [call["kwargs"].get("proxy") for call in _api_calls(calls)]
    assert proxies == ["http://127.0.0.1:10999"]


def test_telegram_api_bad_when_port_is_closed(sandbox, monkeypatch):
    """Вход есть в конфиге, но порт не слушает — профиль не поднялся."""
    mod = _load("bypass_status_api_port_closed")
    items, _, calls = _telegram_health(mod, monkeypatch, sandbox, running=True,
                                       open_ports=())

    assert items["telegram_api"]["state"] == "bad"
    assert "порт 10810" in items["telegram_api"]["detail"]
    assert not _api_calls(calls), "в закрытый порт не стучимся"


def test_telegram_api_warn_when_profile_is_old(sandbox, monkeypatch):
    """Входа нет в xray.json (старый профиль до рестарта) — warn, а не bad.

    Туннель при этом жив: после апгрейда бандла Xray ещё работает на конфиге
    старого образца. Это повод перезапустить VPN, а не красная панель.
    """
    mod = _load("bypass_status_api_no_inbound")
    inbounds = [{"tag": "socks-in", "protocol": "socks", "port": 10808}]
    items, data, calls = _telegram_health(mod, monkeypatch, sandbox, running=True,
                                          inbounds=inbounds, open_ports=(10810,))

    assert data["telegram_api"]["port"] == 0
    assert items["telegram_api"]["state"] == "warn"
    assert "профиль старого образца" in items["telegram_api"]["detail"]
    assert "перезапустите VPN" in items["telegram_api"]["detail"]
    assert not _api_calls(calls)


@pytest.mark.parametrize("code, state", [
    (200, "ok"),
    (302, "ok"),
    (204, "ok"),
    # 4xx — сервер ответил: вход работает, запрос просто отклонён.
    (403, "ok"),
    (429, "ok"),
    # Нет ответа и 5xx — поломка, а не «сервер подумал».
    (0, "bad"),
    (500, "bad"),
    (503, "bad"),
])
def test_telegram_api_state_by_http_code(sandbox, monkeypatch, code, state):
    mod = _load(f"bypass_status_api_code_{code}")
    items, data, calls = _telegram_health(mod, monkeypatch, sandbox,
                                          running=True, http_code=code)

    assert items["telegram_api"]["state"] == state
    assert data["telegram_api"]["code"] == code
    probes = _api_calls(calls)
    assert len(probes) == 1, "проба Bot API ровно одна"
    # Только домен и адрес локального входа: никаких секретов и путей.
    assert probes[0]["url"] == "https://api.telegram.org/"
    assert probes[0]["kwargs"]["proxy"] == "http://127.0.0.1:10810"
    # Редирект не преследуем: 302 уводит на core.telegram.org, который профиль
    # API блокирует — иначе живой вход выглядел бы кодом 000.
    assert probes[0]["kwargs"]["follow"] is False, probes[0]
    if state == "ok":
        assert items["telegram_api"]["detail"] == "HTTP " + str(code) + " · 0.4 с"


@pytest.mark.parametrize("client, listening, working, label, state", [
    ("tgws", True, True, "Telegram: мост", "ok"),
    ("socks5", False, False, "Telegram: VPN (fallback)", "ok"),
    ("", False, False, "Telegram: напрямую", "idle"),
    ("unknown", False, False, "Telegram: напрямую", "idle"),
])
def test_telegram_line_shows_client_path(sandbox, monkeypatch, client, listening,
                                         working, label, state):
    """Строка Telegram — про клиента: мост, SOCKS5-VPN или напрямую."""
    mod = _load(f"bypass_status_tg_client_{client or 'empty'}")
    items, _, _ = _telegram_health(mod, monkeypatch, sandbox, running=True,
                                   client=client, listening=listening,
                                   working=working)

    item = items["telegram"]
    assert item["name"] == "Telegram"
    assert item["state"] == state, item
    assert item["detail"].startswith(label), item


def test_telegram_client_idle_when_bridge_not_confirmed(sandbox, monkeypatch):
    """Мост слушает, работа не подтверждена → idle, не bad (поведение 4.0.12)."""
    mod = _load("bypass_status_tg_client_unconfirmed")
    items, _, _ = _telegram_health(
        mod, monkeypatch, sandbox, running=True, client="tgws", listening=True,
        working=None, reason="прямой Telegram недоступен — работа моста не проверена")

    item = items["telegram"]
    assert item["state"] == "idle", item
    assert item["detail"].startswith("Telegram: мост")
    assert "не проверена" in item["detail"]


def test_telegram_api_is_not_a_traffic_probe():
    """Строка Telegram API не участвует в признании туннеля мёртвым."""
    mod = _load("bypass_status_api_probe_set")

    assert "telegram_api" not in mod.TRAFFIC_PROBES
    dead = [{"id": probe, "name": probe, "state": "bad"}
            for probe in ("vpn", "youtube", "discord", "deepseek", "telegram")]
    # Если бы telegram_api входил в пробы, «ok» у него отменил бы мёртвый
    # туннель — а он обязан остаться мёртвым (проба сети не отвечает).
    assert mod.tunnel_dead(dead + [
        {"id": "telegram_api", "name": "Telegram API (VPN)", "state": "ok"}
    ]) is True
    assert mod.tunnel_dead(dead + [
        {"id": "telegram_api", "name": "Telegram API (VPN)", "state": "idle"}
    ]) is True


# --- _http: редиректы преследуются только там, где это безопасно ----------

def _fake_run(seen: list[list[str]], output: str = "\n302 0.123"):
    def run(cmd, timeout=8.0):
        seen.append(list(cmd))
        return output

    return run


def test_http_does_not_follow_redirect_when_asked(monkeypatch):
    """follow=False — в curl нет -L, иначе 302 уводит с api.telegram.org."""
    mod = _load("bypass_status_http_no_follow")
    seen: list[list[str]] = []
    monkeypatch.setattr(mod, "run", _fake_run(seen))

    code, secs, _ = mod._http("https://api.telegram.org/", 5,
                              proxy="http://127.0.0.1:10810", follow=False)

    assert code == 302
    assert secs == 0.12
    assert "-L" not in seen[0], seen[0]
    assert "--proxy" in seen[0]


def test_http_follows_redirect_by_default(monkeypatch):
    """Умолчание follow=True: YouTube/Discord без -L потеряли бы ответ."""
    mod = _load("bypass_status_http_default_follow")
    seen: list[list[str]] = []
    monkeypatch.setattr(mod, "run", _fake_run(seen, output="\n200 0.500"))

    code, _, _ = mod._http("https://www.youtube.com/", 5)

    assert code == 200
    assert "-L" in seen[0], seen[0]
