"""FSM надзора: переходы, дедлайны, heal-политика, backoff, switch, права.

Все тесты чистые: часы подставные, никаких файлов, процессов и сети.
"""

from __future__ import annotations

import pytest

from omavpn_core import fsm as fsm_mod
from omavpn_core.fsm import (
    CONNECTING,
    DEGRADED,
    FAILED,
    HEALING,
    OFF,
    ON,
    STOPPING,
    GuardFSM,
    GuardPolicy,
)

START = 10_000.0


class Clock:
    """Подставные часы: время двигается только вручную."""

    def __init__(self, now: float = START) -> None:
        self.now = float(now)

    def __call__(self) -> float:
        return self.now

    def advance(self, seconds: float) -> float:
        self.now += float(seconds)
        return self.now


def _ready(clock: Clock, policy: GuardPolicy | None = None) -> GuardFSM:
    """FSM с поднятым туннелем: OFF → CONNECTING → ON."""
    machine = GuardFSM(desired="off", clock=clock, policy=policy)
    decision = machine.set_desired("on")
    assert decision.kind == "start"
    assert machine.state == CONNECTING
    assert machine.action_result("start", True).kind is None
    assert machine.state == ON
    return machine


# -- запуск и таймаут подключения -----------------------------------------


def test_off_desired_on_connects_then_on():
    clock = Clock()
    machine = GuardFSM(desired="off", clock=clock)
    assert machine.state == OFF

    decision = machine.set_desired("on")

    assert decision.kind == "start"
    assert decision.deadline == START + 40.0
    assert machine.state == CONNECTING
    assert machine.pending_action == "start"

    assert machine.action_result("start", True).kind is None
    assert machine.state == ON
    assert machine.fail_streak == 0


def test_connect_timeout_goes_failed_with_backoff():
    clock = Clock()
    machine = GuardFSM(desired="off", clock=clock)
    machine.set_desired("on")

    machine.tick(START + 39.0)
    assert machine.state == CONNECTING

    decision = machine.tick(START + 40.0)
    assert decision.kind is None
    assert machine.state == FAILED
    assert machine.fail_streak == 1
    assert machine.backoff_until == START + 40.0 + 600.0

    # До истечения паузы повторного старта нет, после — есть.
    assert machine.tick(machine.backoff_until - 1).kind is None
    retry = machine.tick(machine.backoff_until)
    assert retry.kind == "start"
    assert machine.state == CONNECTING


# -- heal: успех, неудача, backoff ----------------------------------------


def test_health_down_fresh_triggers_single_heal_then_on():
    clock = Clock()
    machine = _ready(clock)

    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)

    assert decision.kind == "heal"
    assert decision.deadline == clock.now + 60.0
    assert machine.state == HEALING
    assert machine.pending_action == "heal"

    # Одно действие за раз: пока результата нет, второго heal не выдаём.
    assert machine.tick(clock.now + 1).kind is None
    assert machine.state == HEALING

    assert machine.action_result("heal", True).kind is None
    assert machine.state == ON
    assert machine.fail_streak == 0
    assert machine.backoff_until == 0.0


def test_heal_failure_backoff_blocks_retry_until_due():
    clock = Clock()
    machine = _ready(clock)

    machine.update_health("down", checked_at=clock.now, now=clock.now)
    failed = machine.action_result("heal", False, now=clock.now)

    assert failed.kind is None
    assert machine.state == DEGRADED
    assert machine.fail_streak == 1
    assert machine.backoff_until == clock.now + 600.0

    # Внутри паузы — ни heal, ни других действий.
    early = machine.tick(clock.now + 60.0)
    assert early.kind is None
    assert "пауза" in early.reason or "backoff" in early.reason
    assert machine.state == DEGRADED

    # После паузы и с ещё свежим отчётом — повторный heal.
    due = machine.tick(clock.now + 601.0)
    assert due.kind == "heal"
    assert machine.state == HEALING


def test_stale_health_report_never_heals():
    clock = Clock()
    machine = _ready(clock)

    decision = machine.update_health(
        "down",
        checked_at=clock.now - 1300.0,  # > 2 * health_minutes (1200 с)
        now=clock.now,
    )

    assert decision.kind is None
    assert "устарел" in decision.reason
    assert machine.state == DEGRADED  # деградацию показываем
    assert machine.pending_action == ""

    # И тик по тому же отчёту тоже не лечит.
    assert machine.tick(clock.now + 5).kind is None
    assert machine.state == DEGRADED


