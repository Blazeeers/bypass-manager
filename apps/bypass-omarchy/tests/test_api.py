"""Контракт API: status, ошибки, заглушки, права сокета, события watch."""

from __future__ import annotations

import contextlib
import json
import os
import socket
import stat
import threading
import types
from pathlib import Path

import pytest

from omavpn_core import checks, config, history, paths, profiles, state as state_mod, vpn
from omavpn_core import actions, zapret2
from omavpn_core import api as api_mod
from omavpn_core.api import STUB_METHODS, Api, JsonRpcServer, RpcError
from omavpn_core.events import EventBus
from omavpn_core.jobs import JobManager
from omavpn_core.supervisor import Supervisor


def rpc(socket_path: Path, method: str, params: dict | None = None) -> dict:
    request = {"jsonrpc": "2.0", "id": 1, "method": method}
    if params is not None:
        request["params"] = params
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(5)
        client.connect(str(socket_path))
        client.sendall((json.dumps(request) + "\n").encode("utf-8"))
        raw = b""
        while not raw.endswith(b"\n"):
            chunk = client.recv(65536)
            if not chunk:
                break
            raw += chunk
    return json.loads(raw.decode("utf-8"))


def raw_call(socket_path: Path, payload: bytes) -> dict:
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(5)
        client.connect(str(socket_path))
        client.sendall(payload)
        raw = b""
        while not raw.endswith(b"\n"):
            chunk = client.recv(65536)
            if not chunk:
                break
            raw += chunk
    return json.loads(raw.decode("utf-8"))


@pytest.fixture
def agent(sandbox):
    """Поднять настоящее API на временном сокете в песочнице."""
    bus = EventBus()
    manager = JobManager(bus)
    api = Api(bus=bus, jobs=manager)
    server = JsonRpcServer(api, Path(os.environ["OMAVPN_ROOT"]) / "agent.sock")
    server.start()
    # rev>0: агент в реальной жизни пишет state первым тиком supervisor.
    state_mod.save_state(state_mod.initial_state())
    try:
        yield server
    finally:
        server.stop()


def test_status_get_snapshot_schema_and_intent(agent):
    config.save_settings({"desired_mode": "off", "quiet": False})

    response = rpc(agent.socket_path, "status.get")
    assert response["jsonrpc"] == "2.0"
    snapshot = response["result"]
    assert snapshot["schema"] == 2
    assert snapshot["rev"] > 0
    assert snapshot["intent"]["desired"] == "off"
    assert snapshot["intent"]["quiet"] is False

    same = rpc(agent.socket_path, "status.snapshot")["result"]
    assert same["schema"] == 2
    assert same["rev"] == snapshot["rev"]


def test_unknown_method_is_32601(agent):
    response = rpc(agent.socket_path, "vpn.teleport")
    assert "error" in response
    assert response["error"]["code"] == -32601
    assert "vpn.teleport" in response["error"]["message"]


def test_stub_methods_return_not_implemented(agent):
    assert "vpn.on" not in STUB_METHODS  # Ф2a: реализован в vpn.py
    assert "panic.disable_all" not in STUB_METHODS  # Ф7a: реализован
    assert "telegram.config" not in STUB_METHODS  # Ф7b: чтение конфига
    assert "app.uninstall_plan" not in STUB_METHODS  # Ф7b: план удаления
    # Ф8 закрыл последние заглушки: health.get, refilter.*, route.*, telegram.mode,
    # tgws.*, zapret.*, wizard.test. Список обязан остаться пустым.
    assert STUB_METHODS == frozenset()
    for method in sorted(STUB_METHODS):
        result = rpc(agent.socket_path, method)["result"]
        assert result == {"ok": False, "error": "not_implemented"}, method


def test_service_methods_dispatch_and_validate(agent, monkeypatch):
    monkeypatch.setenv("OMAVPN_ZAPRET_UNIT", "zapret.service")
    """Ф8: методы отвечают, валидируют params и не зовут реальный systemctl."""
    import subprocess

    from omavpn_core import actions, vpn

    health = rpc(agent.socket_path, "health.get")["result"]
    assert health["ok"] is True
    assert health["age"] >= 0

    bad_route = rpc(
        agent.socket_path, "route.set", {"domain": "example.com", "path": "tunnel"}
    )
    assert bad_route["error"]["code"] == -32602
    bad_mode = rpc(agent.socket_path, "telegram.mode", {"mode": "через-луну"})
    assert bad_mode["error"]["code"] == -32602

    omavpn_calls: list[list[str]] = []

    def fake_omavpn(args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        omavpn_calls.append([str(item) for item in args])
        return 0, '{"ok": true, "setting": "proxy", "path": "proxy"}', ""

    monkeypatch.setattr(vpn, "run_omavpn", fake_omavpn)
    telegram = rpc(agent.socket_path, "telegram.mode", {"mode": "proxy"})["result"]
    assert telegram["ok"] is True
    assert omavpn_calls == [["--json", "telegram", "proxy", "--no-restart"]]

    systemctl_calls: list[list[str]] = []

    def fake_systemctl(command, timeout=actions.SYSTEMCTL_TIMEOUT):
        systemctl_calls.append([str(item) for item in command])
        return subprocess.CompletedProcess(
            systemctl_calls[-1],
            1,
            "",
            "Failed to start zapret.service: Interactive authentication required.",
        )

    monkeypatch.setattr(actions, "_run_command", fake_systemctl)
    zapret = rpc(agent.socket_path, "zapret.start")["result"]
    # Без прав честный отказ, а не pkexec и не падение.
    assert zapret["ok"] is False
    assert zapret["error"] == "needs_privileges"
    assert systemctl_calls == [["systemctl", "enable", "--now", "zapret.service"]]




def test_invalid_json_and_bad_params(agent):
    parse_error = raw_call(agent.socket_path, b"{oops\n")
    assert parse_error["error"]["code"] == -32700

    bad_params = rpc(agent.socket_path, "status.get", [1, 2])
    assert bad_params["error"]["code"] == -32602

    no_job = rpc(agent.socket_path, "job.status", {})
    assert no_job["error"]["code"] == -32602

    unknown_job = rpc(agent.socket_path, "job.status", {"job_id": "j-999"})
    assert unknown_job["error"]["code"] == -32602


def test_socket_permissions(agent):
    socket_mode = stat.S_IMODE(agent.socket_path.stat().st_mode)
    dir_mode = stat.S_IMODE(agent.socket_path.parent.stat().st_mode)
    assert socket_mode == 0o600
    assert dir_mode == 0o700


def test_watch_sends_initial_state_then_events(agent):
    request = {
        "jsonrpc": "2.0",
        "id": 7,
        "method": "events.watch",
        "params": {"count": 2},
    }
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(5)
        client.connect(str(agent.socket_path))
        client.sendall((json.dumps(request) + "\n").encode("utf-8"))
        reader = client.makefile("rb")
        # Первое событие — начальный снапшот, его отправляет сам сервер;
        # после него подписка точно активна, можно генерировать событие.
        first = json.loads(reader.readline())
        agent.api.bus.emit({"type": "notice", "text": "тест"})
        second = json.loads(reader.readline())
        final = json.loads(reader.readline())
        reader.close()

    events = [first["params"], second["params"]]
    assert events[0]["type"] == "state"
    assert events[1]["type"] == "notice"
    assert final["id"] == 7
    assert final["result"]["count"] == 2


# --- VPN (Ф2a): методы идут в vpn.py, subprocess всегда подменён ----------


def test_vpn_profiles_returns_normalized_list(agent, monkeypatch):
    payload = json.dumps(
        {"ok": True, "profiles": [{"index": 0, "name": "Германия", "node_count": 3}]}
    )
    monkeypatch.setattr(vpn, "run_omavpn", lambda *a, **kw: (0, payload, ""))

    result = rpc(agent.socket_path, "vpn.profiles")["result"]
    assert result["ok"] is True
    assert result["profiles"] == [{"index": 0, "name": "Германия", "servers": 3}]


def test_vpn_on_calls_module_action(agent, monkeypatch):
    calls: list[str] = []

    def fake_on(**kwargs):
        calls.append("on")
        return {"ok": True, "state": "on", "via": "mock"}

    monkeypatch.setattr(vpn, "on", fake_on)
    result = rpc(agent.socket_path, "vpn.on")["result"]
    assert result == {"ok": True, "state": "on", "via": "mock"}
    assert calls == ["on"]


def test_vpn_best_returns_job_id_and_second_is_busy(agent, monkeypatch):
    gate = threading.Event()

    def fake_run(args, timeout=0, *, path=None):
        gate.wait(5)
        return 0, json.dumps({"ok": True, "best": {"profile_index": 0, "index": 1}}), ""

    monkeypatch.setattr(vpn, "run_omavpn", fake_run)
    try:
        first = rpc(agent.socket_path, "vpn.best")["result"]
        assert first["accepted"] is True
        assert first["job_id"].startswith("j-")

        second = rpc(agent.socket_path, "vpn.best")["result"]
        assert second["accepted"] is False
        assert second["reason"] == "busy"
        assert second["job_id"] == first["job_id"]
    finally:
        gate.set()
    assert agent.api.jobs.wait(first["job_id"], timeout=5)


def test_vpn_bad_params_are_32602(agent, monkeypatch):
    monkeypatch.setattr(vpn, "run_omavpn", lambda *a, **kw: (0, '{"ok": true}', ""))
    assert rpc(agent.socket_path, "vpn.mode", {"mode": "system"})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "vpn.strict", {})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "vpn.select", {})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "vpn.subscription.set", {})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "vpn.teleport")["error"]["code"] == -32601


