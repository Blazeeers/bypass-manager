"""VPN-обёртка (Ф2a): чтения, действия, подписка, job'ы — только на моках.

Ни один тест не запускает ``bin/omavpn``: ``run_omavpn`` везде подменяется
функцией-заглушкой, которая записывает аргументы и отдаёт заранее заданный
ответ. Реальный ``~/.config/omavpn`` и живой VPN тесты не трогают.
"""

from __future__ import annotations

import json
import stat
from pathlib import Path

from omavpn_core import jobs, paths, vpn
from omavpn_core.events import EventBus

REPO_ROOT = Path(__file__).resolve().parents[1]


class FakeRun:
    """Подмена ``run_omavpn``: копит аргументы, отдаёт очередь ответов."""

    def __init__(self, *payloads: str | tuple[int, str, str]) -> None:
        self.calls: list[list[str]] = []
        self.payloads = list(payloads)

    def __call__(self, args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        self.calls.append([str(item) for item in args])
        payload = self.payloads.pop(0) if self.payloads else '{"ok": true}'
        if isinstance(payload, tuple):
            return payload
        return 0, payload, ""


def test_default_path_is_repo_bin():
    assert vpn.default_omavpn_path() == str(REPO_ROOT / "bin" / "omavpn")
    assert Path(vpn.default_omavpn_path()).is_file()


def test_run_omavpn_missing_binary_does_not_raise(tmp_path):
    rc, stdout, stderr = vpn.run_omavpn(
        ["--json", "status"], path=tmp_path / "нет-такого-omavpn"
    )
    assert rc != 0
    assert stdout == ""
    assert stderr


def test_profiles_normalized(monkeypatch):
    fake = FakeRun(
        json.dumps(
            {
                "ok": True,
                "profiles": [
                    {"index": 0, "name": "Германия", "node_count": 4},
                    {"index": 1, "name": "Нидерланды", "node_count": 2},
                ],
            }
        )
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.profiles()
    assert result["ok"] is True
    assert result["profiles"] == [
        {"index": 0, "name": "Германия", "servers": 4},
        {"index": 1, "name": "Нидерланды", "servers": 2},
    ]
    assert fake.calls == [["--json", "profiles"]]


def test_profiles_broken_json_is_error_not_crash(monkeypatch):
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun((0, "не json", "boom")))
    result = vpn.profiles()
    assert result["ok"] is False
    assert result["profiles"] == []
    assert "JSON" in result["error"]


def test_profiles_unexpected_shape_is_tolerated(monkeypatch):
    payload = json.dumps({"ok": True, "profiles": ["мусор", {"name": 7}]})
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(payload))
    result = vpn.profiles()
    assert result["ok"] is True
    assert result["profiles"] == [{"index": 1, "name": "7"}]


def test_nodes_normalized(monkeypatch):
    payload = json.dumps(
        {
            "ok": True,
            "nodes": [
                {"index": 0, "tag": "de-1", "address": "1.2.3.4", "detail": "DE · 443"},
                {"index": 1, "tag": "de-2", "address": "5.6.7.8", "detail": ""},
            ],
        }
    )
    fake = FakeRun(payload)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.nodes(2)
    assert result["ok"] is True
    assert result["profile_index"] == 2
    assert result["nodes"] == [
        {"index": 0, "name": "de-1", "detail": "DE · 443"},
        {"index": 1, "name": "de-2"},
    ]
    assert fake.calls == [["--json", "nodes", "--profile-index", "2"]]