def test_degraded_does_not_heal_on_unknown_report():
    """Отчёт unknown после неудачи не должен лечить «не по чему»."""
    clock = Clock()
    machine = _ready(clock)
    machine.update_health("down", checked_at=clock.now, now=clock.now)
    machine.action_result("heal", False, now=clock.now)
    assert machine.state == DEGRADED
    pause = machine.backoff_until - clock.now

    clock.advance(pause + 1)
    machine.update_health("unknown", checked_at=clock.now, now=clock.now)

    decision = machine.tick(clock.now)

    assert decision.kind is None
    assert machine.state == DEGRADED
    assert machine.heal_attempts == 1  # новых попыток нет


def test_health_ok_returns_degraded_to_on_without_heal():
    clock = Clock()
    machine = _ready(clock)
    machine.update_health("down", checked_at=clock.now, now=clock.now)
    machine.action_result("heal", False, now=clock.now)
    assert machine.state == DEGRADED

    decision = machine.update_health("ok", checked_at=clock.now, now=clock.now)

    assert decision.kind is None
    assert machine.state == ON


# -- смена сервера после трёх неудач --------------------------------------


def _fail_heal(machine: GuardFSM, clock: Clock) -> None:
    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)
    assert decision.kind == "heal"
    machine.action_result("heal", False, now=clock.now)


def test_three_failures_switch_server_then_cooldown():
    policy = GuardPolicy(
        health_minutes=100.0,       # отчёт свеж дольше пауз теста
        heal_min_gap_bad=0.0,
        backoff_base=60.0,
        backoff_cap=240.0,
        switch_after=3,
        switch_cooldown=600.0,
    )
    clock = Clock()
    machine = _ready(clock, policy)

    _fail_heal(machine, clock)                 # streak 1, пауза 60
    clock.advance(61)
    _fail_heal(machine, clock)                 # streak 2, пауза 120
    clock.advance(121)
    _fail_heal(machine, clock)                 # streak 3, пауза 240
    assert machine.fail_streak == 3
    assert machine.state == DEGRADED

    clock.advance(241)
    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)

    assert decision.kind == "switch_server"
    assert machine.state == HEALING
    assert machine.last_switch_at == clock.now

    # Зависшая смена сервера: дедлайн 60 с → снова DEGRADED, но не повтор
    # смены: кулдаун 10 минут сильнее.
    machine.tick(clock.now + 61)
    assert machine.state == DEGRADED
    assert machine.fail_streak == 4

    within = machine.update_health(
        "down", checked_at=clock.now + 301, now=clock.now + 301
    )
    assert within.kind is None
    assert "кулдаун" in within.reason

    after = machine.update_health(
        "down", checked_at=clock.now + 601, now=clock.now + 601
    )
    assert after.kind == "switch_server"


def test_successful_switch_resets_streak_and_returns_on():
    policy = GuardPolicy(
        health_minutes=100.0,
        heal_min_gap_bad=0.0,
        backoff_base=60.0,
        backoff_cap=240.0,
        switch_after=3,
    )
    clock = Clock()
    machine = _ready(clock, policy)

    for _ in range(3):
        _fail_heal(machine, clock)
        clock.advance(241)

    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)
    assert decision.kind == "switch_server"

    assert machine.action_result("switch_server", True).kind is None
    assert machine.state == ON
    assert machine.fail_streak == 0
    assert machine.backoff_until == 0.0
    assert machine.heal_failures == 0


def test_switch_is_rejected_when_disabled():
    policy = GuardPolicy(heal_min_gap_bad=0.0, backoff_base=60.0, switch_after=3)
    clock = Clock()
    machine = _ready(clock, policy)
    machine.switch_enabled = False

    for _ in range(3):
        _fail_heal(machine, clock)
        clock.advance(machine.policy.backoff_delay(machine.fail_streak) + 1)

    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)
    assert decision.kind == "heal"  # переключаться некуда — продолжаем лечить


# -- намерение off ---------------------------------------------------------


def test_desired_off_stops_and_never_heals():
    clock = Clock()
    machine = _ready(clock)

    decision = machine.set_desired("off")

    assert decision.kind == "stop"
    assert decision.deadline == clock.now + 15.0
    assert machine.state == STOPPING

    # Свежий плохой отчёт при желании off ничего не лечит.
    ignored = machine.update_health("down", checked_at=clock.now, now=clock.now)
    assert ignored.kind is None
    assert machine.state == STOPPING

    assert machine.action_result("stop", True).kind is None
    assert machine.state == OFF

    assert machine.update_health("down", checked_at=clock.now, now=clock.now).kind is None
    assert machine.tick(clock.now + 999).kind is None
    assert machine.state == OFF