def test_vpn_subscription_get_and_set_via_api(agent, monkeypatch):
    monkeypatch.delenv("OMAVPN_SUB_URL", raising=False)
    empty = rpc(agent.socket_path, "vpn.subscription.get")["result"]
    assert empty["ok"] is True and empty["url"] == ""

    saved = rpc(
        agent.socket_path, "vpn.subscription.set", {"url": "https://sub.example.com/x"}
    )["result"]
    assert saved["ok"] is True and saved["changed"] is True

    current = rpc(agent.socket_path, "vpn.subscription.get")["result"]
    assert current["url"] == "https://sub.example.com/x"

    bad = rpc(
        agent.socket_path, "vpn.subscription.set", {"url": "ftp://sub.example.com/x"}
    )["result"]
    assert bad["ok"] is False
    assert current["file"] and Path(current["file"]).read_text(encoding="utf-8") == (
        "https://sub.example.com/x\n"
    )


# --- профили (Ф3): profile.* идут в profiles.py, subprocess подменён ------


class _FakeRun:
    """Подмена ``vpn.run_omavpn``: копит args, отдаёт очередь ответов."""

    def __init__(self, *payloads: str | tuple[int, str, str]) -> None:
        self.calls: list[list[str]] = []
        self.payloads = list(payloads)

    def __call__(self, args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        self.calls.append([str(item) for item in args])
        payload = self.payloads.pop(0) if self.payloads else '{"ok": true}'
        if isinstance(payload, tuple):
            return payload
        return 0, payload, ""


def test_profile_stubs_are_gone():
    for method in ("profile.list", "profile.apply", "profile.create",
                   "profile.update", "profile.delete", "profile.template"):
        assert method not in STUB_METHODS, method


def test_profile_template_and_create_via_api(agent):
    all_templates = rpc(agent.socket_path, "profile.template")["result"]
    assert all_templates["ok"] is True
    assert len(all_templates["templates"]) == len(profiles.BUILTIN_TEMPLATES)

    single = rpc(agent.socket_path, "profile.template", {"id": "twitch"})["result"]
    assert single["template"]["kind"] == "stream"
    assert "twitch.tv" in single["template"]["domains"]

    unknown = rpc(agent.socket_path, "profile.template", {"id": "нет-такого"})
    assert unknown["error"]["code"] == -32602

    created = rpc(
        agent.socket_path, "profile.create", {"template": "twitch"}
    )["result"]
    assert created["ok"] is True
    profile = created["profile"]
    assert profile["id"] == "twitch"
    assert profile["kind"] == "stream" and profile["path"] == "proxy"
    assert profile["domains"] == single["template"]["domains"]
    assert profile["enabled"] is False

    listed = rpc(agent.socket_path, "profile.list")["result"]
    assert [item["id"] for item in listed["profiles"]] == ["twitch"]


def test_profile_apply_calls_route_set_without_restart(agent, monkeypatch):
    created = rpc(agent.socket_path, "profile.create", {
        "name": "Мой туннель", "kind": "stream", "path": "proxy",
        "domains": ["twitch.tv", "ttvnw.net"],
    })["result"]["profile"]
    fake = _FakeRun(
        json.dumps({"ok": True, "overrides": []}),
        json.dumps({"ok": True}),
        json.dumps({"ok": True}),
        json.dumps({"ok": True, "overrides": [
            {"domain": "twitch.tv", "path": "proxy", "reason": f"profile:{created['id']}"},
            {"domain": "ttvnw.net", "path": "proxy", "reason": f"profile:{created['id']}"},
        ]}),
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = rpc(agent.socket_path, "profile.apply", {"id": created["id"]})["result"]

    assert result["ok"] is True
    assert result["applied"] == ["twitch.tv", "ttvnw.net"]
    sets = [call for call in fake.calls if "set" in call]
    assert len(sets) == 2
    for call in sets:
        assert "--no-restart" in call
        assert call[call.index("--reason") + 1] == f"profile:{created['id']}"

    active = rpc(agent.socket_path, "profile.active")["result"]
    assert active["ok"] is True
    assert [item["id"] for item in active["profiles"]] == [created["id"]]
    assert active["orphans"] == []


def test_profile_process_only_refused_via_api(agent, monkeypatch):
    created = rpc(agent.socket_path, "profile.create", {"template": "cs2"})["result"]["profile"]
    fake = _FakeRun()
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = rpc(agent.socket_path, "profile.apply", {"id": created["id"]})["result"]

    assert result["ok"] is False
    assert result["error"] == "unsupported_process_rules"
    assert fake.calls == []


def test_profile_invalid_params_via_api(agent):
    bad_domain = rpc(agent.socket_path, "profile.create", {
        "name": "x", "kind": "game", "path": "proxy", "domains": ["https://x.com/a"],
    })
    assert bad_domain["error"]["code"] == -32602

    no_id = rpc(agent.socket_path, "profile.apply", {})
    assert no_id["error"]["code"] == -32602

    missing = rpc(agent.socket_path, "profile.delete", {"id": "нет"})["result"]
    assert missing["ok"] is False and missing["error"] == "not_found"


def test_profile_update_and_delete_via_api(agent, monkeypatch):
    created = rpc(agent.socket_path, "profile.create", {
        "name": "Roblox", "kind": "game", "path": "proxy", "domains": ["roblox.com"],
    })["result"]["profile"]

    renamed = rpc(agent.socket_path, "profile.update",
                  {"id": created["id"], "name": "Роблокс"})["result"]
    assert renamed["ok"] is True and renamed["profile"]["name"] == "Роблокс"

    fake = _FakeRun(json.dumps({"ok": True, "overrides": []}))
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    deleted = rpc(agent.socket_path, "profile.delete", {"id": created["id"]})["result"]
    assert deleted["ok"] is True and deleted["deleted"] is True
    assert rpc(agent.socket_path, "profile.list")["result"]["profiles"] == []
    assert fake.calls == [["--json", "route", "list"]]


# --- сценарии, перенос и мастер (Ф5): реальные вызовы вместо заглушек -----


def test_f5_methods_are_not_stubs():
    for method in (
        "preset.apply",
        "preset.state",
        "transfer.export",
        "transfer.import",
        "wizard.status",
        "wizard.next",
        "wizard.back",
        "wizard.skip",
        "wizard.finish",
        "wizard.later",
        "wizard.reset",
    ):
        assert method not in STUB_METHODS, method
    assert "wizard.test" not in STUB_METHODS  # Ф8: быстрый тест реализован


def test_preset_apply_and_state_via_api(agent):
    initial = rpc(agent.socket_path, "preset.state")["result"]
    assert initial["ok"] is True
    assert len(initial["presets"]) == 2
    assert initial["active"]["id"] == "" and initial["active"]["active"] is False

    applied = rpc(agent.socket_path, "preset.apply", {"id": "just"})["result"]
    assert applied["ok"] is True and applied["id"] == "just"

    saved = config.load_settings().data
    assert saved["youtube_via_vpn"] is False
    assert saved["scenario_snapshot"]["youtube_via_vpn"] is False

    current = rpc(agent.socket_path, "preset.state")["result"]
    assert current["active"]["id"] == "just"
    assert current["active"]["changed"] is False

    assert rpc(agent.socket_path, "preset.apply", {"id": "нет"})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "preset.apply", {})["error"]["code"] == -32602


def test_transfer_export_and_import_via_api(agent):
    config.save_settings({"mtu": 1400})

    exported = rpc(agent.socket_path, "transfer.export")["result"]
    assert exported["ok"] is True
    assert exported["version"] == 1 and "settings" in exported
    assert rpc(
        agent.socket_path, "transfer.export", {"include_secrets": "yes"}
    )["error"]["code"] == -32602

    report = rpc(
        agent.socket_path,
        "transfer.import",
        {"payload": {"version": 1, "app": "omavpn", "settings": {"mtu": 1500}}},
    )["result"]
    assert report["ok"] is True and report["applied"] == ["mtu"]
    assert Path(report["backup"]).exists()
    assert config.load_settings().data["mtu"] == 1500

    no_payload = rpc(agent.socket_path, "transfer.import", {})
    assert no_payload["error"]["code"] == -32602


def test_transfer_subscription_roundtrip_via_api(agent):
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_text("https://example.invalid/demo\n", encoding="utf-8")

    exported = rpc(
        agent.socket_path, "transfer.export", {"include_secrets": True}
    )["result"]
    assert exported["secrets_included"] is True
    assert exported["settings"]["subscription_url"] == "https://example.invalid/demo"

    subscription.unlink()
    report = rpc(
        agent.socket_path, "transfer.import", {"payload": exported}
    )["result"]
    assert report["ok"] is True
    assert "subscription_url" in report["applied"]
    assert subscription.read_text(encoding="utf-8").strip() == (
        "https://example.invalid/demo"
    )


def test_wizard_via_api(agent):
    fresh = rpc(agent.socket_path, "wizard.status")["result"]
    assert fresh["ok"] is True and fresh["step"] == "transfer" and fresh["total"] == 8

    for _ in range(5):
        rpc(agent.socket_path, "wizard.next")

    at_strategy = rpc(agent.socket_path, "wizard.status")["result"]
    assert at_strategy["step"] == "strategy"
    refused = rpc(agent.socket_path, "wizard.skip", {"step": "strategy"})
    assert refused["error"]["code"] == -32602

    finished = rpc(agent.socket_path, "wizard.finish")["result"]
    assert finished["step"] == "done" and finished["needed"] is False
    assert state_mod.load_state()["wizard"]["step"] == "done"

    reset = rpc(agent.socket_path, "wizard.reset")["result"]
    assert reset["step"] == "transfer"
    assert state_mod.load_state()["wizard"]["step"] == "transfer"

    later = rpc(agent.socket_path, "wizard.later", {"seconds": 3600})["result"]
    assert later["ok"] is True and later["needed"] is True
    assert later["snooze_until"] > 0
    assert state_mod.load_state()["wizard"]["snooze_until"] == later["snooze_until"]

    quick = rpc(agent.socket_path, "wizard.test")["result"]
    # Ф8: тест мастера — диагноз без сети (своих проверок нет).
    assert quick["ok"] is False  # intent on, VPN off — честный down
    assert quick["level"] == "down"
    assert any(item["id"] == "vpn_off" for item in quick["items"])
    assert quick["checks"] == []


def test_f6_methods_are_not_stubs():
    for method in (
        "history.get",
        "diagnose.get",
        "checks.list",
        "checks.add",
        "checks.update",
        "checks.delete",
        "checks.run",
    ):
        assert method not in STUB_METHODS, method


def test_snapshot_and_history_share_live_daily_summary(agent, monkeypatch):
    now = 1_800_000_000
    monkeypatch.setattr(history, "time", types.SimpleNamespace(time=lambda: now))
    for checked in (now - 7200, now):
        snapshot = state_mod.initial_state()
        snapshot["health"].update(checked=checked, level="ok", stale=False)
        history.append(snapshot, now=checked)

    daily = rpc(agent.socket_path, "status.snapshot")["result"]["history_summary"]
    report = rpc(agent.socket_path, "history.get", {"hours": 1})["result"]
    assert daily["checks"] == 2, "snapshot must not use the stale persisted summary"
    assert report["history_summary"] == daily
    assert report["summary"]["checks"] == 1
    assert report["rows"] == []


def test_history_and_diagnose_via_api(agent):
    hist = rpc(agent.socket_path, "history.get")["result"]
    assert hist["ok"] is True and isinstance(hist["rows"], list)

    diag = rpc(agent.socket_path, "diagnose.get")["result"]
    assert diag["ok"] is True and isinstance(diag["items"], list)


def test_history_get_clamps_window_to_max_age(agent):
    """hours больше срока хранения — окно 48, а не молчаливые 24; ≤0 — сутки."""
    report = rpc(agent.socket_path, "history.get", {"hours": 168})["result"]
    assert report["summary"]["window"] == history.MAX_AGE_HOURS
    # Сохранённая в state суточная сводка остаётся суточной.
    assert report["history_summary"]["window"] == history.DEFAULT_WINDOW_HOURS

    zero = rpc(agent.socket_path, "history.get", {"hours": 0})["result"]
    assert zero["summary"]["window"] == history.DEFAULT_WINDOW_HOURS
    negative = rpc(agent.socket_path, "history.get", {"hours": -5})["result"]
    assert negative["summary"]["window"] == history.DEFAULT_WINDOW_HOURS


def test_checks_crud_via_api(agent):
    empty = rpc(agent.socket_path, "checks.list")["result"]
    assert empty["ok"] is True and empty["checks"] == []

    added = rpc(
        agent.socket_path,
        "checks.add",
        {"check": {"id": "cf", "name": "Cloudflare", "kind": "tcp",
                   "target": "1.1.1.1:443"}},
    )["result"]
    assert added["ok"] is True
    assert any(row["id"] == "cf" for row in added["checks"])

    listed = rpc(agent.socket_path, "checks.list")["result"]
    assert [row["id"] for row in listed["checks"]] == ["cf"]

    updated = rpc(
        agent.socket_path, "checks.update", {"id": "cf", "check": {"name": "CF DNS"}}
    )["result"]
    assert updated["ok"] is True
    assert updated["checks"][0]["name"] == "CF DNS"

    deleted = rpc(agent.socket_path, "checks.delete", {"id": "cf"})["result"]
    assert deleted["ok"] is True and deleted["checks"] == []

    assert rpc(agent.socket_path, "checks.delete", {"id": "nope"})["error"]["code"] == -32602


def test_settings_setters_via_api(agent):
    assert rpc(agent.socket_path, "theme.set", {"value": "dark"})["result"]["theme"] == "dark"
    assert rpc(agent.socket_path, "autoconnect.set", {"value": True})["result"]["autoconnect"] is True
    assert rpc(agent.socket_path, "youtube.via_vpn", {"value": False})["result"]["youtube_via_vpn"] is False
    assert rpc(agent.socket_path, "discord.via", {"value": "vpn"})["result"]["discord_via"] == "vpn"

    saved = config.load_settings().data
    assert saved["theme"] == "dark"
    assert saved["discord_via"] == "vpn"

    assert rpc(agent.socket_path, "theme.set", {"value": "neon"})["error"]["code"] == -32602
    assert rpc(agent.socket_path, "discord.via", {"value": "carrier-pigeon"})["error"]["code"] == -32602


def test_youtube_via_vpn_accepts_legacy_keys(agent):
    """Старые клиенты слали ``via_vpn`` — синоним ключа youtube_via_vpn."""
    assert (
        rpc(agent.socket_path, "youtube.via_vpn", {"via_vpn": True})["result"][
            "youtube_via_vpn"
        ]
        is True
    )
    assert (
        rpc(agent.socket_path, "youtube.via_vpn", {"value": True})["result"][
            "youtube_via_vpn"
        ]
        is True
    )
    assert rpc(agent.socket_path, "youtube.via_vpn", {"via_vpn": "yes"})["error"][
        "code"
    ] == -32602


def test_tgws_stop_routes_to_actions(agent, monkeypatch):
    """tgws.stop идёт в actions.tgws, а не в несуществующий zapret/omavpn."""
    import subprocess

    from omavpn_core import actions

    calls: list[list[str]] = []

    def fake_systemctl(command, timeout=actions.SYSTEMCTL_TIMEOUT):
        calls.append([str(item) for item in command])
        return subprocess.CompletedProcess(calls[-1], 0, "", "")

    monkeypatch.setattr(actions, "_run_command", fake_systemctl)

    result = rpc(agent.socket_path, "tgws.stop")["result"]

    assert result["ok"] is True
    assert calls == [["systemctl", "--user", "stop", "tg-ws-proxy.service"]]


def test_mark_pending_apply_live_tunnel_flags_restart(sandbox, monkeypatch):
    """Живой туннель: правка сохранена, но применится только после рестарта."""
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox)._mark_pending_apply({"ok": True, "changed": True})

    assert result["pending_apply"] is True
    assert result["requires_restart"] is True
    assert "применится при следующем перезапуске" in result["note"]


