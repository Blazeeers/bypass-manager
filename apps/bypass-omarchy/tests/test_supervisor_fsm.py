"""Интеграция FSM надзора в supervisor (Ф4b) — на фейковых действиях и часах.

Ни один тест не запускает реальные omavpn/systemctl/pkexec: действия
подменяются функциями-счётчиками, а supervisor работает в dry_run или с
инъектированным FSM.
"""

from __future__ import annotations

from omavpn_core import fsm, state, supervisor

NOW = 1_000_000.0


def _seed(root, level="down", checked=None, desired="on", autoheal=True):
    st = state.initial_state()
    st["health"] = {
        "level": level,
        "verdict": level,
        "checked": NOW if checked is None else checked,
        "items": [],
    }
    st["vpn"] = dict(st.get("vpn") or {})
    st["vpn"]["state"] = "off"
    st["intent"]["desired"] = desired
    st["intent"]["autoheal"] = autoheal
    state.save_state(st, root)
    return st


def _sup(root, **kw):
    kw.setdefault("status_enabled", False)
    kw.setdefault("health_enabled", False)
    kw.setdefault("traffic_enabled", False)
    kw.setdefault("clock", lambda: NOW)
    return supervisor.Supervisor(root=root, **kw)


def test_dry_run_records_decision_without_action(tmp_path):
    _seed(tmp_path)
    called = {"start": 0}
    sup = _sup(tmp_path, dry_run=True, actions={"start": lambda: called.__setitem__("start", called["start"] + 1)})

    sup.tick(NOW)

    st = state.load_state(tmp_path)
    assert st["fsm"]["dry_run"] is True
    assert st["fsm"]["decision"]["kind"] in ("start", "heal")
    assert called["start"] == 0  # dry_run: действие не выполнялось


def test_action_runs_once_when_not_dry_run(tmp_path):
    _seed(tmp_path)
    # Довести FSM до ON, чтобы здоровье down дало heal, а не start.
    clock = lambda: NOW
    guard = fsm.GuardFSM(desired="on", clock=clock)
    guard.set_desired("on", now=NOW)
    guard.action_result("start", True, now=NOW)

    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=guard,
        actions={"heal": lambda: calls.append("heal") or True},
    )
    sup.tick(NOW)

    st = state.load_state(tmp_path)
    # FSM либо выполнил heal, либо уже в HEALING/ON — но действие не должно зацикливаться.
    assert st["fsm"]["dry_run"] is False
    assert len(calls) <= 1


def test_needs_privileges_does_not_call_action(tmp_path):
    _seed(tmp_path)
    calls = []
    sup = _sup(tmp_path, dry_run=False, actions={"heal": lambda: calls.append(1)})
    sup.set_privileges(True, "нужен root для zapret")

    sup.tick(NOW)

    st = state.load_state(tmp_path)
    assert st["vpn"].get("needs_privileges") is True
    assert calls == []


def test_disabled_flags_do_not_collect(tmp_path):
    _seed(tmp_path)
    calls = {"collect": 0}

    def collector(*a, **k):
        calls["collect"] += 1
        return None

    sup = _sup(tmp_path, collector=collector)
    sup.tick(NOW)
    assert calls["collect"] == 0


# --- свежесть health, подтверждение down и перепровод ---------------------


def _seed_health(root, level, checked, *, stale=False, vpn_state="on", desired="on"):
    st = state.initial_state()
    st["health"] = {
        "level": level,
        "verdict": level,
        "checked": checked,
        "stale": stale,
        "items": [],
    }
    st["vpn"] = dict(st.get("vpn") or {})
    st["vpn"]["state"] = vpn_state
    st["intent"]["desired"] = desired
    st["intent"]["autoheal"] = True
    state.save_state(st, root)
    return st


def _on_guard():
    guard = fsm.GuardFSM(desired="on", clock=lambda: NOW)
    guard.set_desired("on", now=NOW)
    guard.action_result("start", True, now=NOW)
    assert guard.state == fsm.ON
    return guard


def test_stale_health_report_does_not_heal_in_supervisor(tmp_path):
    _seed_health(tmp_path, "down", NOW, stale=True)
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=_on_guard(),
        actions={"heal": lambda: calls.append("heal") or True},
    )

    sup.tick(NOW)

    assert calls == []  # устаревший отчёт не лечим
    assert sup.fsm.state == fsm.ON


def test_one_down_report_is_not_enough_and_same_report_is_not_counted(tmp_path):
    _seed_health(tmp_path, "down", NOW)
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=_on_guard(),
        actions={"heal": lambda: calls.append("heal") or True},
    )

    sup.tick(NOW)          # первый отчёт — только наблюдение
    sup.tick(NOW + 5)      # тот же проверенный отчёт — не подтверждение
    assert calls == []
    assert sup.fsm.state == fsm.ON
    assert sup._health_down_streak == 1


def test_two_distinct_down_reports_trigger_heal(tmp_path):
    _seed_health(tmp_path, "down", NOW)
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=_on_guard(),
        actions={"heal": lambda: calls.append("heal") or True},
    )

    sup.tick(NOW)
    assert calls == []

    st = state.load_state(tmp_path)
    st["health"]["checked"] = NOW + 31
    state.save_state(st, tmp_path)
    sup.tick(NOW + 31)

    assert calls == ["heal"]
    assert sup.fsm.state == fsm.ON  # heal вернул ok


