"""Мастер настройки — чистый FSM (фаза 4, подшаг 4H, D-037).

Три слоя сверки (паттерн 3C/4B/…/4G):
1. замороженные goldens (``tests/goldens/wizard_corpus.json`` — захват
   ``tools/capture_goldens_wizard.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными ``omavpn_core.wizard`` (FSM, время
  мок'ом) и ``bypass_tray.wizard`` (``is_done``);
3. юниты: переходы FSM, шов Clock ``now``, ошибки ``WizardError``,
   правила ``needs_run``/``configured``, tray-хелпер.

Tray-сторона: модель состояния иная (``schema/results/notes``), переходы
``current_step``/``can_back``/``can_next`` требуют tray-нормализации —
отложение D-037 (фаза 5+); здесь чистый ``tray_is_done``.
"""

from __future__ import annotations

import copy
import json
import sys
from pathlib import Path
from unittest import mock

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import wizard_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import wizard as core_wizard  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "wizard_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))
NOW = corpus.NOW


def _load_omarchy():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-omarchy" / "lib"))
    try:
        from omavpn_core import wizard  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"omavpn_core.wizard не импортируется: {exc}")
    return wizard


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import wizard  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"bypass_tray.wizard не импортируется: {exc}")
    return wizard


def _run_core_trans(op, state, kwargs):
    """Core-FSM операция с швом now=NOW (для golden-теста переходов)."""
    try:
        if op == "status":
            result = ("ok", core_wizard.status(state))
        elif op == "next":
            result = ("ok", core_wizard.next(state, kwargs.get("step"),
                                             now=NOW))
        elif op == "back":
            result = ("ok", core_wizard.back(state, kwargs.get("step")))
        elif op == "skip":
            result = ("ok", core_wizard.skip(state, kwargs.get("step"),
                                             now=NOW))
        elif op == "finish":
            result = ("ok", core_wizard.finish(state, now=NOW))
        elif op == "later":
            result = ("ok", core_wizard.later(state, kwargs.get("seconds"),
                                              now=NOW))
        elif op == "reset":
            result = ("ok", core_wizard.reset())
        else:
            raise AssertionError(op)
    except Exception as exc:  # noqa: BLE001
        result = ("err", type(exc).__name__, str(exc))
    return result


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["omarchy"]["normalise"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["normalise"]])
def test_golden_normalise(case) -> None:
    raw = case["input"]
    assert core_wizard.normalise(
        copy.deepcopy(raw) if isinstance(raw, dict) else raw) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["transitions"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["transitions"]])
def test_golden_transition(case) -> None:
    fresh = copy.deepcopy(case["state"])
    result = _run_core_trans(case["op"], fresh, case["kwargs"])
    assert list(result) == case["output"], case["name"]
    assert fresh == case["mutated"], case["name"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["needs_run"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["needs_run"]])
def test_golden_needs_run(case) -> None:
    assert core_wizard.needs_run(case["settings"], case["state"],
                                 now=NOW) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["configured"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["configured"]])
