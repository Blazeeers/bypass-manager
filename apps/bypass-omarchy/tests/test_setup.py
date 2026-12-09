"""План установки для ИИ-агента: read-only, без секретов, согласован с контрактом.

Проверяем то, ради чего план написан:

* на пустом HOME все шаги ``missing``, команды и флаги подтверждения на месте;
* на настроенной машине все шаги ``done`` и ``ready``;
* URL подписки и секреты в JSON не попадают (файл подписки только проверяется);
* план ничего не пишет и не запускает подпроцессов;
* ``docs/support/contract.json`` и ``setup.STEP_SPECS`` не разъезжаются;
* отчёт поддержки содержит секцию ``setup``.
"""

from __future__ import annotations

import json
import socket
import subprocess
import sys
import time
from pathlib import Path

from omavpn_core import paths, presets, setup, support
from omavpn_core.state import initial_state

REPO_ROOT = Path(__file__).resolve().parents[1]
CONTRACT_PATH = REPO_ROOT / "docs" / "support" / "contract.json"
SECRET_URL = "https://sub.example/SECRET-TOKEN-42"
SECRET_TAIL = "SECRET-TOKEN-42"


def write_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        data if isinstance(data, str) else json.dumps(data, ensure_ascii=False),
        encoding="utf-8",
    )


def make_meta(root: Path, monkeypatch) -> None:
    """Факты окружения, которые не создать файлами: PATH и user-systemd."""
    monkeypatch.setattr("shutil.which", lambda name: f"/usr/bin/{name}")
    runtime = root / "run"
    (runtime / "systemd").mkdir(parents=True, exist_ok=True)
    monkeypatch.setenv("XDG_RUNTIME_DIR", str(runtime))


def make_installed(root: Path) -> None:
    """Положить то, что ставит install.sh: lib, бинари, плагин, сокет."""
    write_json(root / ".local" / "lib" / "omavpn_core" / "__init__.py", "__version__ = '4.0.0'\n")
    for name in ("omavpnctl", "omavpn-agent"):
        path = root / ".local" / "bin" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("#!/bin/sh\n", encoding="utf-8")
    (root / ".config" / "omarchy" / "plugins" / setup.PLUGIN_ID).mkdir(parents=True)
    sock_path = paths.runtime_dir(root) / "agent.sock"
    sock_path.parent.mkdir(parents=True, exist_ok=True)
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        sock.bind(str(sock_path))
    finally:
        sock.close()


def make_configured(root: Path) -> None:
    """Настроенная машина: подписка, сценарий, кэш, state с vpn on и Discord ok."""
    make_installed(root)
    sub = paths.subscription_path(root)
    sub.parent.mkdir(parents=True, exist_ok=True)
    sub.write_text(SECRET_URL + "\n", encoding="utf-8")
    sub.chmod(0o600)
    cache = paths.cache_dir(root) / "sub.json"
    cache.parent.mkdir(parents=True, exist_ok=True)
    cache.write_text('{"updated": 1, "configs": []}\n', encoding="utf-8")
    write_json(
        paths.settings_path(root),
        {"scenario_snapshot": dict(presets.get("just")["values"])},
    )
    state = initial_state()
    now = time.time()
    state["updated"] = now
    state["vpn"] = {**state["vpn"], "installed": True, "state": "on", "caps_ok": True}
    state["health"] = {
        "checked": now,
        "stale": False,
        "level": "ok",
        "verdict": "ok",
        "items": [{"id": "discord", "name": "Discord", "state": "ok", "detail": ""}],
    }
    write_json(paths.state_path(root), state)


def load_contract() -> dict:
    return json.loads(CONTRACT_PATH.read_text(encoding="utf-8"))


def test_empty_home_plan_is_all_missing(sandbox: Path) -> None:
    data = setup.plan()

    assert [step["id"] for step in data["steps"]] == list(setup.SETUP_STEPS)
    assert all(step["status"] == "missing" for step in data["steps"])
    assert data["next"] == "preflight"
    assert data["ready"] is False
    assert data["done"] == 0 and data["total"] == len(setup.SETUP_STEPS)
    assert data["read_only"] is True and data["network"] is False
    for step in data["steps"]:
        assert str(step["command"]).strip(), step["id"]
        assert isinstance(step["needs_confirmation"], bool), step["id"]
        assert step["level"] in setup.LEVELS, step["id"]
        assert step["prerequisites"] == list(setup.STEP_SPECS[step["id"]]["prerequisites"])
        if step["level"] != "read_only":
            assert step["needs_confirmation"] is True, step["id"]
            assert str(step["ask"]).strip(), step["id"]
        assert step["status"] in ("done", "missing")
    assert data["facts"]["subscription"] is False
    assert data["facts"]["vpn_state"] == "unknown"


