"""Read-only отчёт поддержки и единственное разрешённое действие.

Проверяем три вещи, ради которых модуль написан:

* отчёт ничего не пишет и не запускает действий, даже если в state мусор;
* секреты (ссылки, UUID, publicKey, подписка) не попадают в JSON;
* suggestions — только предложения уровня ``needs_confirmation`` с impact,
  а ``forbidden`` туда не попадает; restart-agent — ровно одна команда.
"""

from __future__ import annotations

import json
import time
from pathlib import Path
from types import SimpleNamespace

from omavpn_core import paths, support
from omavpn_core.state import initial_state

REPO_ROOT = Path(__file__).resolve().parents[1]


class FakeProc(SimpleNamespace):
    """Минимальный заменитель ``subprocess.CompletedProcess``."""


class Recorder:
    """Подменённый runner: запоминает argv, ничего не запускает."""

    def __init__(self, returncode: int = 0, stdout: str | None = None, stderr: str = ""):
        self.returncode = returncode
        self.stderr = stderr
        self.calls: list[list[str]] = []
        self._stdout = stdout

    def __call__(self, argv: list[str], timeout: float):
        self.calls.append(list(argv))
        if callable(self._stdout):
            stdout = self._stdout(argv)
        else:
            stdout = self._stdout
        if stdout is None:
            stdout = (
                "LoadState=loaded\nActiveState=active\nSubState=running\n"
                "UnitFileState=enabled\nMainPID=42\n"
            )
        return FakeProc(returncode=self.returncode, stdout=stdout, stderr=self.stderr)


def write_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        data if isinstance(data, str) else json.dumps(data, ensure_ascii=False),
        encoding="utf-8",
    )


def write_state(root: Path, **changes) -> dict:
    state = initial_state()
    state["updated"] = changes.pop("updated", time.time())
    for key, value in changes.items():
        if isinstance(value, dict) and isinstance(state.get(key), dict):
            state[key] = {**state[key], **value}
        else:
            state[key] = value
    write_json(paths.state_path(root), state)
    return state


def contract() -> dict:
    return json.loads((REPO_ROOT / "docs" / "support" / "contract.json").read_text(encoding="utf-8"))


def forbidden_actions() -> set[str]:
    rows = contract()["actions"]["classification"]
    return {action for action, row in rows.items() if row["level"] == "forbidden"}


def flatten(calls: list[list[str]]) -> str:
    return "\n".join(" ".join(call) for call in calls)


def test_report_is_read_only_and_writes_nothing(sandbox: Path) -> None:
    write_state(
        sandbox,
        vpn={"installed": True, "state": "on", "caps_ok": True},
        health={"checked": time.time(), "stale": False, "level": "ok", "verdict": "ok"},
        refilter={"enabled": True, "loaded": True},
    )
    before = {path: path.read_bytes() for path in sandbox.rglob("*") if path.is_file()}
    runner = Recorder()

    report = support.build_report(runner=runner)

    after = {path: path.read_bytes() for path in sandbox.rglob("*") if path.is_file()}
    assert before == after
    assert report["meta"]["read_only"] is True
    assert runner.calls, "службы должны читаться через systemctl --user show"
    for call in runner.calls:
        assert call[:3] == ["systemctl", "--user", "show"]
    assert not list(sandbox.rglob("*.bak-*"))


def test_report_never_turns_state_into_a_command(sandbox: Path) -> None:
    write_state(
        sandbox,
        vpn={
            "installed": True,
            "state": "on",
            "caps_ok": True,
            "last_error": "; rm -rf ~/Documents #",
        },
        activity=[{"ts": time.time(), "kind": "error", "text": "$(rm -rf /)"}],
    )
    runner = Recorder()

    support.build_report(runner=runner)

    joined = flatten(runner.calls)
    assert "rm -rf" not in joined
    assert "$(" not in joined
    assert all(call[0] == "systemctl" and call[2] == "show" for call in runner.calls)


def test_report_scrubs_secrets(sandbox: Path) -> None:
    uuid = "11111111-2222-3333-4444-555555555555"
    state = write_state(
        sandbox,
        vpn={
            "installed": True,
            "state": "on",
            "caps_ok": True,
            "last_error": (
                f"не подключился: vless://{uuid}@host.example:443"
                "?publicKey=SECRETPBK&sid=abcd#node"
            ),
        },
        activity=[
            {
                "ts": time.time(),
                "kind": "error",
                "text": f"uuid={uuid} publicKey=SECRETPBK",
            }
        ],
        extra={"nested": {"publicKey": "SECRETPBK"}},
        subscription="https://sub.example/secret-token",
    )
    assert state["subscription"].startswith("https://")

    report = support.build_report(collect=False)
    text = json.dumps(report, ensure_ascii=False)

    for canary in (uuid, "SECRETPBK", "publicKey", "vless://", "secret-token"):
        assert canary not in text, canary
    # Ключ/поле "subscription" в отчёте не появляется. Слово как id шага
    # установки (setup.steps) — не секрет и проверяется отдельно тестами setup.
    assert '"subscription":' not in text