def test_mark_pending_apply_live_by_sbox_alive(sandbox, monkeypatch):
    """state=off, но процесс sing-box жив — туннель считается живым."""
    monkeypatch.setattr(
        state_mod, "load_state", lambda root: {"vpn": {"state": "off", "sbox_alive": True}}
    )

    result = Api(root=sandbox)._mark_pending_apply({"ok": True, "changed": True})

    assert result["pending_apply"] is True
    assert result["requires_restart"] is True


def test_mark_pending_apply_dead_tunnel_not_flagged(sandbox, monkeypatch):
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "off"}})

    result = Api(root=sandbox)._mark_pending_apply({"ok": True, "changed": True})

    assert "pending_apply" not in result
    assert "requires_restart" not in result


def test_mark_pending_apply_requires_ok_and_changed(sandbox, monkeypatch):
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})
    api = Api(root=sandbox)

    assert "pending_apply" not in api._mark_pending_apply({"ok": False, "changed": True})
    assert "pending_apply" not in api._mark_pending_apply({"ok": True, "changed": False})


def test_telegram_config_masks_secret(agent):
    """Готовый конфиг Telegram: секрет MTProto наружу целиком не уходит."""
    snapshot = state_mod.initial_state()
    snapshot["vpn"]["socks_port"] = 10808
    snapshot["tgwsproxy"].update({"installed": True, "running": True, "port": 1443})
    state_mod.save_state(snapshot)
    tgws_dir = Path(os.environ["OMAVPN_ROOT"]) / ".config" / "TgWsProxy"
    tgws_dir.mkdir(parents=True)
    secret = "abcdef0123456789abcdef0123456789"
    (tgws_dir / "config.json").write_text(
        json.dumps({"secret": secret, "port": 1443}), encoding="utf-8"
    )

    result = rpc(agent.socket_path, "telegram.config")["result"]
    assert result["ok"] is True
    assert result["mode"] == "tgws"
    assert result["socks_host"] == "127.0.0.1"
    assert result["socks_port"] == 10808
    assert result["tg_url"].startswith("tg://proxy?")
    assert result["secret_configured"] is True
    assert len(result["instructions"]) >= 2
    # Секрет не отдаётся ни в каком виде; остаётся только маска.
    assert secret not in json.dumps(result, ensure_ascii=False)
    assert "secret=dd" in result["tg_url"] and "…" in result["tg_url"]