def test_configured_home_plan_is_ready(sandbox: Path, monkeypatch) -> None:
    make_meta(sandbox, monkeypatch)
    make_configured(sandbox)

    data = setup.plan()

    statuses = {step["id"]: step["status"] for step in data["steps"]}
    assert all(value == "done" for value in statuses.values()), statuses
    assert data["next"] is None
    assert data["ready"] is True
    assert data["done"] == data["total"] == len(setup.SETUP_STEPS)
    assert data["facts"]["scenario"] == "just"
    assert data["facts"]["vpn_state"] == "on"
    assert data["state"]["status"] == "fresh"
    assert data["state"]["health"] == "ok"


def test_plan_contains_no_secrets(sandbox: Path, monkeypatch) -> None:
    make_meta(sandbox, monkeypatch)
    make_configured(sandbox)
    state = json.loads(paths.state_path(sandbox).read_text(encoding="utf-8"))
    state["vpn"]["last_error"] = (
        "vless://11111111-2222-3333-4444-555555555555@host.example:443?publicKey=PBK"
    )
    write_json(paths.state_path(sandbox), state)

    for payload in (setup.plan(), setup.summary(), support.build_report(collect=False)):
        text = json.dumps(payload, ensure_ascii=False)
        for canary in (SECRET_TAIL, "vless://", "publicKey", "PBK", "@host.example"):
            assert canary not in text, (canary, payload.get("kind"))
        assert "sub.example" not in text


def test_plan_is_read_only_and_runs_nothing(sandbox: Path, monkeypatch) -> None:
    make_meta(sandbox, monkeypatch)
    make_configured(sandbox)
    snapshot = {
        path: path.read_bytes() for path in sandbox.rglob("*") if path.is_file()
    }
    paths_before = sorted(str(path) for path in sandbox.rglob("*"))

    def boom(*_args, **_kwargs):
        raise AssertionError("setup.plan не должен запускать подпроцессы")

    monkeypatch.setattr(subprocess, "run", boom)
    monkeypatch.setattr(subprocess, "Popen", boom)

    data = setup.plan()

    assert data["ready"] is True
    after = {path: path.read_bytes() for path in sandbox.rglob("*") if path.is_file()}
    assert after == snapshot
    assert sorted(str(path) for path in sandbox.rglob("*")) == paths_before
    assert not list(sandbox.rglob("*.bak-*"))


def test_summary_is_short(sandbox: Path, monkeypatch) -> None:
    make_meta(sandbox, monkeypatch)
    data = setup.summary()

    assert data["plan_command"] == "omavpnctl setup-plan"
    assert [row["id"] for row in data["steps"]] == list(setup.SETUP_STEPS)
    for row in data["steps"]:
        assert set(row) == {"id", "title", "status", "note"}
        assert "command" not in row


def test_contract_matches_plan_steps(sandbox: Path) -> None:
    contract = load_contract()["setup"]
    assert contract["read_only"] is True
    assert contract["network"] is False
    assert contract["agent_required"] is False
    assert contract["statuses"] == ["done", "missing"]

    contract_steps = contract["steps"]
    assert [step["id"] for step in contract_steps] == list(setup.SETUP_STEPS)

    plan_steps = {step["id"]: step for step in setup.plan()["steps"]}
    for row in contract_steps:
        step = plan_steps[row["id"]]
        for key in (
            "title",
            "prerequisites",
            "command",
            "needs_confirmation",
            "level",
            "reason",
            "ask",
            "impact",
            "reversible",
            "verification",
            "on_failure",
            "human_if",
        ):
            assert row[key] == step[key], (row["id"], key)
        if "command_alt" in row:
            assert row["command_alt"] == step["command_alt"], row["id"]


def test_contract_lists_setup_plan_and_report_section() -> None:
    contract = load_contract()
    assert "setup-plan" in contract["rpc"]["local_cli"]
    assert "setup" in contract["report"]["top_level"]
    assert contract["report"]["setup"]["fields"] == [
        "schema",
        "doc",
        "plan_command",
        "ready",
        "next",
        "done",
        "total",
        "steps",
    ]
    assert contract["report"]["setup"]["step_fields"] == ["id", "title", "status", "note"]


def test_report_includes_setup_block(sandbox: Path, monkeypatch) -> None:
    make_meta(sandbox, monkeypatch)
    make_configured(sandbox)

    report = support.build_report(collect=False)

    assert "setup" in report
    assert set(report["setup"]) == {
        "schema",
        "doc",
        "plan_command",
        "ready",
        "next",
        "done",
        "total",
        "steps",
    }
    assert report["setup"]["ready"] is True
    assert [row["id"] for row in report["setup"]["steps"]] == list(setup.SETUP_STEPS)
    assert report["setup"]["plan_command"] == "omavpnctl setup-plan"


def test_cli_setup_plan_prints_valid_json(sandbox: Path) -> None:
    proc = subprocess.run(
        [sys.executable, str(REPO_ROOT / "bin" / "omavpnctl"), "setup-plan"],
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )

    assert proc.returncode == 0, proc.stderr
    data = json.loads(proc.stdout)
    assert data["kind"] == "omavpn-setup-plan"
    assert data["next"] == "preflight"
