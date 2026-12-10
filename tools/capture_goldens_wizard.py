#!/usr/bin/env python3
"""Захват golden-конфигов wizard (фаза 4, подшаг 4H).

Паттерн 3C/4B/…/4G (``capture_goldens_presets.py``): входы — единый
источник ``tests/wizard_corpus.py``; захват — из вендоренных
``omavpn_core.wizard`` (канонический FSM) и ``bypass_tray.wizard``
(tray-хелперы); САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до записи.

FSM-операции мутируют состояние и ставят время: vendored вызывается с
замоканным ``time.time`` (``NOW``), core — с швом ``now=NOW``. Ошибочные
переходы сверяются по типу (``WizardError``) и тексту. Tray-хелперы:
vendored ``is_done``/``Wizard.current_step`` vs core ``tray_is_done``/
``tray_current_step``.
"""

from __future__ import annotations

import copy
import json
import sys
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import wizard_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import wizard as core_wizard  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "wizard_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

NOW = corpus.NOW
_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_omarchy():
    sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import wizard  # noqa: PLC0415
    except ImportError as exc:
        print(f"omavpn_core.wizard не импортируется: {exc}")
        return None
    return wizard


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    try:
        from bypass_tray import wizard  # noqa: PLC0415
    except ImportError as exc:
        print(f"bypass_tray.wizard не импортируется: {exc}")
        return None
    return wizard


def _run_error(fn) -> tuple:
    try:
        result = fn()
        return ("ok", result)
    except Exception as exc:  # noqa: BLE001
        return ("err", type(exc).__name__, str(exc))


def capture_omarchy(wz) -> dict:
    out: dict = {}

    out["normalise"] = []
    for index, (raw,) in enumerate(corpus.NORMALISE_CASES):
        vendored = wz._normalise(copy.deepcopy(raw) if isinstance(raw, dict)
                                 else raw)
        core_out = core_wizard.normalise(
            copy.deepcopy(raw) if isinstance(raw, dict) else raw)
        out["normalise"].append({"input": raw, "output": vendored})
        compare("omarchy", "normalise", str(index), vendored, core_out)

    out["transitions"] = []
    for name, op, state, kwargs in corpus.TRANSITION_CASES:
        with mock.patch.object(wz.time, "time", return_value=NOW):
            fresh_v = copy.deepcopy(state)
            # привязка итерационных переменных через default-аргументы (B023)
            vend = _run_error(lambda o=op, fv=fresh_v, kw=kwargs:
                              _trans(wz, o, fv, kw))
            mutated_v = fresh_v
        fresh_c = copy.deepcopy(state)
        core_out = _run_error(lambda o=op, fc=fresh_c, kw=kwargs:
                              _trans_core(core_wizard, o, fc, kw))
        out["transitions"].append({"name": name, "op": op, "state": state,
                                   "kwargs": kwargs, "output": vend,
                                   "mutated": mutated_v})
        compare("omarchy", f"transition:{op}", name, vend, core_out)
        compare("omarchy", f"transition-mutated:{op}", name, mutated_v,
                fresh_c)

    out["needs_run"] = []
    for name, settings, state, now in corpus.NEEDS_RUN_CASES:
        vendored = wz.needs_run(settings, state, now=now)
        out["needs_run"].append({"name": name, "settings": settings,
                                 "state": state, "output": vendored})
        compare("omarchy", "needs_run", name, vendored,
                core_wizard.needs_run(settings, state, now=now))

    out["configured"] = []
    for name, state, settings in corpus.CONFIGURED_CASES:
        vendored = wz._configured(state, settings)
        out["configured"].append({"name": name, "state": state,
                                  "settings": settings, "output": vendored})
        compare("omarchy", "configured", name, vendored,
                core_wizard.configured(state, settings))
    return out


def _trans(wz, op, state, kwargs):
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
    raise AssertionError(f"неизвестная операция: {op}")


def _trans_core(wiz, op, state, kwargs):
    if op == "status":
        return wiz.status(state)
    if op == "next":
        return wiz.next(state, kwargs.get("step"), now=NOW)
    if op == "back":
        return wiz.back(state, kwargs.get("step"))
    if op == "skip":
        return wiz.skip(state, kwargs.get("step"), now=NOW)
    if op == "finish":
        return wiz.finish(state, now=NOW)
    if op == "later":
        return wiz.later(state, kwargs.get("seconds"), now=NOW)
    if op == "reset":
        return wiz.reset()
    raise AssertionError(f"неизвестная операция: {op}")