def test_probe_normalized_with_best_and_progress(monkeypatch):
    payload = json.dumps(
        {
            "ok": True,
            "profile": 1,
            "profile_name": "Нидерланды",
            "nodes_done": 3,
            "nodes_total": 4,
            "results": [
                {"index": 0, "tag": "nl-1", "dead": False, "med": 0.12, "detail": "NL"},
                {"index": 1, "tag": "nl-2", "dead": True, "med": None, "detail": "NL"},
            ],
            "best": {"index": 0, "tag": "nl-1", "med": 0.12},
        }
    )
    fake = FakeRun(payload)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.probe(1)
    assert result["ok"] is True
    assert fake.calls == [["--json", "probe", "--profile", "1"]]
    assert result["nodes"][0] == {
        "index": 0,
        "name": "nl-1",
        "detail": "NL",
        "alive": True,
        "delay": 0.12,
    }
    assert result["nodes"][1]["alive"] is False
    assert "delay" not in result["nodes"][1]
    assert result["best"] == {
        "profile_index": 1,
        "node_index": 0,
        "name": "nl-1",
        "delay": 0.12,
    }
    assert result["done"] == 3 and result["total"] == 4
    assert result["progress"] == 0.75


def test_best_normalized(monkeypatch):
    payload = json.dumps(
        {
            "ok": True,
            "applied": False,
            "nodes_done": 2,
            "nodes_total": 2,
            "results": [{"index": 5, "tag": "ch-5", "dead": False, "med": 0.2}],
            "best": {"profile_index": 2, "index": 5, "tag": "ch-5", "med": 0.2},
        }
    )
    fake = FakeRun(payload)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.best()
    assert result["ok"] is True
    assert fake.calls == [["--json", "best"]]
    assert result["best"] == {
        "profile_index": 2,
        "node_index": 5,
        "name": "ch-5",
        "delay": 0.2,
    }
    assert result["applied"] is False
    assert result["progress"] == 1.0


def test_best_without_winner_is_not_ok(monkeypatch):
    payload = json.dumps({"ok": True, "best": None, "results": [], "error": ""})
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(payload))
    result = vpn.best()
    assert result["ok"] is False
    assert result["best"] == {}
    assert "нода не найдена" in result["error"]


def test_action_commands_are_built_correctly(monkeypatch):
    fake = FakeRun(*['{"ok": true}'] * 8)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    assert vpn.on()["ok"] is True
    assert vpn.off()["ok"] is True
    assert vpn.restart()["ok"] is True
    assert vpn.mode("tun")["ok"] is True
    assert vpn.strict(True)["ok"] is True
    assert vpn.strict(False)["ok"] is True
    assert vpn.select(2, 5)["ok"] is True

    assert fake.calls == [
        ["--json", "on"],
        ["--json", "off"],
        ["--json", "restart"],
        ["--json", "mode", "tun"],
        ["--json", "strict", "on"],
        ["--json", "strict", "off"],
        ["--json", "profile", "2"],
        ["--json", "node", "5"],
    ]


