"""Финальные регрессии liveness/session (CUMULATIVE b6f6daa4).

Контракт: 3 свежих dead → одно уведомление и один условный старт текущей
сессии; отмена по session/профилю/intent; отсутствие сессии не стартует;
кэш OFF из 30-секундного сбора не мешает dead; stale zapret; запреты
(dry-run/autoheal/panic/partial/unknown/needs_privileges/guard); cooldown и
повторный notice; стоимость probe (0 процессов/записей), отсутствие
5-секундных записей state, zapret только из кэша коллектора.

Условный старт проверяется заглушкой `vpn.on` и CLI-отказом до XRAY_BIN;
реальные бинари/сеть не запускаются.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from omavpn_core import config, liveness, state as state_mod
from omavpn_core.events import EventBus
from omavpn_core.fsm import ON
from omavpn_core.supervisor import Supervisor

T0 = 1000.0
MONO0 = 100.0
STEP = 5.0
GEN = "g1"


def _state_dir(root: Path) -> Path:
    return root / ".local" / "state" / "omavpn"


def _pid_fixtures(root: Path, *, alive: bool = False) -> dict:
    state_dir = _state_dir(root)
    state_dir.mkdir(parents=True, exist_ok=True)
    proc = root / "fake-proc"
    net = root / "fake-sys" / "class" / "net"
    for pid, cmd in ((4242, b"xray\x00"), (4243, b"sing-box\x00")):
        d = proc / str(pid)
        if alive:
            d.mkdir(parents=True, exist_ok=True)
            (d / "cmdline").write_bytes(cmd)
    (net / "omavpn0").mkdir(parents=True, exist_ok=True)
    (state_dir / "xray.pid").write_text("4242\n")
    (state_dir / "singbox.pid").write_text("4243\n")
    return {"proc": proc, "net": net, "state_dir": state_dir}


def _session(root: Path, *, state: str = "on", generation: str = GEN,
             profile: int = 0, node: int = -1, mode: str = "tun") -> dict:
    data = {"state": state, "generation": generation, "profile_index": profile,
            "node_index": node, "mode": mode, "started_at": T0 - 60}
    path = _state_dir(root) / liveness.SESSION_FILE
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data))
    return data


def _vpn(**overrides) -> dict:
    section = {"installed": True, "state": "on", "mode": "tun",
               "tun_iface": "omavpn0", "settings_error": "", "needs_privileges": False}
    section.update(overrides)
    return section


def _sections(vpn_state: str = "on", zapret: dict | None = None) -> dict:
    return {
        "vpn": _vpn(state=vpn_state),
        "zapret": zapret or {"installed": True, "active": True, "failed": False,
                             "service": "active", "strategy": "11"},
        "tgwsproxy": {"installed": True, "running": True},
        "health": {"checked": 100, "stale": False, "level": "ok", "verdict": "ok", "items": []},
        "route_audit": {"at": 90, "count": 3, "fixed": 0, "probes": []},
        "routes": {"overrides": [], "entries": [], "direct_count": 0},
        "refilter": {"enabled": True, "loaded": True, "updated": 80},
        "updates": {"checked": 70, "components": {}, "outdated": []},
        "direct": {"file": "", "count": 24},
        "degraded": [],
    }


def _live(vpn: str = "dead", confident: bool = True) -> dict:
    return {"version": 1, "vpn": vpn, "vpn_reason": "стаб",
            "vpn_confident": confident, "vpn_mode": "tun", "vpn_tun": False,
            "zapret": "ok", "zapret_reason": "кэш", "zapret_intent": "unknown",
            "zapret_action": None,
            "session": {"state": "on", "generation": GEN, "profile_index": 0,
                        "node_index": -1, "mode": "tun"},
            "checked_wall": 0.0, "checked_mono": 0.0}


def _settings(root: Path, **overrides) -> dict:
    data = dict(config.DEFAULT_SETTINGS)
    data.update({"desired_mode": "on", "autoheal": True, "local_recovery": True,
                 "mode": "tun", "profile_index": 0, "node_index": -1})
    data.update(overrides)
    config.save_settings(data, root)
    return data


def _make(root, *, collector=None, probe=None, **kwargs) -> Supervisor:
    clock = {"mono": MONO0}
    supervisor = Supervisor(
        root,
        bus=kwargs.pop("bus", EventBus(state_throttle=0.0)),
        refresh=STEP, status_enabled=True, health_enabled=False,
        traffic_enabled=False, activity_interval=1e9,
        mono_clock=lambda: clock["mono"],
        collector=collector or (lambda settings, health=False: _sections()),
        probe=probe or (lambda **kw: _live()),
        actions=kwargs.pop("actions", {}),
        dry_run=kwargs.pop("dry_run", True),
        **kwargs,
    )
    supervisor.clock = clock  # type: ignore[attr-defined]
    return supervisor


def _tick(supervisor, offset: float) -> bool:
    supervisor.clock["mono"] = MONO0 + offset  # type: ignore[attr-defined]
    return supervisor.tick(now=T0 + offset)


def _dead_setup(sandbox, **kwargs):
    """Supervisor с dead-probe; settings/session готовит сам тест."""
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={"start": lambda *a, **k: {"ok": True}},
                       dry_run=kwargs.pop("dry_run", False), **kwargs)
    return supervisor


# --- 1. серия dead -------------------------------------------------------


def test_three_fresh_dead_confirm_once_and_start_once(sandbox, monkeypatch):
    started: list[dict] = []

    def fake_on(**kwargs):
        started.append(kwargs)
        return {"ok": True}

    monkeypatch.setattr("omavpn_core.vpn.on", fake_on)
    _settings(sandbox)
    _session(sandbox)
    supervisor = _dead_setup(sandbox)
    notices: list[dict] = []
    supervisor.bus.subscribe(lambda e: notices.append(e), types={"notice"})

    for i in range(3):
        _tick(supervisor, i * STEP)
        if i < 2:
            assert started == [], f"старт не раньше 3-го подтверждения (тик {i})"
            assert [e for e in notices if e.get("source") == "liveness"] == []

    assert len(started) == 1
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1
    assert started[0] == {"expect_session": GEN, "expect_profile": 0,
                          "expect_node": -1, "expect_mode": "tun"}
    _tick(supervisor, 3 * STEP)
    assert len(started) == 1
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1


def test_streak_resets_on_off(sandbox, monkeypatch):
    monkeypatch.setattr("omavpn_core.vpn.on", lambda **kw: {"ok": True})
    _settings(sandbox)
    _session(sandbox)
    supervisor = _dead_setup(sandbox)
    calls = {"n": 0}
    original = __import__("omavpn_core.vpn", fromlist=["on"]).on

    def counting(**kwargs):
        calls["n"] += 1
        return original(**kwargs)

    monkeypatch.setattr("omavpn_core.vpn.on", counting)
    _tick(supervisor, 0)
    _tick(supervisor, STEP)
    supervisor._probe = lambda **kw: _live("off", confident=False)  # type: ignore[assignment]
    _tick(supervisor, 2 * STEP)
    supervisor._probe = lambda **kw: _live("dead")  # type: ignore[assignment]
    _tick(supervisor, 3 * STEP)
    assert calls["n"] == 0


# --- 2. сессия и кэш OFF -------------------------------------------------


def test_dead_survives_collector_off_with_session(sandbox):
    fx = _pid_fixtures(sandbox)  # pid-файлы есть, процессов нет
    _session(sandbox)
    result = liveness.probe(
        root=sandbox,
        snapshot={"vpn": _vpn(state="off"),
                  "zapret": {"installed": True, "active": True}},
        settings={"mode": "tun"}, proc_root=fx["proc"], sys_net=fx["net"],
        cached_age=1.0, now_wall=T0, now_mono=MONO0,
    )
    assert result["vpn"] == "dead" and result["vpn_confident"] is True
    assert result["session"]["generation"] == GEN


def test_no_session_means_no_action(sandbox, monkeypatch):
    started = {"n": 0}
    monkeypatch.setattr("omavpn_core.vpn.on",
                        lambda **kw: started.__setitem__("n", started["n"] + 1) or {"ok": True})
    _settings(sandbox)  # session не создаём
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={"start": lambda: {"ok": True}}, dry_run=False)
    for i in range(4):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert state_mod.load_state(sandbox)["liveness"]["recovery"]["state"] in (
        "no_session", "observe", "blocked")


def test_manual_off_session_blocks_action(sandbox):
    _settings(sandbox)
    _session(sandbox, state="off")
    started = {"n": 0}
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={}, dry_run=False,
                       recovery_action=lambda: started.__setitem__("n", started["n"] + 1))
    for i in range(4):
        _tick(supervisor, i * STEP)
    recovery = state_mod.load_state(sandbox)["liveness"]["recovery"]
    assert recovery["state"] in ("blocked", "no_session")
    assert started["n"] == 0


def test_profile_mismatch_blocks_action(sandbox):
    _settings(sandbox, profile_index=3, node_index=2)
    _session(sandbox, profile=0, node=-1)
    started = {"n": 0}
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={}, dry_run=False,
                       recovery_action=lambda: started.__setitem__("n", started["n"] + 1))
    for i in range(4):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert state_mod.load_state(sandbox)["liveness"]["recovery"]["state"] == "blocked"


def test_intent_change_between_confirm_and_start(sandbox, monkeypatch):
    started = {"n": 0}
    monkeypatch.setattr("omavpn_core.vpn.on",
                        lambda **kw: started.__setitem__("n", started["n"] + 1) or {"ok": True})
    _settings(sandbox)
    _session(sandbox)
    calls = {"n": 0}

    def probe(**kwargs):
        calls["n"] += 1
        if calls["n"] == 3:
            config.save_settings(
                dict(config.DEFAULT_SETTINGS, desired_mode="on", autoheal=True,
                     local_recovery=False, mode="tun", profile_index=0, node_index=-1),
                sandbox)
        return _live("dead")

    supervisor = _make(sandbox, probe=probe,
                       actions={"start": lambda: {"ok": True}}, dry_run=False)
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert "local_recovery" in supervisor._recovery_note
    assert state_mod.load_state(sandbox)["liveness"]["recovery"]["last_ok"] is None


def test_session_replaced_before_start_is_rechecked(sandbox, monkeypatch):
    started = {"n": 0}
    monkeypatch.setattr("omavpn_core.vpn.on",
                        lambda **kw: started.__setitem__("n", started["n"] + 1) or {"ok": True})
    _settings(sandbox)
    _session(sandbox)
    calls = {"n": 0}

    def probe(**kwargs):
        calls["n"] += 1
        if calls["n"] == 3:
            _session(sandbox, state="off")
        return _live("dead")

    supervisor = _make(sandbox, probe=probe,
                       actions={"start": lambda: {"ok": True}}, dry_run=False)
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert "сессии" in supervisor._recovery_note
    assert state_mod.load_state(sandbox)["liveness"]["recovery"]["last_ok"] is None


# --- 3. запреты ----------------------------------------------------------


@pytest.mark.parametrize(
    ("kwargs", "settings_extra", "vpn_state", "probe_vpn", "expected"),
    [
        ({"dry_run": True}, {}, "on", "dead", "read-only"),
        ({"dry_run": False}, {"autoheal": False}, "on", "dead", "blocked"),
        ({"dry_run": False}, {"desired_mode": "off"}, "on", "dead", "blocked"),
        ({"dry_run": False}, {}, "partial", "partial", None),
        ({"dry_run": False}, {}, "off", "unknown", None),
    ],
)
def test_guards_prevent_start(sandbox, kwargs, settings_extra, vpn_state, probe_vpn, expected):
    _settings(sandbox, **settings_extra)
    _session(sandbox)
    started = {"n": 0}
    supervisor = _make(
        sandbox,
        collector=lambda settings, health=False: _sections(vpn_state),
        probe=lambda **kw: _live(probe_vpn, confident=probe_vpn == "dead"),
        actions={},
        recovery_action=lambda: started.__setitem__("n", started["n"] + 1),
        **kwargs,
    )
    for i in range(4):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    if expected:
        assert state_mod.load_state(sandbox)["liveness"]["recovery"]["state"] == expected


def test_needs_privileges_prevents_start(sandbox):
    _settings(sandbox)
    _session(sandbox)
    started = {"n": 0}
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={"start": lambda: started.__setitem__("n", started["n"] + 1)},
                       dry_run=False, privileges=True, privileges_reason="нужен root")
    for i in range(4):
        _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert state_mod.load_state(sandbox)["liveness"]["recovery"]["state"] == "needs_privileges"


def test_panic_disables_local_recovery(sandbox):
    from omavpn_core import panic

    _settings(sandbox)
    assert config.load_settings(sandbox).data["local_recovery"] is True
    panic.disable_all({}, sandbox)
    assert config.load_settings(sandbox).data["local_recovery"] is False


def test_busy_guard_flock_prevents_start(sandbox):
    _settings(sandbox)
    _session(sandbox)
    started = {"n": 0}
    supervisor = _make(sandbox, probe=lambda **kw: _live("dead"),
                       actions={},
                       recovery_action=lambda: started.__setitem__("n", started["n"] + 1),
                       dry_run=False)
    with liveness.guard_lock(sandbox) as acquired:
        assert acquired is True
        for i in range(3):
            _tick(supervisor, i * STEP)
    assert started["n"] == 0
    assert "flock" in supervisor._recovery_note


# --- 4. cooldown и повторный notice -------------------------------------


def test_notice_is_not_repeated_during_cooldown(sandbox, monkeypatch):
    """Один notice на непрерывный эпизод: cooldown/backoff его не повторяют."""
    monkeypatch.setattr("omavpn_core.vpn.on", lambda **kw: {"ok": True})
    _settings(sandbox)
    _session(sandbox)
    supervisor = _dead_setup(sandbox)
    notices: list[dict] = []
    supervisor.bus.subscribe(lambda e: notices.append(e), types={"notice"})
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1
    # Продолжающийся dead и cooldown: новых notice нет, хотя попытка была.
    for i in range(3, 30):
        _tick(supervisor, i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1


def test_notice_rearms_after_healthy_probe(sandbox, monkeypatch):
    """Новое реальное падение после здорового probe снова даёт один notice."""
    monkeypatch.setattr("omavpn_core.vpn.on", lambda **kw: {"ok": True})
    _settings(sandbox)
    _session(sandbox)
    supervisor = _dead_setup(sandbox)
    notices: list[dict] = []
    supervisor.bus.subscribe(lambda e: notices.append(e), types={"notice"})
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1
    supervisor._probe = lambda **kw: _live("ok")  # type: ignore[assignment]
    _tick(supervisor, 3 * STEP)
    supervisor._probe = lambda **kw: _live("dead")  # type: ignore[assignment]
    for i in range(4, 7):
        _tick(supervisor, i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 2


def test_new_session_generation_rearms_notice(sandbox, monkeypatch):
    """Новый явный on (generation) — новый эпизод, notice снова один."""
    monkeypatch.setattr("omavpn_core.vpn.on", lambda **kw: {"ok": True})
    _settings(sandbox)
    _session(sandbox, generation="g1")
    clock = {"mono": MONO0}
    calls = {"n": 0}

    def probe(**kwargs):
        session = liveness.read_session(sandbox)
        live = _live("dead")
        live["session"] = session
        return live

    supervisor = _make(sandbox, probe=probe,
                       actions={"start": lambda *a, **k: {"ok": True}},
                       dry_run=False)
    clock = supervisor.clock
    notices: list[dict] = []
    supervisor.bus.subscribe(lambda e: notices.append(e), types={"notice"})
    for i in range(3):
        clock["mono"] = MONO0 + i * STEP
        supervisor.tick(now=T0 + i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 1
    _session(sandbox, generation="g2")  # новый on при продолжающемся dead
    for i in range(3, 6):  # после попытки серия сброшена: нужны 3 новых dead
        clock["mono"] = MONO0 + i * STEP
        supervisor.tick(now=T0 + i * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 2
    # И на следующем dead (та же generation) повтора нет.
    clock["mono"] = MONO0 + 6 * STEP
    supervisor.tick(now=T0 + 6 * STEP)
    assert len([e for e in notices if e.get("source") == "liveness"]) == 2


def test_failed_start_backs_off(sandbox, monkeypatch):
    monkeypatch.setattr("omavpn_core.vpn.on", lambda **kw: {"ok": False, "error": "нет"})
    _settings(sandbox)
    _session(sandbox)
    supervisor = _dead_setup(sandbox)
    for i in range(3):
        _tick(supervisor, i * STEP)
    recovery = state_mod.load_state(sandbox)["liveness"]["recovery"]
    assert recovery["last_ok"] is False
    assert recovery["next_at"] == pytest.approx(T0 + 2 * STEP + 600, abs=15)


def test_cached_off_with_session_still_starts(sandbox):
    """Старый cached OFF не маскирует session-on + fresh confirmed dead."""
    _settings(sandbox)
    _session(sandbox)
    started = {"n": 0}
    supervisor = _make(
        sandbox,
        collector=lambda settings, health=False: _sections("off"),
        probe=lambda **kw: _live("dead"),
        actions={},
        recovery_action=lambda: started.__setitem__("n", started["n"] + 1),
        dry_run=False,
    )
    # В реальном агенте после падения FSM уже ON; первый старт FSM не имитируем.
    supervisor.fsm.state = ON
    supervisor._fsm_bootstrapped = True
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert started["n"] == 1
    assert supervisor.fsm.state == ON


def test_needs_privileges_gate_with_fsm_on(sandbox):
    """Реальный гейт прав при FSM ON (не read-only/no_session/др.)."""
    _settings(sandbox)
    _session(sandbox)
    started = {"n": 0}
    supervisor = _make(
        sandbox,
        collector=lambda settings, health=False: _sections("partial"),
        probe=lambda **kw: _live("dead"),
        actions={},
        recovery_action=lambda: started.__setitem__("n", started["n"] + 1),
        dry_run=False, privileges=True, privileges_reason="нужен root",
    )
    for i in range(3):
        _tick(supervisor, i * STEP)
    assert supervisor.fsm.state == ON
    assert supervisor.fsm.needs_privileges is True
    assert started["n"] == 0
    recovery = state_mod.load_state(sandbox)["liveness"]["recovery"]
    assert recovery["state"] == "needs_privileges"


# --- 5. zapret -----------------------------------------------------------


@pytest.mark.parametrize(
    ("cached", "expected"),
    [
        ({"installed": True, "active": True, "service": "active"}, "ok"),
        ({"installed": True, "active": False, "failed": True, "service": "failed"}, "failed"),
        ({"installed": True, "active": False, "service": "inactive"}, "inactive"),
        ({"installed": False, "active": False, "service": ""}, "unknown"),
    ],
)
def test_zapret_failed_vs_inactive(sandbox, cached, expected):
    fx = _pid_fixtures(sandbox, alive=True)
    result = liveness.probe(
        root=sandbox, snapshot={"vpn": _vpn(), "zapret": cached},
        settings={"mode": "tun"}, proc_root=fx["proc"], sys_net=fx["net"],
        cached_age=1.0, now_wall=T0, now_mono=MONO0,
    )
    assert result["zapret"] == expected
    assert result["zapret_intent"] == "unknown"
    assert result["zapret_action"] is None


@pytest.mark.parametrize(("age", "expected"),
                         [(0.0, "ok"), (89.0, "ok"), (91.0, "unknown"), (None, "unknown")])
def test_zapret_is_capped_by_collector_age(sandbox, age, expected):
    fx = _pid_fixtures(sandbox, alive=True)
    result = liveness.probe(
        root=sandbox,
        snapshot={"vpn": _vpn(),
                  "zapret": {"installed": True, "active": True, "service": "active"}},
        settings={"mode": "tun"}, proc_root=fx["proc"], sys_net=fx["net"],
        cached_age=age, now_wall=T0, now_mono=MONO0,
    )
    assert result["zapret"] == expected


def test_stale_zapret_after_failed_collects(sandbox):
    _settings(sandbox)
    _session(sandbox)
    old = state_mod.initial_state()
    old["vpn"] = _vpn()
    old["zapret"] = {"installed": True, "active": True, "failed": False, "service": "active"}
    state_mod.save_state(old, sandbox)

    def failing(settings, health=False):
        raise RuntimeError("bypass-status недоступен")

    supervisor = _make(sandbox, collector=failing, probe=liveness.probe)
    for i in range(24):
        _tick(supervisor, i * STEP)
    assert state_mod.load_state(sandbox)["liveness"]["zapret"] == "unknown"


# --- 6. стоимость и записи ----------------------------------------------


def test_probe_reads_only_and_does_not_spawn(sandbox):
    fx = _pid_fixtures(sandbox, alive=True)
    _session(sandbox)

    def no_process(*_a, **_k):
        raise AssertionError("probe не должен запускать процессы")

    original_run, original_popen = subprocess.run, subprocess.Popen
    subprocess.run, subprocess.Popen = no_process, no_process
    try:
        before = sorted((p.name, p.stat().st_mtime_ns) for p in fx["state_dir"].iterdir())
        for _ in range(100):
            result = liveness.probe(
                root=sandbox,
                snapshot={"vpn": _vpn(), "zapret": {"installed": True, "active": True}},
                settings={"mode": "tun"}, proc_root=fx["proc"], sys_net=fx["net"],
                cached_age=1.0, now_wall=T0, now_mono=MONO0,
            )
        after = sorted((p.name, p.stat().st_mtime_ns) for p in fx["state_dir"].iterdir())
    finally:
        subprocess.run, subprocess.Popen = original_run, original_popen
    assert result["vpn"] == "ok"
    assert before == after


def test_steady_state_has_no_extra_writes(sandbox):
    _settings(sandbox)
    _session(sandbox)
    supervisor = _make(sandbox, probe=lambda **kw: _live("ok"), status_interval=1e9)
    flags = [_tick(supervisor, i * STEP) for i in range(24)]
    assert flags[0] is True
    assert not any(flags[2:]), f"state пишется в покое: {flags}"
    rev = state_mod.load_state(sandbox)["rev"]
    flags2 = [_tick(supervisor, i * STEP) for i in range(24, 34)]
    assert not any(flags2)
    assert state_mod.load_state(sandbox)["rev"] == rev


def test_five_second_probe_then_collector_30s(sandbox):
    calls = {"collector": 0, "probe": 0}

    def collector(settings, health=False):
        calls["collector"] += 1
        return _sections()

    def probe(**kw):
        calls["probe"] += 1
        return _live("ok")

    _settings(sandbox)
    _session(sandbox)
    supervisor = _make(sandbox, collector=collector, probe=probe)
    for i in range(24):
        _tick(supervisor, i * STEP)
    assert calls["probe"] == 24
    assert calls["collector"] == 4


# --- 7. CLI: отказ до запуска бинарей -----------------------------------


def _run_cli(sandbox, *args: str) -> subprocess.CompletedProcess:
    env = dict(os.environ)
    env["OMAVPN_ROOT"] = str(sandbox)
    env["HOME"] = str(sandbox)  # CLI строит STATE от HOME, а не от OMAVPN_ROOT
    repo = Path(__file__).resolve().parents[1]
    return subprocess.run(
        [sys.executable, str(repo / "bin" / "omavpn"), "--json", *args],
        capture_output=True, text=True, env=env, timeout=60,
    )


def test_cli_rejects_stale_session_before_any_binary(sandbox):
    _session(sandbox, generation="old")
    proc = _run_cli(sandbox, "on", "--expect-session", "new")
    assert proc.returncode != 0
    assert "сессия" in (proc.stdout + proc.stderr).lower()
    assert not (_state_dir(sandbox) / "xray.json").exists()


def test_cli_rejects_profile_change_before_any_binary(sandbox):
    _session(sandbox, profile=1)
    proc = _run_cli(sandbox, "on", "--expect-session", GEN, "--expect-profile", "0")
    assert proc.returncode != 0
    assert "профиль" in (proc.stdout + proc.stderr).lower()
    assert not (_state_dir(sandbox) / "xray.json").exists()


def test_cli_live_process_conditional_start_touches_nothing(sandbox):
    """Уже живой xray: условный on отменяется до _cmd_off, процесс не тронут."""
    import signal

    _settings(sandbox)
    _session(sandbox)
    _pid_fixtures(sandbox)  # создаёт каталог state
    child = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(60)", "xray"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    try:
        (_state_dir(sandbox) / "xray.pid").write_text(f"{child.pid}\n")
        proc = _run_cli(sandbox, "on", "--expect-session", GEN,
                        "--expect-profile", "0", "--expect-node", "-1",
                        "--expect-mode", "tun")
        assert proc.returncode != 0
        assert "живы" in (proc.stdout + proc.stderr).lower()
        assert child.poll() is None, "живой процесс не должен быть остановлен"
    finally:
        if child.poll() is None:
            child.send_signal(signal.SIGTERM)
            child.wait(timeout=10)


def test_session_write_failure_after_start_keeps_vpn(sandbox):
    """Сбой записи session после старта: ok=true, VPN не гасится, retry нет."""
    import importlib.util
    from importlib.machinery import SourceFileLoader

    _settings(sandbox)
    repo = Path(__file__).resolve().parents[1]
    loader = SourceFileLoader("omavpn_cli_test", str(repo / "bin" / "omavpn"))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)

    state = _state_dir(sandbox)
    state.mkdir(parents=True, exist_ok=True)
    bin_file = sandbox / "fake-xray"
    bin_file.write_text("#!/bin/sh\nexit 0\n")
    bin_file.chmod(0o755)
    mod.HOME = sandbox
    mod.STATE = state
    mod.CONF = sandbox / ".config" / "omavpn"
    mod.SESSION = state / liveness.SESSION_FILE
    mod.RUNTIME = state / "state.json"
    mod.XRAY_CFG = state / "xray.json"
    mod.SB_CFG = state / "singbox.json"
    mod.XRAY_BIN = bin_file
    mod.SB_BIN = bin_file
    mod.XRAY_PID = state / "xray.pid"
    mod.SB_PID = state / "singbox.pid"
    mod.XRAY_LOG = state / "xray.log"
    mod.SB_LOG = state / "sing-box.log"

    stops = {"off": 0, "stop_proc": 0}
    mod.settings = lambda: {"mode": "tun", "profile_index": 0, "node_index": -1,
                            "stack": "gvisor", "strict_route": False}
    mod.ensure_dirs = lambda: None
    mod.get_configs = lambda: [{"outbounds": [{"tag": "proxy"}]}]
    mod.check_profile = lambda index: 0
    mod.check_node = lambda profile, node: -1
    mod.node_outbounds = lambda profile: [{"tag": "proxy"}]
    mod.nodes = lambda profile: [{"tag": "proxy"}]
    mod.build_xray = lambda profile, node: {"outbounds": []}
    mod.server_endpoints = lambda profile: ([], [])
    mod.build_singbox = lambda profile, strict, stack=None, *, endpoints: {
        "inbounds": [{}], "outbounds": [],
    }
    mod.validate = lambda *a, **k: ""
    mod.save_singbox_config = lambda cfg: ""
    mod.set_settings = lambda **k: None
    mod.wait_default_route = lambda: True
    mod._cmd_off = lambda *a, **k: stops.__setitem__("off", stops["off"] + 1) or {"ok": True}
    mod.stop_proc = lambda *a, **k: stops.__setitem__("stop_proc", stops["stop_proc"] + 1)
    mod.spawn = lambda *a, **k: object()
    mod.wait_port = lambda *a, **k: True
    mod.wait_iface = lambda *a, **k: True
    mod._listen_inodes = lambda port: set()
    mod.log_tail = lambda *a, **k: ""
    mod._proxy_ok = lambda *a, **k: True
    mod._tun_ok = lambda *a, **k: True
    mod.profiles = lambda: [{"name": "p0"}]
    original_save = mod.save_json

    def save_json(path, data):
        if str(path) == str(mod.SESSION):
            raise OSError("диск недоступен")
        return original_save(path, data)

    mod.save_json = save_json

    result = mod._cmd_on(0, -1, "tun")
    assert result["ok"] is True and result["running"] is True
    assert result["session_confirmed"] is False
    assert "session_error" in result
    assert stops["off"] == 1, "внутренняя очистка до старта — один off, после сбоя session — ни одного"
    assert stops["stop_proc"] == 0, "после сбоя записи session VPN не гасится"
    assert not mod.SESSION.exists()


# --- 8. UI без ложного «устарело» --------------------------------------


def test_header_no_false_stale_rule():
    header = (Path(__file__).resolve().parents[1]
              / "shell-plugin" / "bypass-status" / "components" / "Header.qml").read_text()
    start = header.index("livenessText")
    block = header[start:start + 900]
    assert "Date.now" not in block, "liveness-текст не должен считать возраст checked"
    assert "устарела" not in block
    assert "no_session" in block and "read-only" in block