def test_report_masks_subscription_url_in_free_text(sandbox: Path) -> None:
    """Строка ``subscription=…`` в свободном тексте не протекает в отчёт."""
    uuid = "11111111-2222-3333-4444-555555555555"
    sub_url = "https://sub.example.com/api/v1/subscribe?token=abc123def456"
    write_state(
        sandbox,
        vpn={
            "installed": True,
            "state": "on",
            "caps_ok": True,
            "last_error": (
                f"subscription={sub_url} | "
                f"vless://{uuid}@host.example:443?publicKey=SECRETPBK&shortId=ab12#node"
            ),
        },
        activity=[
            {
                "ts": time.time(),
                "kind": "error",
                "note": f"note: subscription={sub_url}",
                "text": "ошибка: timeout",
            }
        ],
    )
    log_path = paths.state_dir(sandbox) / "agent.log"
    log_path.parent.mkdir(parents=True, exist_ok=True)
    log_path.write_text(
        f"fetch subscription={sub_url}\n"
        f"connect vless://{uuid}@host.example:443 publicKey=SECRETPBK\n"
        "VPN выключен\n",
        encoding="utf-8",
    )

    report = support.build_report(runner=Recorder())
    text = json.dumps(report, ensure_ascii=False)

    assert report["log_tail"]["present"] is True

    for canary in (
        "sub.example.com",
        "abc123def456",
        uuid,
        "host.example",
        "SECRETPBK",
        "publicKey",
        "shortId",
        "vless://",
    ):
        assert canary not in text, canary
    # Маска на месте, а обычный текст не съеден.
    assert "subscription=[скрыто]" in text or "subscription=…" in text
    assert "ошибка: timeout" in text
    assert "VPN выключен" in text


def test_broken_json_does_not_crash(sandbox: Path) -> None:
    write_json(paths.state_path(sandbox), "{не json")
    write_json(paths.settings_path(sandbox), "[]")
    write_json(paths.history_path(sandbox), "{битый")
    write_json(support.updater.cache_path(sandbox), "not-json")

    report = support.build_report(collect=False)

    assert report["state"]["status"] == "corrupt"
    assert report["settings"]["ok"] is False
    assert report["updates"]["error"]
    json.dumps(report, ensure_ascii=False)


def test_suggestions_require_confirmation_and_have_impact(sandbox: Path) -> None:
    now = time.time()
    write_state(
        sandbox,
        ok=False,
        vpn={"installed": True, "state": "on", "caps_ok": True},
        health={
            "checked": now - 5,
            "stale": False,
            "level": "down",
            "verdict": "bad",
            "items": [{"id": "youtube", "state": "bad"}],
        },
        route_audit={
            "at": now - 60,
            "count": 1,
            "fixed": 0,
            "probes": [
                {"domain": "example.com", "path": "direct", "after": False, "detail": "timeout"}
            ],
        },
        refilter={"enabled": True, "loaded": True},
    )
    write_json(
        support.updater.cache_path(sandbox),
        {"checked": now, "outdated": ["xray-core"], "components": {}},
    )

    report = support.build_report(collect=False)
    suggestions = report["suggestions"]
    actions = {item["action"] for item in suggestions}

    assert {"vpn.restart", "route.set", "panic.disable_all", "updates.update_all"} <= actions
    forbidden = forbidden_actions()
    for item in suggestions:
        assert item["needs_confirmation"] is True, item
        assert str(item["impact"]).strip(), item
        assert item["action"] not in forbidden, item
        assert item["command"], item
    assert "app.uninstall" not in actions
    assert "telegram.secret" not in actions


def test_healthy_state_has_no_suggestions(sandbox: Path) -> None:
    write_state(
        sandbox,
        ok=True,
        vpn={"installed": True, "state": "on", "caps_ok": True},
        health={"checked": time.time(), "stale": False, "level": "ok", "verdict": "ok"},
        zapret={"installed": True, "active": True, "failed": False},
        refilter={"enabled": True, "loaded": True},
    )

    assert support.build_report(collect=False)["suggestions"] == []


def test_stale_state_suggests_agent_restart_with_impact(sandbox: Path) -> None:
    write_state(
        sandbox,
        updated=time.time() - 3600,
        vpn={"installed": True, "state": "on", "caps_ok": True},
        health={"checked": time.time() - 3600, "stale": True, "level": "unknown"},
    )
    runner = Recorder()

    report = support.build_report(runner=runner)
    restart = [s for s in report["suggestions"] if s["action"] == "restart_agent"]

    assert report["state"]["status"] == "stale"
    assert len(restart) == 1
    assert restart[0]["command"] == "systemctl --user restart omavpn-agent.service"
    assert restart[0]["needs_confirmation"] is True
    assert restart[0]["impact"]


def test_report_exit_codes(sandbox: Path) -> None:
    write_state(
        sandbox,
        vpn={"installed": True, "state": "on", "caps_ok": True},
        health={"checked": time.time(), "stale": False, "level": "ok"},
        refilter={"enabled": True, "loaded": True},
    )
    assert support.report_exit_code(support.build_report(collect=False)) == 0

    write_state(sandbox, updated=time.time() - 3600)
    assert support.report_exit_code(support.build_report(collect=False)) == 2


def test_restart_agent_calls_exactly_one_command() -> None:
    runner = Recorder(returncode=0)

    result = support.restart_agent(runner=runner)

    assert runner.calls == [["systemctl", "--user", "restart", "omavpn-agent.service"]]
    assert result["ok"] is True
    assert result["returncode"] == 0
    assert "VPN" in result["message"]
    assert "не затрагиваются" in result["message"]


def test_restart_agent_failure_is_reported() -> None:
    runner = Recorder(returncode=1, stderr="Failed to restart omavpn-agent.service")

    result = support.restart_agent(runner=runner)

    assert result["ok"] is False
    assert result["returncode"] == 1
    assert "stderr" in result