def test_stopping_deadline_falls_back_to_off():
    clock = Clock()
    machine = _ready(clock)
    machine.set_desired("off")

    machine.tick(clock.now + 14)
    assert machine.state == STOPPING

    machine.tick(clock.now + 15)
    assert machine.state == OFF


# -- маршруты не перезапускают туннель -----------------------------------


def test_route_change_has_no_fsm_input_and_does_not_restart():
    clock = Clock()
    machine = _ready(clock)
    machine.update_health("ok", checked_at=clock.now, now=clock.now)

    # Входа «сменился маршрут» у FSM нет вовсе — это не событие состояния.
    public = [name for name in dir(machine) if not name.startswith("_")]
    assert not any("route" in name.lower() for name in public)

    for offset in (30, 600, 3600):
        decision = machine.tick(clock.now + offset)
        assert decision.kind is None
        assert machine.state == ON


# -- зависшие действия -----------------------------------------------------


def test_hung_heal_action_fails_by_deadline_and_waits_backoff():
    clock = Clock()
    machine = _ready(clock)
    machine.update_health("down", checked_at=clock.now, now=clock.now)
    started = clock.now

    # Ровно на дедлайне действие считается зависшим.
    decision = machine.tick(started + 60.0)

    assert decision.kind is None
    assert machine.state == DEGRADED
    assert machine.fail_streak == 1
    assert machine.backoff_until > started + 60.0
    assert machine.pending_action == ""


def test_heal_window_caps_multi_action_heal():
    policy = GuardPolicy(action_timeout=200.0, heal_window=180.0)
    clock = Clock()
    machine = _ready(clock, policy)
    machine.update_health("down", checked_at=clock.now, now=clock.now)

    decision = machine.tick(clock.now + 180.0)

    assert decision.kind is None
    assert machine.state == FAILED
    assert "180" in machine.last_error


# -- права ----------------------------------------------------------------


def test_needs_privileges_blocks_start_without_pkexec():
    clock = Clock()
    machine = GuardFSM(desired="off", clock=clock)
    machine.set_privileges_required(True, "нет cap_net_admin у sing-box")

    decision = machine.set_desired("on")

    assert decision.kind == "needs_privileges"
    assert "cap_net_admin" in decision.reason
    assert machine.state == OFF
    assert machine.pending_action == ""

    # Права появились — старт разрешён.
    machine.set_privileges_required(False)
    assert machine.set_desired("on").kind == "start"
    machine.action_result("start", True)
    assert machine.state == ON


def test_needs_privileges_blocks_heal_but_keeps_degraded():
    clock = Clock()
    machine = _ready(clock)
    machine.set_privileges_required(True, "нужен пароль для setcap")

    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)

    assert decision.kind == "needs_privileges"
    assert machine.state == DEGRADED
    assert machine.pending_action == ""
    assert machine.heal_attempts == 0
    assert machine.last_heal_at == 0.0


# -- политика и снимок ----------------------------------------------------


def test_backoff_is_exponential_with_cap():
    policy = GuardPolicy()

    delays = [policy.backoff_delay(streak) for streak in range(1, 8)]

    assert delays == [600.0, 1200.0, 2400.0, 3600.0, 3600.0, 3600.0, 3600.0]
    assert policy.freshness() == 1200.0
    assert policy.heal_gap("down") == 600.0
    assert policy.heal_gap("ok") == 2700.0


def test_state_dict_has_contract_fields():
    clock = Clock()
    machine = _ready(clock)
    machine.update_health("down", checked_at=clock.now, now=clock.now)

    snapshot = machine.to_state_dict(now=clock.now)

    for key in (
        "state",
        "since",
        "fail_streak",
        "last_heal_at",
        "last_switch_at",
        "backoff_until",
        "health",
        "counters",
        "needs_privileges",
    ):
        assert key in snapshot
    assert snapshot["state"] == HEALING
    assert snapshot["health"] == {
        "level": "down",
        "checked_at": clock.now,
        "fresh": True,
    }
    assert snapshot["counters"]["connects"] == 1
    assert snapshot["counters"]["heal_attempts"] == 1