def test_select_without_node_only_switches_profile(monkeypatch):
    fake = FakeRun('{"ok": true, "profile_index": 1}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    result = vpn.select(1)
    assert result["ok"] is True
    assert fake.calls == [["--json", "profile", "1"]]


def test_select_reports_failed_step(monkeypatch):
    fake = FakeRun(
        '{"ok": true, "profile_index": 1}',
        '{"ok": false, "error": "сервер #9 не найден"}',
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    result = vpn.select(1, 9)
    assert result["ok"] is False
    assert result["failed_step"] == "node"
    assert "#9" in result["error"]


def test_mode_and_strict_validate_without_subprocess(monkeypatch):
    fake = FakeRun()
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    assert vpn.mode("system")["ok"] is False
    assert vpn.strict("может быть")["ok"] is False
    assert fake.calls == []


def test_action_error_is_returned_not_raised(monkeypatch):
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun((1, "", "сервер не отвечает")))
    result = vpn.on()
    assert result["ok"] is False
    assert "сервер не отвечает" in result["error"]


def test_subscription_get_missing_file():
    result = vpn.subscription_get()
    assert result["ok"] is True
    assert result["url"] == ""
    assert result["file"] == str(paths.subscription_path())


def test_subscription_set_writes_atomically_with_0600(monkeypatch):
    monkeypatch.delenv("OMAVPN_SUB_URL", raising=False)
    result = vpn.subscription_set("https://sub.example.com/abc")
    assert result["ok"] is True
    assert result["changed"] is True

    path = paths.subscription_path()
    assert path.read_text(encoding="utf-8") == "https://sub.example.com/abc\n"
    assert stat.S_IMODE(path.stat().st_mode) == 0o600
    assert not list(path.parent.glob(".subscription.*.tmp"))
    assert vpn.subscription_get()["url"] == "https://sub.example.com/abc"

    again = vpn.subscription_set("https://sub.example.com/abc")
    assert again["ok"] is True
    assert again["changed"] is False


def test_subscription_set_rejects_bad_url_without_touching_file(monkeypatch):
    monkeypatch.delenv("OMAVPN_SUB_URL", raising=False)
    assert vpn.subscription_set("https://good.example.com/one")["ok"] is True
    path = paths.subscription_path()
    before = path.read_bytes()

    for bad in ("", "ftp://example.com/x", "https://", "not a url",
                "https://example.com/ with space"):
        result = vpn.subscription_set(bad)
        assert result["ok"] is False, bad
        assert result["error"]
        assert path.read_bytes() == before, bad
    assert not list(path.parent.glob("subscription.bak-*"))


def test_subscription_env_override_blocks_set(monkeypatch):
    monkeypatch.setenv("OMAVPN_SUB_URL", "https://env.example.com/x")
    assert vpn.subscription_get()["source"] == "env"
    result = vpn.subscription_set("https://file.example.com/y")
    assert result["ok"] is False
    assert not paths.subscription_path().exists()


def test_probe_task_runs_as_job_with_notice(monkeypatch):
    payload = json.dumps(
        {
            "ok": True,
            "profile": 0,
            "nodes_done": 1,
            "nodes_total": 1,
            "results": [{"index": 0, "tag": "de-1", "dead": False, "med": 0.1}],
            "best": {"index": 0, "tag": "de-1", "med": 0.1},
        }
    )
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(payload))

    bus = EventBus()
    seen: list[dict] = []
    bus.subscribe(seen.append)
    manager = jobs.JobManager(bus)

    submitted = manager.submit("vpn.probe", vpn.probe_task, profile_index=0, bus=bus)
    assert submitted["accepted"] is True
    assert manager.wait(submitted["job_id"], timeout=5)
    status = manager.status(submitted["job_id"])
    assert status["status"] == "done"
    assert status["progress"] == 1.0

    notices = [event for event in seen if event["type"] == "notice"]
    assert notices, "длинная задача должна сообщить результат тостом"
    assert "сервер 0" in notices[0]["text"]
    assert "https://" not in notices[0]["text"]


def test_best_task_runs_as_job(monkeypatch):
    payload = json.dumps(
        {
            "ok": True,
            "best": {"profile_index": 1, "index": 3, "tag": "nl-3", "med": 0.4},
            "results": [],
        }
    )
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(payload))

    manager = jobs.JobManager(EventBus())
    submitted = manager.submit("vpn.best", vpn.best_task)
    assert manager.wait(submitted["job_id"], timeout=5)
    assert manager.status(submitted["job_id"])["status"] == "done"


def test_status_reuses_collector(monkeypatch):
    """vpn.status() переиспользует status.collect_state, а не зовёт omavpn."""
    def fake_collect(settings, **kwargs):
        return {"vpn": {"state": "on", "mode": "tun"}, "degraded": []}

    monkeypatch.setattr(vpn.status_mod, "collect_state", fake_collect)
    result = vpn.status()
    assert result["state"] == "on"
    assert result["ok"] is True


def test_status_reports_degraded(monkeypatch):
    monkeypatch.setattr(
        vpn.status_mod,
        "collect_state",
        lambda settings, **kw: {"vpn": {"state": "off"}, "degraded": ["vpn_cli"]},
    )
    result = vpn.status()
    assert result["ok"] is False
    assert "vpn_cli" in result["degraded"]