def test_golden_configured(case) -> None:
    assert core_wizard.configured(case["state"],
                                  case["settings"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_is_done"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["tray_is_done"]])
def test_golden_tray_is_done(case) -> None:
    assert core_wizard.tray_is_done(case["state"]) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_omarchy_wizard_match_core() -> None:
    wz = _load_omarchy()
    for index, (raw,) in enumerate(corpus.NORMALISE_CASES):
        assert wz._normalise(copy.deepcopy(raw) if isinstance(raw, dict)
                             else raw) == \
            core_wizard.normalise(copy.deepcopy(raw) if isinstance(raw, dict)
                                  else raw), index
    for name, op, state, kwargs in corpus.TRANSITION_CASES:
        with mock.patch.object(wz.time, "time", return_value=NOW):
            fresh_v = copy.deepcopy(state)
            try:
                vend = ("ok", _vend_trans(wz, op, fresh_v, kwargs))
            except Exception as exc:  # noqa: BLE001
                vend = ("err", type(exc).__name__, str(exc))
        fresh_c = copy.deepcopy(state)
        core_out = _run_core_trans(op, fresh_c, kwargs)
        assert vend == core_out, name
        assert fresh_v == fresh_c, name
    for name, settings, state, now in corpus.NEEDS_RUN_CASES:
        assert wz.needs_run(settings, state, now=now) == \
            core_wizard.needs_run(settings, state, now=now), name
    for name, state, settings in corpus.CONFIGURED_CASES:
        assert wz._configured(state, settings) == \
            core_wizard.configured(state, settings), name


def _vend_trans(wz, op, state, kwargs):
    if op == "status":
        return wz.status(state)
    if op == "next":
        return wz.next(state, kwargs.get("step"))
    if op == "back":
        return wz.back(state, kwargs.get("step"))
    if op == "skip":
        return wz.skip(state, kwargs.get("step"))
    if op == "finish":
        return wz.finish(state)
    if op == "later":
        return wz.later(state, kwargs.get("seconds"), now=NOW)
    if op == "reset":
        return wz.reset()
    raise AssertionError(op)


def test_live_tray_wizard_match_core() -> None:
    tray_wizard = _load_tray()
    for name, state in corpus.TRAY_HELPER_CASES:
        assert tray_wizard.is_done(state) == core_wizard.tray_is_done(state), \
            name


# ------------------------------------------------------- юниты (D-037)

def test_steps_vocabulary_shared() -> None:
    # общий словарь шагов (8 шагов онбординга; strategy пропускать нельзя)
    assert core_wizard.STEPS == ("transfer", "components", "vpn", "telegram",
                                 "profiles", "strategy", "verify", "autostart")
    assert "strategy" not in core_wizard.SKIPPABLE
    assert len(core_wizard.SKIPPABLE) == len(core_wizard.STEPS) - 1


def test_next_advances_and_marks_done() -> None:
    state = {}
    report = core_wizard.next(state, now=NOW)
    assert report["step"] == "components"
    assert report["done"] == ["transfer"]
    assert report["index"] == 1


def test_next_last_step_finishes() -> None:
    state = {"wizard": {"step": "autostart"}}
    report = core_wizard.next(state, now=NOW)
    assert report["step"] == "done"
    assert report["finished"] is True
    assert report["needed"] is False
    assert report["done_at"] == NOW  # шов Clock


def test_back_refuses_first_and_done() -> None:
    with pytest.raises(core_wizard.WizardError, match="первый шаг"):
        core_wizard.back({})
    with pytest.raises(core_wizard.WizardError, match="уже завершён"):
        core_wizard.back({"wizard": {"step": "done"}})


def test_skip_refuses_strategy() -> None:
    with pytest.raises(core_wizard.WizardError, match="пропустить нельзя"):
        core_wizard.skip({"wizard": {"step": "strategy"}}, now=NOW)
    # пропуск фиксируется и двигает дальше
    report = core_wizard.skip({"wizard": {"step": "telegram"}}, now=NOW)
    assert "telegram" in report["skipped"]
    assert report["step"] == "profiles"


def test_next_wrong_step_error() -> None:
    with pytest.raises(core_wizard.WizardError, match="а не"):
        core_wizard.next({"wizard": {"step": "vpn"}}, step="telegram",
                         now=NOW)


def test_later_clamps() -> None:
    # ниже минимума — 60с; выше максимума — год
    report = core_wizard.later({}, seconds=1, now=NOW)
    assert report["snooze_until"] == NOW + 60.0
    report = core_wizard.later({}, seconds=10 ** 9, now=NOW)
    assert report["snooze_until"] == NOW + core_wizard._MAX_SNOOZE


def test_finish_sets_done_at_from_now() -> None:
    report = core_wizard.finish({"wizard": {"step": "vpn"}}, now=NOW)
    assert report["step"] == "done"
    assert report["done_at"] == NOW
    assert report["snooze_until"] == 0.0


def test_needs_run_rules() -> None:
    # сон не истёк — не звать
    assert core_wizard.needs_run({}, {"wizard": {"step": "transfer",
                                                 "snooze_until": NOW + 1}},
                                 now=NOW) is False
    # настроенный профиль (profiles — в SETTINGS) — не звать
    assert core_wizard.needs_run({"profiles": [{"enabled": True}]},
                                 {"wizard": {"step": "transfer"}},
                                 now=NOW) is False
    # нет состояния — звать
    assert core_wizard.needs_run({}, {}, now=NOW) is True


def test_configured_rules() -> None:
    assert core_wizard.configured({}, {"profiles": [{"enabled": True}]}) is True
    assert core_wizard.configured({"vpn": {"state": "on"}}, {}) is True
    assert core_wizard.configured({"vpn": {"state": "off"}}, {}) is False
    assert core_wizard.configured({}, {}) is False


def test_tray_is_done() -> None:
    assert core_wizard.tray_is_done({"wizard": {"step": "done"}}) is True
    assert core_wizard.tray_is_done({"wizard": {"step": "vpn"}}) is False
    assert core_wizard.tray_is_done(None) is False
    assert core_wizard.tray_is_done("мусор") is False
