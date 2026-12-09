"""Ф8: действия сервисов, маршрутов и мастера — только на моках.

Ни один тест не запускает ``bin/omavpn``, ``bypass-status`` и ``systemctl``:
точки подмены — ``vpn.run_omavpn``, ``actions._run_json`` и
``actions._run_command``. Живой VPN, настоящие ``~/.config/omavpn`` и службы
не трогаются; песочница задана общей фикстурой ``sandbox``.
"""

from __future__ import annotations

import json
import subprocess
from pathlib import Path

import pytest

from omavpn_core import actions, paths, state as state_mod, vpn


class FakeOmavpn:
    """Подмена ``vpn.run_omavpn``: копит аргументы, отдаёт очередь ответов."""

    def __init__(self, *payloads: str | tuple[int, str, str]) -> None:
        self.calls: list[list[str]] = []
        self.payloads = list(payloads)

    def __call__(self, args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        self.calls.append([str(item) for item in args])
        self.timeouts: list[float] = getattr(self, "timeouts", [])
        self.timeouts.append(float(timeout))
        payload = self.payloads.pop(0) if self.payloads else '{"ok": true}'
        if isinstance(payload, tuple):
            return payload
        return 0, payload, ""


class FakeCommand:
    """Подмена ``_run_command``: очередь результатов, запоминает команды."""

    def __init__(self, *results: tuple[int, str, str]) -> None:
        self.calls: list[list[str]] = []
        self.results = list(results)

    def __call__(self, command, timeout=actions.SYSTEMCTL_TIMEOUT):
        self.calls.append([str(item) for item in command])
        rc, out, err = self.results.pop(0) if self.results else (0, "", "")
        return subprocess.CompletedProcess(self.calls[-1], rc, out, err)


class FakeJson:
    """Подмена ``_run_json`` (bypass-status): команда и готовый ответ."""

    def __init__(self, data: dict | None, reason: str = "") -> None:
        self.calls: list[list[str]] = []
        self.data = data
        self.reason = reason

    def __call__(self, command, timeout):
        self.calls.append([str(item) for item in command])
        self.timeout = timeout
        return self.data, self.reason


def test_stub_methods_empty():
    from omavpn_core.api import STUB_METHODS

    assert STUB_METHODS == frozenset()


def test_health_get_reads_state_without_writing(sandbox):
    current = state_mod.initial_state()
    current["health"] = {
        "checked": 1000.0,
        "stale": False,
        "level": "ok",
        "verdict": "ok",
        "items": [{"id": "youtube", "state": "ok"}],
    }
    state_mod.save_state(current, sandbox)
    before = paths.state_path(sandbox).stat().st_mtime

    result = actions.health_get(now=1180.0)

    assert result["ok"] is True
    assert result["level"] == "ok"
    assert result["verdict"] == "ok"
    assert result["age"] == 180
    assert result["items"] == [{"id": "youtube", "state": "ok"}]
    # Чтение: файл состояния не переписан.
    assert paths.state_path(sandbox).stat().st_mtime == before


def test_refilter_builds_commands(monkeypatch):
    fake = FakeOmavpn(
        '{"ok": true, "enabled": true}',
        '{"ok": true, "enabled": false}',
        '{"ok": true, "changed": true}',
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    assert actions.refilter("on")["ok"] is True
    assert actions.refilter("off")["ok"] is True
    assert actions.refilter("update")["ok"] is True

    assert fake.calls == [
        ["--json", "refilter", "on"],
        ["--json", "refilter", "off"],
        ["--json", "refilter", "update"],
    ]
    # Обновление качает списки — таймаут длиннее, чем у on/off.
    assert fake.timeouts[2] == actions.REFILTER_TIMEOUT
    assert fake.timeouts[0] == vpn.ACTION_TIMEOUT


def test_route_set_builds_command_with_reason(monkeypatch):
    fake = FakeOmavpn('{"ok": true, "domain": "example.com", "path": "proxy"}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = actions.route_set("example.com", "proxy", "аудит: прямой путь мёртв")

    assert result["ok"] is True
    assert fake.calls == [
        [
            "--json",
            "route",
            "set",
            "example.com",
            "proxy",
            "--no-restart",
            "--reason",
            "аудит: прямой путь мёртв",
        ]
    ]


def test_route_set_rejects_bad_input_without_running(monkeypatch):
    fake = FakeOmavpn()
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    assert actions.route_set("example.com", "tunnel")["ok"] is False
    assert actions.route_set("-bad", "proxy")["ok"] is False
    assert actions.route_set("exa mple.com", "proxy")["ok"] is False
    assert fake.calls == []


def test_route_unset_builds_command(monkeypatch):
    fake = FakeOmavpn('{"ok": true, "removed": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    assert actions.route_unset("example.com")["ok"] is True
    assert fake.calls == [
        ["--json", "route", "unset", "example.com", "--no-restart"]
    ]


def test_route_audit_command_and_apply_summary(monkeypatch):
    cached = {
        "checked": 1_800_000_000.0,
        "count": 7,
        "fixed": 2,
        "verdict": "ok",
        "probes": [],
        "actions": [
            {"domain": "a.example", "from": "direct", "to": "proxy", "ok": True},
            {"domain": "b.example", "from": "proxy", "to": "direct", "ok": False},
        ],
    }
    read = FakeJson({"route_audit": cached})
    monkeypatch.setattr(actions, "_run_json", read)

    report = actions.route_audit()          # apply=False — только кэш, без мутаций
    assert report["ok"] is True
    assert report["cached"] is True
    assert report["applied"] is False
    assert report["count"] == 7
    assert read.calls == [
        [str(Path(vpn.default_omavpn_path()).with_name("bypass-status")), "--json"]
    ]

    payload = {"ok": True, "count": 7, "fixed": 2, "probes": [], "actions": cached["actions"]}
    run = FakeJson(payload)
    monkeypatch.setattr(actions, "_run_json", run)

    applied = actions.route_audit(apply=True)
    assert applied["applied"] == 2
    assert [item["domain"] for item in applied["applied_actions"]] == ["a.example"]
    assert run.calls == [
        [str(Path(vpn.default_omavpn_path()).with_name("bypass-status")), "--route-audit"]
    ]


def test_route_audit_without_apply_never_runs_mutating_cli(sandbox, monkeypatch):
    target = paths.route_overrides_path(sandbox)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text('{"example.com": {"path": "proxy"}}', encoding="utf-8")
    before = target.read_text(encoding="utf-8")

    fake = FakeJson(
        {"route_audit": {"count": 3, "fixed": 1, "probes": [], "actions": []}}
    )
    monkeypatch.setattr(actions, "_run_json", fake)

    result = actions.route_audit(apply=False)

    # Мутирующий аудит (оверрайды + restart) не вызывался вовсе.
    assert fake.calls == [
        [str(Path(vpn.default_omavpn_path()).with_name("bypass-status")), "--json"]
    ]
    assert all("--route-audit" not in call for call in fake.calls)
    assert target.read_text(encoding="utf-8") == before
    assert result["cached"] is True
    assert result["applied"] is False


def test_route_audit_without_cached_report_is_honest(sandbox, monkeypatch):
    monkeypatch.setattr(actions, "_run_json", FakeJson({"route_audit": {}}))
    result = actions.route_audit(apply=False)

    assert result["ok"] is False
    assert result["cached"] is True
    assert result["applied"] is False
    assert "route.audit_apply" in result["error"]


def test_route_audit_broken_output_is_error_not_crash(monkeypatch):
    monkeypatch.setattr(actions, "_run_json", FakeJson(None, "пустой вывод"))
    result = actions.route_audit()
    assert result["ok"] is False
    assert "пустой вывод" in result["error"]


def test_telegram_mode_builds_command(monkeypatch):
    fake = FakeOmavpn('{"ok": true, "setting": "proxy", "path": "proxy"}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = actions.telegram_mode("proxy", "сеть режет DC")
    assert result["ok"] is True
    assert result["path"] == "proxy"
    assert fake.calls == [
        ["--json", "telegram", "proxy", "--no-restart", "--reason", "сеть режет DC"]
    ]
    assert actions.telegram_mode("через-луну")["ok"] is False


def test_zapret_needs_privileges_and_no_pkexec(monkeypatch):
    monkeypatch.setenv("OMAVPN_ZAPRET_UNIT", "zapret.service")
    fake = FakeCommand(
        (
            1,
            "",
            "Failed to start zapret.service: Interactive authentication required.",
        )
    )
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.zapret("start")

    assert result["ok"] is False
    assert result["error"] == "needs_privileges"
    assert result["unit"] == "zapret.service"
    assert fake.calls == [["systemctl", "enable", "--now", "zapret.service"]]
    assert all("pkexec" not in " ".join(call) for call in fake.calls)


def test_zapret_stop_disables_autostart(monkeypatch):
    """Явное выключение снимает автозапуск: после ребута обход не вернётся."""
    monkeypatch.setenv("OMAVPN_ZAPRET_UNIT", "zapret2.service")
    fake = FakeCommand((0, "", ""))
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.zapret("stop")
    assert result == {"ok": True, "action": "stop", "unit": "zapret2.service"}
    assert fake.calls == [["systemctl", "disable", "--now", "zapret2.service"]]


def test_zapret_restart_ok(monkeypatch):
    monkeypatch.setenv("OMAVPN_ZAPRET_UNIT", "zapret.service")
    fake = FakeCommand((0, "", ""))
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.zapret("restart")
    assert result == {"ok": True, "action": "restart", "unit": "zapret.service"}
    assert fake.calls == [["systemctl", "restart", "zapret.service"]]


def test_zapret_unknown_operation_not_run(monkeypatch):
    fake = FakeCommand()
    monkeypatch.setattr(actions, "_run_command", fake)
    assert actions.zapret("reload")["ok"] is False
    assert fake.calls == []


def test_tgws_falls_back_to_legacy_unit(monkeypatch):
    fake = FakeCommand(
        (1, "", "Failed to restart tg-ws-proxy.service: Unit tg-ws-proxy.service not found."),
        (0, "", ""),
    )
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.tgws("restart")

    assert result["ok"] is True
    assert result["unit"] == "TgWsProxy.service"
    assert fake.calls == [
        ["systemctl", "--user", "restart", "tg-ws-proxy.service"],
        ["systemctl", "--user", "restart", "TgWsProxy.service"],
    ]


def test_tgws_stop_uses_user_unit(monkeypatch):
    fake = FakeCommand()
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.tgws("stop")

    assert result["ok"] is True
    assert result["action"] == "stop"
    assert result["unit"] == "tg-ws-proxy.service"
    assert fake.calls == [["systemctl", "--user", "stop", "tg-ws-proxy.service"]]


def test_tgws_stop_falls_back_to_legacy_unit(monkeypatch):
    fake = FakeCommand(
        (1, "", "Failed to stop tg-ws-proxy.service: Unit tg-ws-proxy.service not found."),
        (0, "", ""),
    )
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.tgws("stop")

    assert result["ok"] is True
    assert result["unit"] == "TgWsProxy.service"
    assert fake.calls == [
        ["systemctl", "--user", "stop", "tg-ws-proxy.service"],
        ["systemctl", "--user", "stop", "TgWsProxy.service"],
    ]


def test_tgws_permission_denied_stops_fallback(monkeypatch):
    fake = FakeCommand((1, "", "Failed to start tg-ws-proxy.service: Access denied"))
    monkeypatch.setattr(actions, "_run_command", fake)

    result = actions.tgws("start")
    assert result["error"] == "needs_privileges"
    assert len(fake.calls) == 1


def test_zapret_rescan_builds_command(monkeypatch):
    fake = FakeJson({"ok": True, "message": "перебор запрошен"})
    monkeypatch.setattr(actions, "_run_json", fake)

    result = actions.zapret_rescan()
    assert result["ok"] is True
    assert fake.calls == [
        [str(Path(vpn.default_omavpn_path()).with_name("bypass-status")), "--rescan-request"]
    ]


def test_zapret_rescan_no_unit_is_honest(monkeypatch):
    monkeypatch.setattr(
        actions, "_run_json", FakeJson({"ok": False, "reason": "no_unit"})
    )
    result = actions.zapret_rescan()
    assert result["ok"] is False
    assert result["reason"] == "no_unit"


def test_zapret_set_writes_sandbox_file(sandbox):
    result = actions.zapret_set("split2", now=1234.0)

    assert result["ok"] is True
    target = paths.state_dir(sandbox) / "zapret-strategy.json"
    assert result["file"] == str(target)
    saved = json.loads(target.read_text(encoding="utf-8"))
    assert saved == {"strategy": "split2", "ts": 1234, "source": "api"}


def test_zapret_set_outside_sandbox_needs_privileges(monkeypatch):
    monkeypatch.setattr(paths, "_is_sandbox", lambda root=None: False)
    result = actions.zapret_set("split2")
    assert result["ok"] is False
    assert result["error"] == "needs_privileges"


def test_zapret_set_rejects_control_characters():
    assert actions.zapret_set("split2\nrm -rf /")["ok"] is False
    assert actions.zapret_set("   ")["ok"] is False


def test_wizard_test_runs_fake_prober_and_diagnose():
    calls: list[tuple[str, str]] = []

    def prober(kind, target, *, timeout=5.0, route="auto"):
        calls.append((kind, target))
        return {"status": 200, "body": "ok", "error": "", "ms": 12}

    snapshot = {
        "intent": {"desired": "on"},
        "vpn": {"state": "on", "installed": True, "caps_ok": True},
        "zapret": {"active": True},
        "refilter": {"enabled": False, "loaded": True},
        "health": {
            "checked": 1000.0,
            "stale": False,
            "level": "ok",
            "verdict": "ok",
            "items": [],
        },
    }
    settings = {
        "routing_mode": "all",
        "health_checks": [
            {
                "id": "site",
                "kind": "https",
                "target": "https://example.test/",
                "expect_status": 200,
            }
        ],
    }

    result = actions.wizard_test(
        prober=prober, snapshot=snapshot, settings=settings, now=1010.0
    )

    assert calls == [("https", "https://example.test/")]
    assert result["ok"] is True
    assert result["level"] == "ok"
    assert result["items"] == []
    assert result["checks"][0]["state"] == "ok"


def test_wizard_test_without_checks_does_not_touch_network(monkeypatch):
    def boom(*args, **kwargs):  # проверки не должны вызываться без списка
        raise AssertionError("prober вызван без проверок")

    result = actions.wizard_test(
        prober=boom,
        snapshot={"intent": {"desired": "off"}, "vpn": {"state": "off"}},
        settings={"routing_mode": "all"},
        now=1000.0,
    )
    assert result["checks"] == []
    assert result["level"] in ("ok", "degraded")


@pytest.mark.parametrize("mode", ["on", "off", "update"])
def test_refilter_unknown_mode_not_run(monkeypatch, mode):
    # Валидные режимы проходят, мусор отвергается без вызова CLI.
    fake = FakeOmavpn('{"ok": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    assert actions.refilter(mode)["ok"] is True
    assert actions.refilter("reset")["ok"] is False
    assert len(fake.calls) == 1


def test_zapret_uses_zapret2_unit_via_env(monkeypatch):
    fake = FakeCommand((0, "", ""))
    monkeypatch.setattr(actions, "_run_command", fake)
    monkeypatch.setenv("OMAVPN_ZAPRET_UNIT", "zapret2.service")
    result = actions.zapret("start")
    assert result["unit"] == "zapret2.service"
    assert fake.calls == [["systemctl", "enable", "--now", "zapret2.service"]]


def test_zapret_unit_falls_back_to_zapret1(monkeypatch):
    monkeypatch.delenv("OMAVPN_ZAPRET_UNIT", raising=False)
    # в тестовом окружении юнита zapret2 нет — откат на zapret1
    monkeypatch.setattr(actions.os.path, "exists", lambda p: False)
    assert actions._zapret_unit() == "zapret.service"