def test_telegram_config_has_client_links_and_api_proxy(agent):
    """Карточка получает обе ссылки, путь клиента и вход Bot API."""
    snapshot = state_mod.initial_state()
    snapshot["vpn"]["socks_port"] = 10808
    snapshot["tgwsproxy"].update({"installed": True, "running": True, "port": 1443})
    # Панель берёт путь из routes.telegram_path — так его кладёт status.py.
    snapshot.setdefault("routes", {})["telegram_path"] = {"client": "socks5"}
    state_mod.save_state(snapshot)
    tgws_dir = Path(os.environ["OMAVPN_ROOT"]) / ".config" / "TgWsProxy"
    tgws_dir.mkdir(parents=True)
    secret = "0123456789abcdef0123456789abcdef"
    (tgws_dir / "config.json").write_text(
        json.dumps({"secret": secret, "port": 1443}), encoding="utf-8"
    )

    result = rpc(agent.socket_path, "telegram.config")["result"]

    assert result["client"] == "socks5"
    assert result["mtproto_url"] == result["tg_url"]
    assert result["socks_url"] == "tg://socks?server=127.0.0.1&port=10808"
    assert result["api_proxy"] == "http://127.0.0.1:10810"
    assert result["api_env"] == "HTTPS_PROXY=http://127.0.0.1:10810"
    assert "MTProto 1443" in result["auto_switch_hint"]
    assert "SOCKS5 10808" in result["auto_switch_hint"]
    # Полного секрета нет ни в одной ссылке, в том числе в новой mtproto_url.
    assert secret not in json.dumps(result, ensure_ascii=False)
    assert result["mtproto_url"].count(secret[:2]) == 1


def test_telegram_config_keeps_direct_client(agent):
    """`client="direct"` доходит до карточки как есть, а не глушится в пусто."""
    snapshot = state_mod.initial_state()
    snapshot.setdefault("routes", {})["telegram_path"] = {"client": "direct"}
    state_mod.save_state(snapshot)

    result = rpc(agent.socket_path, "telegram.config")["result"]

    assert result["ok"] is True
    assert result["client"] == "direct"


def test_telegram_config_falls_back_to_socks5(agent):
    """Без tg-ws-proxy карточка предлагает Xray SOCKS5 и честно молчит о секрете."""
    result = rpc(agent.socket_path, "telegram.config")["result"]
    assert result["ok"] is True
    assert result["mode"] == "xray"
    assert result["secret_configured"] is False
    assert result["tg_url"].startswith("tg://proxy?")
    # Снапшота о пути нет, мост не запущен — клиент не определён.
    assert result["client"] == ""
    assert result["socks_url"] == "tg://socks?server=127.0.0.1&port=10808"
    assert any("SOCKS5" in line for line in result["instructions"])