def _vend_tray(w, op, kwargs):
    """Одна операция vendored-класса ``Wizard`` (мутирует ``w.data``)."""
    if op == "current_step":
        return w.current_step()
    if op == "can_back":
        return w.can_back()
    if op == "can_next":
        return w.can_next()
    if op == "advance":
        return w.advance(kwargs.get("result"))
    if op == "next":
        return w.next()
    if op == "back":
        return w.back()
    if op == "fail":
        return w.fail(kwargs.get("step"), kwargs.get("error", ""))
    if op == "clear_failure":
        return w.clear_failure()
    if op == "skip":
        return w.skip(kwargs.get("step"))
    if op == "set_result":
        return w.set_result(kwargs.get("step"), kwargs.get("payload"))
    if op == "note":
        return w.note(kwargs.get("step"), kwargs.get("text"))
    if op == "reset":
        return w.reset()
    if op == "to_state":
        return w.to_state()
    raise AssertionError(f"неизвестная tray-операция: {op}")


def _core_tray(data, op, kwargs, now):
    """Та же операция ядерными ``tray_*``-функциями (шов Clock ``now``)."""
    if op == "current_step":
        return core_wizard.tray_current_step(data)
    if op == "can_back":
        return core_wizard.tray_can_back(data)
    if op == "can_next":
        return core_wizard.tray_can_next(data)
    if op == "advance":
        return core_wizard.tray_advance(data, kwargs.get("result"), now=now)
    if op == "next":
        return core_wizard.tray_next(data, now=now)
    if op == "back":
        return core_wizard.tray_back(data)
    if op == "fail":
        return core_wizard.tray_fail(data, kwargs.get("step"),
                                     kwargs.get("error", ""))
    if op == "clear_failure":
        return core_wizard.tray_clear_failure(data)
    if op == "skip":
        return core_wizard.tray_skip(data, kwargs.get("step"), now=now)
    if op == "set_result":
        return core_wizard.tray_set_result(data, kwargs.get("step"),
                                           kwargs.get("payload"))
    if op == "note":
        return core_wizard.tray_note(data, kwargs.get("step"),
                                     kwargs.get("text"))
    if op == "reset":
        return core_wizard.tray_reset(data)
    if op == "to_state":
        return core_wizard.tray_to_state(data)
    raise AssertionError(f"неизвестная tray-операция: {op}")


def capture_tray(tray_wizard) -> dict:
    out: dict = {}
    out["tray_is_done"] = []
    for name, state in corpus.TRAY_HELPER_CASES:
        is_done = tray_wizard.is_done(state)
        out["tray_is_done"].append({"name": name, "state": state,
                                    "output": is_done})
        compare("tray", "tray_is_done", name, is_done,
                core_wizard.tray_is_done(state))

    out["tray_normalise"] = []
    for name, raw in corpus.TRAY_NORMALISE_CASES:
        vendored = tray_wizard.Wizard._normalise(
            copy.deepcopy(raw) if isinstance(raw, dict) else raw)
        out["tray_normalise"].append({"name": name, "input": raw,
                                      "output": vendored})
        compare("tray", "tray_normalise", name, vendored,
                core_wizard.tray_normalise(
                    copy.deepcopy(raw) if isinstance(raw, dict) else raw))

    out["tray_wizard"] = []
    for name, op, state, kwargs in corpus.TRAY_WIZARD_CASES:
        with mock.patch.object(tray_wizard.time, "time", return_value=NOW):
            fresh_v = copy.deepcopy(state)
            w = tray_wizard.Wizard.load(fresh_v)
            try:
                res_v = ("ok", _vend_tray(w, op, kwargs))
            except Exception as exc:  # noqa: BLE001
                res_v = ("err", type(exc).__name__, str(exc))
            data_v = copy.deepcopy(w.data)
        fresh_c = copy.deepcopy(state)
        data_c = core_wizard.tray_load(fresh_c)
        try:
            res_c = ("ok", _core_tray(data_c, op, kwargs, NOW))
        except Exception as exc:  # noqa: BLE001
            res_c = ("err", type(exc).__name__, str(exc))
        out["tray_wizard"].append({"name": name, "op": op, "state": state,
                                   "kwargs": kwargs, "output": res_v,
                                   "mutated": data_v})
        compare("tray", f"tray_op:{op}", name, res_v, res_c)
        compare("tray", f"tray_mutated:{op}", name, data_v, data_c)
    return out


def main() -> int:
    wz = load_omarchy()
    if wz is None:
        return 1
    golden: dict = {"omarchy": capture_omarchy(wz)}
    print("OK omarchy-сторона захвачена")

    tray_wizard = load_tray()
    if tray_wizard is None:
        print("tray wizard недоступен — захват прерван")
        return 1
    golden["tray"] = capture_tray(tray_wizard)
    print("OK tray-сторона захвачена")

    if _failures:
        print("САМОВЕРИФИКАЦИЯ ПРОВАЛИВА — golden НЕ записан:")
        for item in _failures:
            print("  ", item)
        return 1

    GOLDEN.parent.mkdir(parents=True, exist_ok=True)
    GOLDEN.write_text(json.dumps(golden, ensure_ascii=False, indent=1,
                                 sort_keys=True) + "\n", encoding="utf-8")
    total = sum(len(v) for v in golden["omarchy"].values()) \
        + sum(len(v) for v in golden["tray"].values())
    print(f"записано кейсов: {total} → {GOLDEN.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