def test_unknown_and_aliased_levels_do_not_heal():
    clock = Clock()
    machine = _ready(clock)

    assert machine.update_health("unknown", checked_at=clock.now, now=clock.now).kind is None
    assert machine.update_health("idle", checked_at=clock.now, now=clock.now).kind is None
    assert machine.state == ON

    # Алиасы «плохого» уровня приводятся к down и лечатся как обычно.
    decision = machine.update_health("bad", checked_at=clock.now, now=clock.now)
    assert decision.kind == "heal"
    assert machine.health_level == "down"


def test_invalid_desired_rejected():
    machine = GuardFSM(desired="off", clock=Clock())
    with pytest.raises(ValueError):
        machine.set_desired("auto")


# -- уже поднятый туннель и подставные часы от нуля ------------------------


def test_adopt_running_goes_on_without_start_action():
    clock = Clock(now=0.0)
    machine = GuardFSM(desired="on", clock=clock)

    decision = machine.adopt_running()

    assert decision.kind is None
    assert machine.state == ON
    assert machine.connects == 0
    # Повтор ничего не ломает и второе усыновление не нужно.
    assert machine.adopt_running().kind is None
    assert machine.state == ON


def test_heal_gap_uses_attempt_counter_not_timestamp_sentinel():
    """Метка last_heal_at=0 (часы от нуля) не должна отключать gap после heal."""
    clock = Clock(now=0.0)
    machine = _ready(clock)
    machine.health_checked_at = 1.0      # отчёт есть и свежий
    machine.health_level = "down"
    machine.last_heal_at = 0.0
    machine.heal_attempts = 1            # heal уже был

    decision = machine._maybe_heal(0.0)

    assert decision.kind is None
    assert "heal не чаще" in decision.reason
    assert machine.state == ON


def test_switch_cooldown_uses_counter_not_timestamp_sentinel():
    policy = GuardPolicy(
        heal_min_gap_bad=0.0,
        switch_after=1,
        switch_cooldown=600.0,
    )
    clock = Clock(now=0.0)
    machine = _ready(clock, policy)
    machine.health_checked_at = 1.0
    machine.health_level = "down"
    machine.fail_streak = 1
    machine.switches = 1
    machine.last_switch_at = 0.0        # смена сервера была ровно в 0

    decision = machine._maybe_heal(0.0)

    assert decision.kind is None
    assert "кулдаун" in decision.reason


# -- dry-run: наблюдатель, а не должник ------------------------------------


def test_dry_run_start_does_not_arm_deadline_or_fail():
    clock = Clock()
    machine = GuardFSM(desired="on", clock=clock, dry_run=True)

    decision = machine.set_desired("on")

    assert decision.kind == "start"
    assert machine.state == OFF                 # CONNECTING не взводим
    assert machine.pending_action == ""
    assert machine.connects == 0
    assert decision.deadline is None

    # Серия тиков: собственное бездействие не превращается в FAILED/backoff.
    for offset in (41.0, 600.0, 100_000.0):
        machine.tick(clock.now + offset)
        assert machine.state == OFF
        assert machine.fail_streak == 0
        assert machine.backoff_until == 0.0


def test_dry_run_heal_is_plan_only_without_counters_and_healing():
    clock = Clock()
    machine = GuardFSM(desired="on", clock=clock, dry_run=True)
    machine.adopt_running()

    decision = machine.update_health("down", checked_at=clock.now, now=clock.now)

    assert decision.kind == "heal"
    assert machine.state == DEGRADED
    assert machine.pending_action == ""
    assert machine.heal_attempts == 0
    assert machine.last_heal_at == 0.0
    assert machine.fail_streak == 0

    for offset in (60.0, 180.0, 3600.0):
        machine.tick(clock.now + offset)
        assert machine.state == DEGRADED
        assert machine.fail_streak == 0
        assert machine.backoff_until == 0.0


def test_dry_run_false_still_fails_without_action_result():
    clock = Clock()
    machine = GuardFSM(desired="on", clock=clock, dry_run=False)

    assert machine.set_desired("on").kind == "start"
    assert machine.state == CONNECTING

    decision = machine.tick(clock.now + 40.0)

    assert decision.kind is None
    assert machine.state == FAILED
    assert machine.fail_streak == 1
    assert machine.backoff_until > clock.now





def test_state_constants_are_complete():
    assert fsm_mod.STATES == (OFF, CONNECTING, ON, DEGRADED, HEALING, STOPPING, FAILED)
    assert set(fsm_mod.DECISION_KINDS) == {
        None,
        "start",
        "stop",
        "heal",
        "switch_server",
        "needs_privileges",
    }
