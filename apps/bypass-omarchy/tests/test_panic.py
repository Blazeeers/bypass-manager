"""Panic «Отключить всё» (Ф7a): честные шаги, без pkexec, чужой прокси не трогаем."""

from __future__ import annotations

from omavpn_core import config, panic


def _by_name(report):
    return {step["name"]: step["result"] for step in report["steps"]}


def test_steps_and_report(tmp_path):
    calls = []
    actions = {
        "vpn_stop": lambda: calls.append("vpn") or {"ok": True},
        "tgws_stop": lambda: calls.append("tgws"),
        "zapret_stop": lambda: {"ok": False, "needs_privileges": True,
                                "reason": "нужен root"},
    }
    report = panic.disable_all(actions, root=tmp_path, probe=lambda: True)
    results = _by_name(report)
    assert results["vpn"] == "done"
    assert results["tgws"] == "done"
    assert results["zapret"] == "skipped"  # без pkexec
    assert results["internet"] == "done"
    assert calls == ["vpn", "tgws"]


def test_autoconnect_disabled(tmp_path):
    config.save_settings({"autoconnect": True}, tmp_path)
    panic.disable_all({"vpn_stop": lambda: None}, root=tmp_path, probe=lambda: True)
    assert config.load_settings(tmp_path).data["autoconnect"] is False


def test_missing_handler_is_skipped(tmp_path):
    report = panic.disable_all({}, root=tmp_path, probe=lambda: None)
    results = _by_name(report)
    assert results["vpn"] == "skipped"
    assert results["zapret"] == "skipped"


def test_failed_step_marks_not_ok(tmp_path):
    report = panic.disable_all(
        {"vpn_stop": lambda: {"ok": False, "error": "boom"}},
        root=tmp_path, probe=lambda: True,
    )
    assert report["ok"] is False
    assert _by_name(report)["vpn"] == "failed"


# --- «Отключить всё» реально останавливает zapret2 ---------------------------

def test_default_zapret_stop_calls_actions(monkeypatch):
    """Заглушки больше нет: шаг зовёт actions.zapret("stop") (импорт ленивый)."""
    from omavpn_core import actions as actions_mod

    calls = []

    def fake_zapret(op):
        calls.append(op)
        return {"ok": True, "action": op, "unit": "zapret2.service"}

    monkeypatch.setattr(actions_mod, "zapret", fake_zapret)
    handlers = panic.default_actions()
    assert handlers["zapret_stop"]() == {"ok": True, "action": "stop",
                                         "unit": "zapret2.service"}
    assert calls == ["stop"]


def test_zapret_error_needs_privileges_is_skipped(tmp_path):
    """actions.zapret отдаёт отказ как error=needs_privileges без флага."""
    report = panic.disable_all(
        {"zapret_stop": lambda: {"ok": False, "error": "needs_privileges",
                                 "reason": "нужен root"}},
        root=tmp_path, probe=lambda: True,
    )
    zapret = next(step for step in report["steps"] if step["name"] == "zapret")
    assert zapret["result"] == "skipped"
    assert zapret["reason"] == "нужен root"
    assert report["ok"] is True


def test_zapret_stop_done(tmp_path):
    report = panic.disable_all(
        {"zapret_stop": lambda: {"ok": True, "action": "stop",
                                 "unit": "zapret2.service"}},
        root=tmp_path, probe=lambda: True,
    )
    assert _by_name(report)["zapret"] == "done"


def test_zapret_plain_failure_is_failed(tmp_path):
    report = panic.disable_all(
        {"zapret_stop": lambda: {"ok": False, "reason": "unit not found"}},
        root=tmp_path, probe=lambda: True,
    )
    assert _by_name(report)["zapret"] == "failed"