def _make_v4_artifacts(home: Path) -> tuple[Path, Path, Path]:
    """Положить v4-артефакты (agent/ctl/unit) с маркерами, как после install.sh."""
    bin_dir = home / ".local" / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    agent_script = bin_dir / "omavpn-agent"
    agent_script.write_text(
        "#!/usr/bin/env python3\nfrom omavpn_core.server import AgentServer\n",
        encoding="utf-8",
    )
    ctl_script = bin_dir / "omavpnctl"
    ctl_script.write_text("#!/usr/bin/env python3\nimport omavpn_core.api\n", encoding="utf-8")
    units_dir = home / ".config" / "systemd" / "user"
    units_dir.mkdir(parents=True, exist_ok=True)
    unit = units_dir / "omavpn-agent.service"
    unit.write_text("[Service]\nExecStart=%h/.local/bin/omavpn-agent\n", encoding="utf-8")
    return agent_script, ctl_script, unit


def test_uninstall_plan_only_reads(agent):
    """План удаления перечисляет реальные v4-цели и ничего не удаляет."""
    home = paths.root()
    agent_script, ctl_script, unit = _make_v4_artifacts(home)
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    plan = rpc(agent.socket_path, "app.uninstall_plan")["result"]
    assert plan["ok"] is True
    assert plan["remove_settings"] is False
    assert plan["settings_dir"] == str(paths.config_dir())
    # files — только то, что реально снимает app.uninstall: v4 agent/ctl/unit.
    assert set(plan["files"]) == {str(agent_script), str(ctl_script), str(unit)}
    # Ни v3-скриптов, ни каталогов настроек в списке файлов нет.
    assert not any(path.endswith("/.local/bin/omavpn") for path in plan["files"])
    assert str(paths.config_dir()) not in plan["files"]
    assert str(paths.state_dir()) not in plan["files"]
    assert isinstance(plan["skipped"], list)
    assert set(plan["settings"]) >= {"remove", "dirs", "reason"}
    # v4 есть, чужой версии нет — настройки готовы к удалению по галочке.
    assert plan["settings"]["remove"] is True
    assert plan["settings"]["reason"] == ""
    assert set(plan["settings"]["dirs"]) == {str(paths.config_dir()), str(paths.state_dir())}
    # План ничего не удалил.
    for path in (agent_script, ctl_script, unit):
        assert path.exists()
    assert paths.settings_path().exists()
    assert paths.state_path().exists()

    purge = rpc(agent.socket_path, "app.uninstall_plan", {"with_settings": True})["result"]
    assert purge["ok"] is True
    assert purge["remove_settings"] is True
    # Даже с with_settings files остаются только v4-целями, каталоги — в settings.
    assert set(purge["files"]) == {str(agent_script), str(ctl_script), str(unit)}
    assert purge["settings"]["remove"] is True
    assert paths.config_dir().exists() and paths.state_dir().exists()

    bad = rpc(agent.socket_path, "app.uninstall_plan", {"with_settings": "yes"})
    assert bad["error"]["code"] == -32602


def test_uninstall_plan_blocks_settings_for_other_version(agent):
    """Чужая (не v4) версия в ~/.local/bin запрещает снимать общие настройки."""
    home = paths.root()
    _make_v4_artifacts(home)
    legacy = home / ".local" / "bin" / "omavpn"
    legacy.write_text("#!/usr/bin/env python3\nprint('omavpn v3')\n", encoding="utf-8")
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    plan = rpc(agent.socket_path, "app.uninstall_plan", {"with_settings": True})["result"]
    assert plan["settings"]["remove"] is False
    assert plan["settings"]["dirs"] == []
    assert "другая версия" in plan["settings"]["reason"]

    result = rpc(agent.socket_path, "app.uninstall", {"with_settings": True})["result"]
    assert result["ok"] is True
    assert paths.config_dir().exists() and paths.state_path().exists()
    assert any(
        item["path"] == str(paths.config_dir())
        and "другая версия" in item["reason"]
        for item in result["skipped"]
    )


def test_uninstall_plan_settings_ready_when_only_v4(agent):
    """Только v4, других версий нет — remove=true, dirs = config/state."""
    home = paths.root()
    _make_v4_artifacts(home)
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    plan = rpc(agent.socket_path, "app.uninstall_plan", {"with_settings": True})["result"]
    assert plan["settings"]["remove"] is True
    assert set(plan["settings"]["dirs"]) == {
        str(paths.config_dir()),
        str(paths.state_dir()),
    }
    assert plan["settings"]["reason"] == ""


def test_uninstall_removes_only_v4_artifacts(agent):
    """app.uninstall снимает v4 по маркеру; боевой v3 и его данные не трогает."""
    home = paths.root()
    bin_dir = home / ".local" / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    agent_script = bin_dir / "omavpn-agent"
    agent_script.write_text(
        "#!/usr/bin/env python3\nfrom omavpn_core.server import AgentServer\n",
        encoding="utf-8",
    )
    ctl_script = bin_dir / "omavpnctl"
    ctl_script.write_text("#!/usr/bin/env python3\nimport omavpn_core.api\n", encoding="utf-8")
    # Боевой CLI v3: то же имя семейства, но без маркера v4 — удалять нельзя.
    legacy = bin_dir / "omavpn"
    legacy.write_text("#!/usr/bin/env python3\nprint('omavpn v3')\n", encoding="utf-8")
    units_dir = home / ".config" / "systemd" / "user"
    units_dir.mkdir(parents=True, exist_ok=True)
    unit = units_dir / "omavpn-agent.service"
    unit.write_text("[Service]\nExecStart=%h/.local/bin/omavpn-agent\n", encoding="utf-8")
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    result = rpc(agent.socket_path, "app.uninstall")["result"]

    assert result["ok"] is True
    assert result["errors"] == []
    for path in (agent_script, ctl_script, unit):
        assert str(path) in result["removed"]
        assert not path.exists()
    assert legacy.exists()
    assert str(legacy) not in result["removed"]
    # Без with_settings каталоги настроек на месте и честно в skipped.
    assert paths.config_dir().exists() and paths.state_path().exists()
    assert any(
        item["path"] == str(paths.config_dir()) for item in result["skipped"]
    )


def test_uninstall_keeps_file_without_v4_marker(agent):
    """Файл с нашим именем, но без маркера v4, — чужой: не удаляем."""
    home = paths.root()
    ctl = home / ".local" / "bin" / "omavpnctl"
    ctl.parent.mkdir(parents=True, exist_ok=True)
    ctl.write_text("#!/bin/sh\necho 'какой-то другой omavpnctl'\n", encoding="utf-8")

    result = rpc(agent.socket_path, "app.uninstall")["result"]

    assert result["ok"] is True
    assert ctl.exists()
    assert str(ctl) not in result["removed"]
    assert any(
        item["path"] == str(ctl) and item["reason"] == "нет маркера v4"
        for item in result["skipped"]
    )


def test_uninstall_with_settings_purges_v4_data(agent):
    home = paths.root()
    ctl = home / ".local" / "bin" / "omavpnctl"
    ctl.parent.mkdir(parents=True, exist_ok=True)
    ctl.write_text("#!/usr/bin/env python3\nimport omavpn_core.api\n", encoding="utf-8")
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    result = rpc(agent.socket_path, "app.uninstall", {"with_settings": True})["result"]

    assert result["ok"] is True
    assert not paths.config_dir().exists()
    assert not paths.state_dir().exists()
    assert str(paths.config_dir()) in result["removed"]
    assert str(paths.state_dir()) in result["removed"]


def test_uninstall_with_settings_keeps_data_when_v4_absent(agent):
    """Нет артефактов v4 — with_settings не стирает живые данные v3."""
    config.save_settings({})
    state_mod.save_state(state_mod.initial_state())

    result = rpc(agent.socket_path, "app.uninstall", {"with_settings": True})["result"]

    assert result["ok"] is True
    assert result["removed"] == []
    assert paths.config_dir().exists() and paths.state_path().exists()
    assert any(
        item["path"] == str(paths.config_dir()) and "v4 не найден" in item["reason"]
        for item in result["skipped"]
    )