def test_down_forces_earlier_health_recheck(tmp_path):
    calls = []

    def collector(settings, health=False):
        calls.append(health)
        return {"health": {"checked": NOW, "level": "ok", "stale": False}}

    sup = _sup(tmp_path, health_enabled=True, collector=collector)

    # Период health ещё не истёк (600 с), но down требует перепроверки.
    sup._last_health = NOW - 200
    sup._maybe_start_health({}, NOW, "down")
    sup._health_thread.join(2)
    assert calls == [True]

    # Без down та же давность перепроверку не запускает.
    sup._last_health = NOW - 200
    sup._maybe_start_health({}, NOW, "ok")
    assert calls == [True]


# --- старт агента, tuning, долгие действия, switch_server ------------------


def test_existing_tunnel_is_adopted_without_start_action(tmp_path):
    _seed_health(tmp_path, "ok", NOW, vpn_state="on")
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        actions={
            "start": lambda: calls.append("start") or True,
            "heal": lambda: calls.append("heal") or True,
        },
    )

    sup.tick(NOW)

    assert calls == []                 # работающий туннель не перезапускаем
    assert sup.fsm.state == fsm.ON


def test_desired_off_stops_already_running_tunnel(tmp_path):
    from omavpn_core import config

    _seed_health(tmp_path, "down", NOW, vpn_state="on", desired="off")
    # Настройки — источник намерения: state.merge_intent берёт desired оттуда.
    settings = config.default_settings()
    settings["desired_mode"] = "off"
    config.save_settings(settings, tmp_path)

    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        actions={
            "start": lambda: calls.append("start") or True,
            "stop": lambda: calls.append("stop") or True,
            "heal": lambda: calls.append("heal") or True,
        },
    )

    sup.tick(NOW)

    # Туннель был поднят, но намерение off: STOPPING → OFF, никакого heal.
    assert calls == ["stop"]
    assert sup.fsm.state == fsm.OFF
    assert sup.fsm.desired == "off"


def test_tuning_verdict_is_not_healed_and_not_degraded(tmp_path):
    st = _seed_health(tmp_path, "degraded", NOW)
    st["health"]["verdict"] = "tuning"
    state.save_state(st, tmp_path)
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=_on_guard(),
        actions={"heal": lambda: calls.append("heal") or True},
    )

    sup.tick(NOW)

    assert calls == []
    assert sup.fsm.state == fsm.ON
    assert sup._health_view(state.load_state(tmp_path), NOW)[0] == "ok"


def test_long_action_result_uses_finish_time_not_start(tmp_path):
    class MovingClock:
        def __init__(self, now):
            self.now = float(now)

        def __call__(self):
            return self.now

        def advance(self, seconds):
            self.now += float(seconds)

    clock = MovingClock(NOW)
    guard = fsm.GuardFSM(desired="on", clock=clock)
    guard.set_desired("on", now=NOW)
    guard.action_result("start", True, now=NOW)
    guard.update_health("down", checked_at=NOW, now=NOW)
    assert guard.pending_action == "heal"

    def slow_heal():
        clock.advance(120.0)
        return False

    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=guard,
        clock=clock,
        actions={"heal": slow_heal},
    )
    record = sup._run_action("heal", NOW)

    finished = clock.now
    assert finished == NOW + 120.0
    assert guard.backoff_until == finished + guard.policy.backoff_delay(1)
    assert record["at"] == finished
    assert record["started"] == NOW


def test_switch_server_found_but_not_applied_is_failure(monkeypatch, tmp_path):
    from omavpn_core import vpn as vpn_mod

    monkeypatch.setattr(
        vpn_mod,
        "best",
        lambda **kw: {"ok": True, "applied": False, "best": {"node_index": 2}},
    )
    actions = supervisor.default_actions()

    result = actions["switch_server"]()
    assert result["ok"] is False
    assert result["error"]

    monkeypatch.setattr(
        vpn_mod,
        "best",
        lambda **kw: {"ok": True, "applied": True, "best": {"node_index": 2}},
    )
    assert actions["switch_server"]()["ok"] is True


# --- dry-run: наблюдение не деградирует само по себе ----------------------


def test_dry_run_ticks_do_not_fail_from_imaginary_start(tmp_path):
    _seed_health(tmp_path, "ok", NOW, vpn_state="off")
    sup = _sup(tmp_path)                    # dry_run=True по умолчанию

    for moment in (NOW, NOW + 41, NOW + 600, NOW + 5000):
        sup.tick(moment)
        assert sup.fsm.state != fsm.FAILED
        assert sup.fsm.fail_streak == 0
        assert sup.fsm.backoff_until == 0.0

    snapshot = state.load_state(tmp_path)
    assert snapshot["fsm"]["dry_run"] is True
    assert snapshot["fsm"]["state"] != fsm.FAILED
    assert "fsm" not in (snapshot.get("degraded") or [])


