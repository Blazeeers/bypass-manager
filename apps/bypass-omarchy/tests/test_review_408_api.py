"""Ревью 4.0.8: устойчивость API к неполному плану, провалу VPN, мусору и OSError.

Каждый тест работает в песочнице ``conftest.sandbox``: настоящие
``~/.config/omavpn`` и рабочий VPN не затрагиваются.
"""

from __future__ import annotations

import json
import socket

import pytest

from omavpn_core import config, paths
from omavpn_core import state as state_mod
from omavpn_core import vpn as vpn_mod
from omavpn_core.api import Api, JsonRpcServer, RpcError


def test_dpi_prepare_without_release_is_error_not_crash(monkeypatch):
    """План ``manual`` без ``release``: отказ с текстом, а не KeyError/TypeError."""
    monkeypatch.setattr(
        Api,
        "_wizard_dpi_plan",
        lambda self: {"status": "manual", "state": "pending", "detail": "ждём"},
    )
    result = Api().call(
        "wizard.dpi_prepare",
        {"confirm": True, "tag": "v1.0.8", "sha256": "0" * 64},
    )
    assert result["ok"] is False
    assert result["detail"] == "ждём"


def test_vpn_setup_failure_keeps_autoconnect_and_wizard(sandbox, monkeypatch):
    """Провал ``vpn.on`` не включает автозапуск и не закрывает мастер."""
    config.save_settings({"autoconnect": False}, sandbox)
    monkeypatch.setattr(vpn_mod, "on", lambda **kwargs: {"ok": False, "error": "x"})

    result = Api(root=sandbox).call("wizard.vpn_setup", {"preset": "just"})

    assert result["ok"] is False
    steps = {step["id"]: step for step in result["steps"]}
    assert steps["preset"]["ok"] is True
    assert steps["vpn"]["ok"] is False
    assert "autoconnect" not in steps
    assert config.load_settings(sandbox).data["autoconnect"] is False
    assert result["wizard"]["needed"] is True

    saved = state_mod.load_state(sandbox)
    assert saved["wizard"]["done_at"] == 0
    assert saved["wizard"]["needed"] is True


def test_status_get_survives_non_object_intent(sandbox):
    """``intent`` строкой в ``state.json`` не роняет ``status.get``."""
    path = paths.state_path(sandbox)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"schema": 2, "intent": "oops"}), encoding="utf-8")

    snapshot = Api(root=sandbox).call("status.get")

    assert isinstance(snapshot["intent"], dict)
    assert "desired" in snapshot["intent"]


def test_status_and_history_survive_non_list_activity(sandbox):
    """``activity`` числом не роняет ``status.get``/``history.get``; лечений 0."""
    path = paths.state_path(sandbox)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({"schema": 2, "activity": 5}), encoding="utf-8")

    api = Api(root=sandbox)
    snapshot = api.call("status.get")
    history = api.call("history.get")

    assert snapshot["history_summary"]["heals"] == 0
    assert history["ok"] is True
    assert history["summary"]["heals"] == 0


def test_json_rpc_null_id_gets_response(sandbox, tmp_path):
    """``"id": null`` — не уведомление: клиент обязан получить ответ."""
    server = JsonRpcServer(Api(root=sandbox), tmp_path / "rpc.sock")
    server.start()
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
            client.settimeout(3)
            client.connect(str(server.socket_path))
            client.sendall(b'{"jsonrpc":"2.0","id":null,"method":"jobs.list"}\n')
            raw = b""
            while not raw.endswith(b"\n"):
                chunk = client.recv(65536)
                if not chunk:
                    break
                raw += chunk
    finally:
        server.stop()

    assert raw.endswith(b"\n"), "ответ не получен"
    response = json.loads(raw.decode("utf-8"))
    assert response["id"] is None
    assert "result" in response


def test_theme_set_oserror_becomes_rpc_error(sandbox):
    """``.config`` — файл: RpcError с текстом, а не голый NotADirectoryError."""
    (sandbox / ".config").write_text("not a directory", encoding="utf-8")

    with pytest.raises(RpcError) as excinfo:
        Api(root=sandbox).call("theme.set", {"value": "dark"})

    assert excinfo.value.code == -32603
    assert "не удалось записать настройки" in excinfo.value.message


def test_vpn_setup_autoconnect_save_failure_keeps_wizard_open(sandbox, monkeypatch):
    """Сбой записи autoconnect — мастер не закрывается, ok=false."""
    config.save_settings({"autoconnect": False}, sandbox)
    monkeypatch.setattr(vpn_mod, "on", lambda **kwargs: {"ok": True})

    real_save = config.save_settings
    calls = {"n": 0}

    def flaky_save(settings, root=None):
        calls["n"] += 1
        if calls["n"] >= 2:  # первый вызов — preset.apply, второй — autoconnect
            raise OSError("disk full")
        return real_save(settings, root)

    monkeypatch.setattr(config, "save_settings", flaky_save)

    result = Api(root=sandbox).call("wizard.vpn_setup", {"preset": "just"})

    assert result["ok"] is False
    assert any(
        step["id"] == "autoconnect" and step["ok"] is False
        for step in result["steps"]
    )
    snapshot = state_mod.load_state(sandbox)
    assert not (snapshot.get("wizard") or {}).get("done")