def test_uninstall_validates_with_settings(agent):
    bad = rpc(agent.socket_path, "app.uninstall", {"with_settings": "yes"})
    assert bad["error"]["code"] == -32602


@pytest.mark.parametrize("method", ["wizard.quick_setup", "wizard.vpn_setup"])
def test_wizard_vpn_setup_leaves_zapret_alone(tmp_path, monkeypatch, method):
    from omavpn_core import actions as actions_mod, vpn as vpn_mod

    monkeypatch.setattr(vpn_mod, "on", lambda **k: {"ok": True})
    monkeypatch.setattr(actions_mod, "zapret", lambda op: pytest.fail(f"unexpected zapret {op}"))

    inst = Api(root=tmp_path)
    res = inst.call(method, {"preset": "just"})

    by_id = {s["id"]: s for s in res["steps"]}
    assert by_id["preset"]["ok"] is True
    assert by_id["vpn"]["ok"] is True
    assert by_id["autoconnect"]["ok"] is True
    assert "zapret" not in by_id
    assert res["ok"] is True
    assert res["wizard"]["needed"] is False         # мастер закрыт
    # D-050/5G.2: setup сохранил НОВЫЙ конфиг (чистый apply — значения
    # сценария + снимок; без снимка setup «сохранил бы старые настройки»)
    saved = config.load_settings(tmp_path).data
    assert saved["routing_mode"] == "normal"
    assert saved["scenario_snapshot"] == {
        "routing_mode": "normal",
        "youtube_via_vpn": False,
        "blocked_list_enabled": True,
        "discord_via": "zapret",
        "strict_route": False,
    }


def test_updates_auto_applies_via_cli(tmp_path, monkeypatch):
    """Явный RPC updates.auto: CLI запускается с --apply, юнит-проверка не стартует."""
    from omavpn_core import api as api_mod

    binary = tmp_path / ".local" / "bin" / "omavpn-updater"
    binary.parent.mkdir(parents=True)
    binary.write_text("#!/bin/sh\n", encoding="utf-8")

    def no_systemctl(*args, **kwargs):
        pytest.fail("юнит таймера только проверяет — systemctl не нужен")

    monkeypatch.setattr(api_mod.subprocess, "run", no_systemctl)
    launched = []

    def fake_popen(argv, **kwargs):
        launched.append((argv, kwargs))
        return types.SimpleNamespace(pid=1)

    monkeypatch.setattr(api_mod.subprocess, "Popen", fake_popen)

    res = Api(root=tmp_path).call("updates.auto")

    assert res["ok"] is True and res["started"] is True
    assert res["unit"] is None
    argv, kwargs = launched[0]
    assert argv == [str(binary), "--auto-json", "--apply"]
    assert kwargs["start_new_session"] is True
    assert "/usr/bin" in kwargs["env"]["PATH"]


def test_updates_auto_without_cli_is_error(tmp_path, monkeypatch):
    """CLI нет — честная ошибка, а не «обновление запущено»."""
    from omavpn_core import api as api_mod

    monkeypatch.setattr(api_mod.shutil, "which", lambda *_: None)
    monkeypatch.setattr(
        api_mod.subprocess, "Popen", lambda *a, **kw: pytest.fail("нечего запускать")
    )

    res = Api(root=tmp_path).call("updates.auto")

    assert res["ok"] is False
    assert "не найден" in res["error"]


def test_updates_update_component_does_not_pass_fetch(tmp_path):
    """RPC обновления компонента не должен падать TypeError из-за fetch.

    update_component в updater.py не принимает fetch; раньше он попадал туда
    из общего callbacks и RPC отвечал -32603. tgws — безопасный manual-отказ
    без сети и установки, но сигнатура проверяется до тела.
    """
    res = Api(root=tmp_path).call("updates.update_component", {"name": "tgws"})

    assert res["ok"] is False
    assert res.get("manual") is True
    assert "TypeError" not in " ".join(str(v) for v in res.get("errors", {}).values())



def _write_tgws_config(root: Path, secret: str, port: int = 1443) -> None:
    tgws_dir = root / ".config" / "TgWsProxy"
    tgws_dir.mkdir(parents=True, exist_ok=True)
    (tgws_dir / "config.json").write_text(
        json.dumps({"secret": secret, "port": port}), encoding="utf-8"
    )


def test_telegram_secret_returns_real_key(agent):
    """telegram.secret — явный локальный запрос: ключ из TgWsProxy/config.json."""
    secret = "deadbeef" * 4  # 32 hex, тестовый, не боевой
    _write_tgws_config(Path(os.environ["OMAVPN_ROOT"]), secret, port=1443)

    res = rpc(agent.socket_path, "telegram.secret")["result"]

    assert res["ok"] is True
    assert res["configured"] is True
    assert res["secret"] == secret
    assert res["tg_port"] == 1443
    assert res["tg_host"] == "127.0.0.1"
    assert res["tg_url"] == (
        "tg://proxy?server=127.0.0.1&port=1443&secret=dd" + secret
    )


def test_telegram_config_keeps_secret_masked(tmp_path):
    """telegram.config по-прежнему не отдаёт открытый ключ — только маску."""
    secret = "cafebabe" * 4
    _write_tgws_config(tmp_path, secret)

    res = Api(root=tmp_path).call("telegram.config")

    assert res["ok"] is True
    assert res["secret_configured"] is True
    assert "secret" not in res
    assert secret not in json.dumps(res)
    assert secret[:2] in res["tg_url"]  # узнаваемая голова ключа, не весь ключ


# --- wizard.dpi_plan / wizard.dpi_install -----------------------------------

def _dpi_unit(load="not-found", active="inactive", enabled="unknown", fragment=""):
    return {"load": load, "active": active, "enabled": enabled, "fragment": fragment,
            "owner": "unknown", "version": ""}


def _dpi_inventory(monkeypatch, old=None, new=None):
    units = {actions.ZAPRET_UNIT: old or _dpi_unit(),
             actions.ZAPRET2_UNIT: new or _dpi_unit()}
    monkeypatch.setattr(actions, "zapret_inventory", lambda: units)
    return units


def _only_lexists(monkeypatch, *allowed):
    """lexists только для перечисленных путей: остальное — не существует."""
    paths_allowed = {str(path) for path in allowed}
    monkeypatch.setattr("omavpn_core.api.os.path.lexists",
                        lambda path: str(path) in paths_allowed)


def _dpi_phase(root: Path, phase: str) -> None:
    state_file = zapret2.state_path(str(root))
    state_file.parent.mkdir(parents=True, exist_ok=True)
    state_file.write_text(f"phase={phase}\n", encoding="utf-8")


def test_dpi_local_legacy_is_migratable(monkeypatch):
    _dpi_inventory(monkeypatch, old=_dpi_unit("loaded", "inactive", "disabled"))
    _only_lexists(monkeypatch)

    plan = Api().call("wizard.dpi_plan")

    assert plan["state"] == "migratable"
    assert plan["status"] == "migration"
    assert plan["next_action"] == "migrate"


def test_dpi_local_empty_system_is_installable(monkeypatch):
    _dpi_inventory(monkeypatch)
    _only_lexists(monkeypatch)

    plan = Api()._wizard_dpi_local()

    assert (plan["state"], plan["status"], plan["next_action"]) == (
        "installable", "manual", "install")


def test_dpi_local_foreign_zapret2_is_untouched(monkeypatch, sandbox):
    _dpi_inventory(monkeypatch)
    # Путь — из резолвера: в песочнице это <root>/opt/zapret2, не настоящий /opt.
    _only_lexists(monkeypatch, zapret2.dir(sandbox))

    plan = Api()._wizard_dpi_local()

    assert plan["state"] == "foreign"
    assert "Чужую установку" in plan["detail"]