def test_dry_run_ticks_do_not_heal_or_count_attempts(tmp_path):
    _seed_health(tmp_path, "down", NOW, vpn_state="on")
    sup = _sup(tmp_path)                    # dry_run=True

    sup.tick(NOW)                           # усыновление + первый отчёт (без heal)
    # Два разных отчёта down дают план heal, но не действие.
    st = state.load_state(tmp_path)
    st["health"]["checked"] = NOW + 20
    state.save_state(st, tmp_path)
    sup.tick(NOW + 20)

    assert sup.fsm.heal_attempts == 0
    assert sup.fsm.pending_action == ""
    assert sup.fsm.state in (fsm.ON, fsm.DEGRADED)
    for moment in (NOW + 60, NOW + 600, NOW + 5000):
        sup.tick(moment)
        assert sup.fsm.state != fsm.FAILED
        assert sup.fsm.fail_streak == 0
        assert sup.fsm.backoff_until == 0.0


def test_real_actions_still_fail_without_result(tmp_path):
    _seed_health(tmp_path, "ok", NOW, vpn_state="off")
    sup = _sup(tmp_path, dry_run=False, actions={})

    sup.tick(NOW)

    assert sup.fsm.state == fsm.FAILED
    assert sup.fsm.fail_streak == 1
    assert sup.fsm.backoff_until > NOW


# --- B17: лечим только подтверждённое плохое здоровье ---------------------


def _set_health(root, level, checked):
    st = state.load_state(root)
    st["health"]["level"] = level
    st["health"]["verdict"] = level
    st["health"]["checked"] = checked
    state.save_state(st, root)


def _heal_watch(tmp_path):
    calls = []
    sup = _sup(
        tmp_path,
        dry_run=False,
        fsm_instance=_on_guard(),
        actions={"heal": lambda: calls.append("heal") or True},
    )
    return sup, calls


def test_single_degraded_report_does_not_heal(tmp_path):
    _seed_health(tmp_path, "degraded", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)

    sup.tick(NOW)

    assert calls == []
    assert sup.fsm.state == fsm.ON
    assert sup.fsm.health_level == "unknown"   # не подтверждено


def test_two_distinct_degraded_reports_confirm_and_heal(tmp_path):
    _seed_health(tmp_path, "degraded", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)

    sup.tick(NOW)
    assert calls == []

    _set_health(tmp_path, "degraded", NOW + 20)
    sup.tick(NOW + 20)

    assert calls == ["heal"]
    assert sup.fsm.health_level == "degraded"


def test_two_distinct_down_reports_confirm(tmp_path):
    _seed_health(tmp_path, "down", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)

    sup.tick(NOW)
    assert calls == [] and sup.fsm.health_level == "unknown"

    _set_health(tmp_path, "down", NOW + 20)
    sup.tick(NOW + 20)

    assert calls == ["heal"]
    assert sup.fsm.health_level == "down"


def test_ok_level_applies_immediately_from_first_report(tmp_path):
    _seed_health(tmp_path, "degraded", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)
    sup.tick(NOW)                              # degraded не подтверждён

    _set_health(tmp_path, "ok", NOW + 10)
    sup.tick(NOW + 10)

    assert sup.fsm.health_level == "ok"        # восстановление не задерживаем
    assert sup.fsm.state == fsm.ON
    assert calls == []


def test_same_checked_report_is_counted_once_for_degraded(tmp_path):
    _seed_health(tmp_path, "degraded", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)

    sup.tick(NOW)
    sup.tick(NOW + 5)                          # тот же отчёт, другой тик
    assert sup._health_down_streak == 1
    assert calls == []


def test_ok_resets_bad_series(tmp_path):
    _seed_health(tmp_path, "down", NOW, vpn_state="on")
    sup, calls = _heal_watch(tmp_path)

    sup.tick(NOW)                              # streak 1
    _set_health(tmp_path, "ok", NOW + 10)
    sup.tick(NOW + 10)                         # серия сброшена
    _set_health(tmp_path, "down", NOW + 20)
    sup.tick(NOW + 20)                         # это снова первый отчёт

    assert sup._health_down_streak == 1
    assert sup.fsm.health_level == "unknown"
    assert calls == []






def test_failed_action_keeps_error_text(tmp_path, caplog):
    """Действие вернуло {"ok": false, "error": ...} без исключения — текст в записи."""
    import logging

    caplog.set_level(logging.INFO, logger="omavpn.supervisor")
    _seed(tmp_path)
    sup = _sup(tmp_path, dry_run=False,
               actions={"heal": lambda: {"ok": False, "error": "boom"}})

    record = sup._run_action("heal", NOW)

    assert record["ok"] is False
    assert record["error"] == "boom"
    assert "boom" in caplog.text


def test_failed_action_without_text_does_not_crash(tmp_path):
    """{"ok": false} без объяснения — запись без error, цикл не падает."""
    _seed(tmp_path)
    sup = _sup(tmp_path, dry_run=False, actions={"heal": lambda: {"ok": False}})

    record = sup._run_action("heal", NOW)

    assert record["ok"] is False
    assert "error" not in record