def test_dpi_local_pending_install_waits(monkeypatch, sandbox):
    _dpi_inventory(monkeypatch)
    _only_lexists(monkeypatch)
    _dpi_phase(sandbox, "pending")

    plan = Api()._wizard_dpi_local()

    assert (plan["state"], plan["next_action"]) == ("pending", "wait")


@pytest.mark.parametrize("phase", ["adopted", "migrated"])
def test_dpi_local_managed_zapret2_wins_over_legacy(monkeypatch, sandbox, phase):
    """Остатки zapret1 после миграции не возвращают план в migration."""
    _dpi_inventory(
        monkeypatch,
        old=_dpi_unit("loaded", "inactive", "disabled"),
        new=_dpi_unit("loaded", "active", "enabled"),
    )
    marker = zapret2.marker_path(str(sandbox))
    marker.parent.mkdir(parents=True, exist_ok=True)
    marker.write_text("", encoding="utf-8")
    _only_lexists(monkeypatch, marker, zapret2.legacy_dir(sandbox))
    _dpi_phase(sandbox, phase)

    plan = Api()._wizard_dpi_local()

    assert plan["status"] == "existing"
    assert plan["state"] == phase
    assert plan["next_action"] == "none"


@pytest.mark.parametrize("confirm", [None, False, "true", 1])
def test_dpi_install_requires_boolean_consent(monkeypatch, confirm):
    _dpi_inventory(monkeypatch)
    _only_lexists(monkeypatch)
    monkeypatch.setattr("omavpn_core.api.subprocess.run",
                        lambda *a, **k: pytest.fail("установщик не должен вызываться"))

    with pytest.raises(RpcError) as caught:
        Api().call("wizard.dpi_install", {"confirm": confirm})

    assert caught.value.code == -32602


@pytest.mark.parametrize(("legacy", "state"), [(False, "installable"),
                                               (True, "migratable")])
@pytest.mark.parametrize(("code", "ok"), [(0, True), (3, True), (4, True), (5, False)])
def test_dpi_install_runs_quiet_installer(monkeypatch, legacy, state, code, ok):
    _dpi_inventory(
        monkeypatch,
        old=_dpi_unit("loaded", "inactive", "disabled") if legacy else None,
    )
    _only_lexists(monkeypatch)
    calls = []

    def run(argv, **kwargs):
        calls.append((argv, kwargs))
        stdout = ("zapret2: провал миграции, откат выполнен; "
                  "бэкап: /var/backups/omavpn/zapret2-test\n" if code == 5 else "")
        return types.SimpleNamespace(returncode=code, stdout=stdout, stderr="")

    monkeypatch.setattr("omavpn_core.api.subprocess.run", run)

    res = Api().call("wizard.dpi_install", {"confirm": True})

    assert len(calls) == 1
    argv, kwargs = calls[0]
    assert argv[-1] == "--quiet" and Path(argv[0]).name == "omavpn-zapret2-install"
    assert kwargs["timeout"] == 900
    assert kwargs.get("shell") is None
    assert res["ok"] is ok and res["code"] == code
    assert res["plan"]["state"] == state
    if code == 5:
        assert "бэкап" in res["note"]
    else:
        assert "код" not in res["note"]


@pytest.mark.parametrize("state", ["foreign", "adopted", "migrated", "blocked"])
def test_dpi_install_leaves_existing_installations_alone(monkeypatch, sandbox, state):
    if state == "foreign":
        _dpi_inventory(monkeypatch)
        _only_lexists(monkeypatch, zapret2.dir(sandbox))
    elif state == "blocked":
        _dpi_inventory(monkeypatch)
        _only_lexists(monkeypatch)
        _dpi_phase(sandbox, "failed")
    else:
        _dpi_inventory(monkeypatch, new=_dpi_unit("loaded", "active", "enabled"))
        marker = zapret2.marker_path(str(sandbox))
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text("", encoding="utf-8")
        _only_lexists(monkeypatch, marker)
        _dpi_phase(sandbox, state)
    monkeypatch.setattr("omavpn_core.api.subprocess.run",
                        lambda *a, **k: pytest.fail("установщик не должен вызываться"))

    res = Api().call("wizard.dpi_install", {"confirm": True})

    assert res["ok"] is False and res["code"] is None
    assert res["note"] == res["plan"]["detail"]


def test_dpi_installer_prefers_bundle(monkeypatch):
    monkeypatch.delenv("OMAVPN_ZAPRET2_INSTALL", raising=False)

    expected = Path(__file__).resolve().parents[1] / "bin" / "omavpn-zapret2-install"

    assert Api._zapret2_installer() == expected


def test_dpi_installer_falls_back_to_local_bin(monkeypatch, tmp_path):
    monkeypatch.delenv("OMAVPN_ZAPRET2_INSTALL", raising=False)
    monkeypatch.setenv("HOME", str(tmp_path))
    fake_module = tmp_path / "lib" / "omavpn_core" / "api.py"
    fake_module.parent.mkdir(parents=True)
    fake_module.write_text("", encoding="utf-8")
    monkeypatch.setattr("omavpn_core.api.__file__", str(fake_module))
    expected = tmp_path / ".local" / "bin" / "omavpn-zapret2-install"
    expected.parent.mkdir(parents=True)
    expected.write_text("", encoding="utf-8")

    assert Api._zapret2_installer() == expected


def test_dpi_installer_env_override(monkeypatch, tmp_path):
    override = tmp_path / "custom-zapret2-install"
    override.write_text("", encoding="utf-8")
    monkeypatch.setenv("OMAVPN_ZAPRET2_INSTALL", str(override))

    assert Api._zapret2_installer() == override


def test_profile_delete_live_tunnel_marks_pending(sandbox, monkeypatch):
    monkeypatch.setattr(
        profiles,
        "delete",
        lambda settings, profile_id, root=None: {
            "ok": True,
            "id": profile_id,
            "deleted": True,
            "routes_removed": ["example.com"],
            "changed": True,
        },
    )
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox).call("profile.delete", {"id": "office"})

    assert result["ok"] is True
    assert result["pending_apply"] is True
    assert result["requires_restart"] is True
    assert "при следующем перезапуске" in result["note"]


def test_transfer_import_that_prunes_routes_marks_pending(sandbox, monkeypatch):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": True,
    }
    config.save_settings({"profiles": [profile]})
    overrides = paths.route_overrides_path()
    overrides.parent.mkdir(parents=True, exist_ok=True)
    overrides.write_text(
        json.dumps(
            {"example.com": {"path": "direct", "reason": "profile:office", "ts": 1}}
        ),
        encoding="utf-8",
    )
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"profiles": []},
            }
        },
    )

    assert result["ok"] is True
    assert result["routes_removed"] == ["example.com"]
    assert result["pending_apply"] is True
    assert not json.loads(overrides.read_text(encoding="utf-8"))


def test_transfer_import_locks_ctrl_before_settings(sandbox, monkeypatch):
    """Порядок как у `omavpn on`: ctrl.lock → settings.json.lock.

    Обратный порядок давал взаимную блокировку импорта и запуска VPN.
    """
    events: list[tuple[str, str]] = []

    @contextlib.contextmanager
    def fake_file_lock(path):
        events.append(("ctrl", Path(path).name))
        yield

    @contextlib.contextmanager
    def fake_settings_lock(root=None):
        events.append(("settings", ""))
        yield

    monkeypatch.setattr(api_mod.store, "file_lock", fake_file_lock)
    monkeypatch.setattr(api_mod.config, "settings_lock", fake_settings_lock)

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"mtu": 1500},
            }
        },
    )

    assert result["ok"] is True
    assert events == [("ctrl", "ctrl"), ("settings", "")]


def test_transfer_import_routing_mode_live_tunnel_marks_pending(sandbox, monkeypatch):
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"routing_mode": "all"},
            }
        },
    )

    assert result["ok"] is True and result["changed"] is True
    assert result["pending_apply"] is True
    assert result["requires_restart"] is True


def test_transfer_import_theme_does_not_require_restart(sandbox, monkeypatch):
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"theme": "dark"},
            }
        },
    )

    assert result["ok"] is True and result["changed"] is True
    assert "pending_apply" not in result


def test_transfer_import_theme_in_full_export_does_not_require_restart(
    sandbox, monkeypatch
):
    """Полный экспорт содержит routing_mode, но менять его никто не просил."""
    config.save_settings({"routing_mode": "all", "theme": "dark"})
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})
    api = Api(root=sandbox)
    exported = api.call("transfer.export", {})
    exported["settings"]["theme"] = "light"

    result = api.call("transfer.import", {"payload": exported})

    assert result["ok"] is True
    assert result["changed"] is True
    assert result["changed_keys"] == ["theme"]
    assert "routing_mode" in result["applied"]  # принят, но не изменён
    assert "pending_apply" not in result
    assert "requires_restart" not in result


def test_transfer_export_refuses_unreadable_settings(sandbox):
    path = paths.settings_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    raw = json.dumps({"mtu": 1400, "theme": "dark"}).encode("utf-16")
    path.write_bytes(raw)

    result = Api(root=sandbox).call("transfer.export", {})

    assert result["ok"] is False
    assert result["error"] == "settings_unreadable"
    assert result["detail"]
    assert "экспорт остановлен" in result["hint"]
    assert path.read_bytes() == raw


def test_transfer_import_routing_mode_change_still_requires_restart(
    sandbox, monkeypatch
):
    """Настоящая смена живого ключа по-прежнему даёт pending_apply."""
    config.save_settings({"routing_mode": "normal"})
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"routing_mode": "all"},
            }
        },
    )

    assert result["changed_keys"] == ["routing_mode"]
    assert result["pending_apply"] is True


def test_transfer_import_refuses_unreadable_settings(sandbox):
    path = paths.settings_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": False,
    }
    raw = json.dumps(
        {"profiles": [profile], "autoheal": False, "quiet": True},
        ensure_ascii=False,
    ).encode("utf-16")
    path.write_bytes(raw)

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"quiet": False},
            }
        },
    )

    assert result["ok"] is False
    assert result["error"] == "settings_unreadable"
    assert result["changed"] is False
    assert "не прочитан" in result["hint"]
    assert path.read_bytes() == raw
    assert not paths.subscription_path().exists()
    assert not paths.route_overrides_path().exists()


def test_transfer_import_works_when_settings_missing(sandbox):
    assert not paths.settings_path().exists()

    result = Api(root=sandbox).call(
        "transfer.import",
        {
            "payload": {
                "version": 1,
                "app": "omavpn",
                "settings": {"quiet": False},
            }
        },
    )

    assert result["ok"] is True
    assert result["changed"] is True
    assert result["applied"] == ["quiet"]
    assert config.load_settings().data["quiet"] is False


def test_exact_export_import_reports_no_change(sandbox, monkeypatch):
    config.save_settings({"routing_mode": "all", "autoheal": False, "quiet": True})
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})
    api = Api(root=sandbox)

    exported = api.call("transfer.export", {})
    result = api.call("transfer.import", {"payload": exported})

    assert result["ok"] is True
    assert result["changed"] is False
    assert result["changed_keys"] == []
    assert "pending_apply" not in result
    assert "requires_restart" not in result


def test_import_restores_missing_routes_even_when_settings_match(sandbox, monkeypatch):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": True,
        "process_only": False,
    }
    config.save_settings({"profiles": [profile]})
    monkeypatch.setattr(state_mod, "load_state", lambda root: {"vpn": {"state": "on"}})
    api = Api(root=sandbox)

    exported = api.call("transfer.export", {})
    first = api.call("transfer.import", {"payload": exported})

    assert first["ok"] is True
    assert first["changed"] is True
    assert first["changed_keys"] == []
    assert first["routes_applied"] == ["example.com"]
    assert first["pending_apply"] is True

    again = api.call("transfer.import", {"payload": exported})

    assert again["ok"] is True
    assert again["changed"] is False
    assert again["routes_applied"] == []
    assert "pending_apply" not in again


# --- свежая секция updates без ожидания тика supervisor ----------------------


def _seed_updates_cache(root: Path, sha256: str = "0" * 64) -> dict:
    """Кэш проверки с устаревшим xray, как его оставил прежний check()."""
    state_dir = paths.ensure_dir(paths.state_dir(root))
    payload = {
        "checked": 1_796_500_000.0,
        "outdated": ["xray-core"],
        "components": {
            "xray-core": {
                "installed": "26.3.27", "latest": "v26.11.9",
                "outdated": True, "update": True,
                "url": "https://example.invalid/xray.zip", "sha256": sha256,
            },
        },
        "program": {"installed": "4.0.11", "latest": "v4.0.11", "outdated": False},
        "error": "",
    }
    (state_dir / "updates.json").write_text(
        json.dumps(payload, ensure_ascii=False), encoding="utf-8"
    )
    return state_dir


def test_update_component_publishes_updates_immediately(sandbox):
    """После установки снапшот и события уже без xray-core в outdated."""
    payload = b"artifact"
    digest = __import__("hashlib").sha256(payload).hexdigest()
    state_dir = _seed_updates_cache(sandbox, digest)

    def downloader(url, dest):
        Path(dest).parent.mkdir(parents=True, exist_ok=True)
        Path(dest).write_bytes(payload)
        return dest

    def installer(name, artifact, root):
        # Так же, как настоящий: фиксирует фактическую версию в снимке.
        (state_dir / "versions.json").write_text(
            json.dumps({"xray-core": "26.11.9"}), encoding="utf-8"
        )
        return {"ok": True}

    bus = EventBus()
    events: list[dict] = []
    bus.subscribe(callback=events.append)
    supervisor = Supervisor(
        root=sandbox, bus=bus, status_enabled=False, health_enabled=False,
        traffic_enabled=False, liveness_enabled=False,
        collector=lambda *args, **kwargs: {},
    )
    api = Api(root=sandbox, bus=bus, supervisor=supervisor,
              installer=installer, downloader=downloader,
              verify=lambda *args: {"ok": True})

    result = api.call("updates.update_component", {"name": "xray-core"})

    assert result["ok"] is True, result
    assert result["updated"] == ["xray-core"], result
    snapshot = state_mod.load_state(sandbox)
    assert snapshot["updates"]["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in snapshot["updates"]["outdated"]
    assert (state_dir / "state.json").is_file(), "снапшот должен быть записан"
    published = [event for event in events if event.get("type") == "state"]
    assert published, "событие state не отправлено"
    assert published[-1]["state"]["updates"]["components"]["xray-core"]["outdated"] is False
    # И открытие панели отдаёт ту же свежую секцию.
    assert api.snapshot()["updates"]["components"]["xray-core"]["outdated"] is False


def test_snapshot_overlays_fresh_updates_without_supervisor_tick(sandbox):
    """status.snapshot видит versions.json сразу, даже если тик ещё не был."""
    _seed_updates_cache(sandbox)
    (paths.state_dir(sandbox) / "versions.json").write_text(
        json.dumps({"xray-core": "26.11.9"}), encoding="utf-8"
    )
    # Снапшот с прежней (устаревшей) секцией, как после прошлого сбора.
    stale = state_mod.initial_state()
    stale["updates"] = {
        "checked": 1_796_500_000.0,
        "outdated": ["xray-core"],
        "components": {"xray-core": {"installed": "26.3.27", "latest": "v26.11.9",
                                     "outdated": True, "update": True}},
    }
    state_mod.save_state(stale, sandbox)

    api = Api(root=sandbox)
    updates = api.snapshot()["updates"]

    assert updates["components"]["xray-core"]["installed"] == "26.11.9"
    assert updates["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in updates["outdated"]
