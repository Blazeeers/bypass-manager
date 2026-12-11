"""Мастер (Ф5): восемь шагов, запрет пропуска стратегии, признак «нужен»."""

from __future__ import annotations

import copy

import pytest
from omavpn_core import state as state_mod
from omavpn_core import wizard


def _state() -> dict:
    """Снапшот с «устаревшей» формой wizard — как из прошлой версии пакета."""
    snapshot = state_mod.initial_state()
    snapshot["wizard"] = {"needed": True, "step": "transfer", "done_at": 0}
    return snapshot


def _advance_to(snapshot: dict, step: str) -> dict:
    result = wizard.status(snapshot)
    while result["step"] != step:
        result = wizard.next(snapshot)
    return result


def test_status_on_fresh_profile():
    snapshot = _state()
    result = wizard.status(snapshot)

    assert result["ok"] is True
    assert result["step"] == "transfer"
    assert result["index"] == 0 and result["total"] == 8
    assert result["finished"] is False
    assert result["can_back"] is False and result["can_next"] is True
    assert result["needed"] is True
    assert result["done"] == [] and result["skipped"] == []
    # Недостающие ключи старой формы добавлены, шаг не сброшен.
    assert snapshot["wizard"]["step"] == "transfer"
    assert snapshot["wizard"]["done"] == []


def test_next_marks_step_done_and_moves_forward():
    snapshot = _state()
    result = wizard.next(snapshot)

    assert result["step"] == "components"
    assert result["done"] == ["transfer"]
    assert snapshot["wizard"]["step"] == "components"


def test_full_pass_finishes_wizard():
    snapshot = _state()
    for _ in range(8):
        result = wizard.next(snapshot)

    assert result["step"] == "done"
    assert result["finished"] is True
    assert result["needed"] is False
    assert result["done_at"] > 0
    assert result["can_next"] is False and result["can_back"] is False
    assert result["done"] == list(wizard.STEPS)
    # Повторный «Далее» на «Готово» ничего не ломает.
    assert wizard.next(snapshot)["step"] == "done"


def test_cannot_skip_strategy():
    snapshot = _state()
    _advance_to(snapshot, "strategy")
    before = copy.deepcopy(snapshot["wizard"])

    with pytest.raises(wizard.WizardError):
        wizard.skip(snapshot, "strategy")

    assert snapshot["wizard"] == before


def test_skip_allowed_step_advances_and_records_it():
    snapshot = _state()
    result = wizard.skip(snapshot, "transfer")

    assert result["step"] == "components"
    assert result["skipped"] == ["transfer"]
    assert "transfer" not in result["done"]


def test_skip_requires_current_step():
    snapshot = _state()
    with pytest.raises(wizard.WizardError):
        wizard.skip(snapshot, "vpn")
    assert snapshot["wizard"]["step"] == "transfer"


def test_back_moves_to_previous_step():
    snapshot = _state()
    wizard.next(snapshot)
    result = wizard.back(snapshot)
    assert result["step"] == "transfer"

    with pytest.raises(wizard.WizardError):
        wizard.back(snapshot)


def test_back_from_done_is_refused():
    snapshot = _state()
    wizard.finish(snapshot)
    with pytest.raises(wizard.WizardError):
        wizard.back(snapshot)


def test_finish_from_any_step():
    snapshot = _state()
    _advance_to(snapshot, "vpn")
    result = wizard.finish(snapshot)
    assert result["step"] == "done" and result["needed"] is False
    assert snapshot["wizard"]["done_at"] > 0


def test_reset_returns_blank_state():
    blank = wizard.reset()
    assert blank == {
        "needed": True,
        "step": "transfer",
        "done": [],
        "skipped": [],
        "done_at": 0,
        "snooze_until": 0,
    }
    assert blank is not wizard.reset()


def test_next_with_stale_step_is_refused():
    snapshot = _state()
    with pytest.raises(wizard.WizardError):
        wizard.next(snapshot, "vpn")
    assert snapshot["wizard"]["step"] == "transfer"


def test_needs_run_on_clean_profile():
    snapshot = _state()
    assert wizard.needs_run({}, snapshot) is True
    assert wizard.needs_run(None, {}) is True
    assert wizard.needs_run(config_defaults(), {"wizard": {}}) is True


def test_needs_run_false_after_finish_with_settings():
    snapshot = _state()
    wizard.finish(snapshot)
    assert wizard.needs_run({"desired_mode": "on"}, snapshot) is False
    # Пустые настройки — снова «нужен»: профиль чистый.
    assert wizard.needs_run({}, snapshot) is True


def test_later_snoozes_without_losing_progress():
    snapshot = _state()
    wizard.next(snapshot)
    result = wizard.later(snapshot, seconds=3600, now=1000.0)

    assert result["needed"] is True
    assert result["step"] == "components"
    assert result["snooze_until"] == 4600.0
    assert snapshot["wizard"]["snooze_until"] == 4600.0
    # Пока отсрочка активна, авто-показ выключен даже на пустом профиле.
    assert wizard.needs_run({}, snapshot, now=2000.0) is False
    assert wizard.needs_run({}, snapshot, now=5000.0) is True


def test_reset_and_finish_clear_snooze():
    snapshot = _state()
    wizard.later(snapshot, seconds=3600, now=1000.0)
    wizard.finish(snapshot)
    assert snapshot["wizard"]["snooze_until"] == 0

    snapshot = _state()
    wizard.later(snapshot, seconds=3600, now=1000.0)
    snapshot["wizard"] = wizard.reset()
    assert snapshot["wizard"]["snooze_until"] == 0


def test_needs_run_skips_configured_profile():
    snapshot = _state()
    # Включённый профиль маршрутов — настройка уже есть.
    settings = {"profiles": [{"id": "x", "enabled": True}]}
    assert wizard.needs_run(settings, snapshot) is False
    # Выключенные (засеянные) профили настройкой не считаются.
    settings = {"profiles": [{"id": "x", "enabled": False}]}
    assert wizard.needs_run(settings, snapshot) is True
    # Живой VPN-профиль в снапшоте — тоже признак настройки.
    snapshot["vpn"] = {"state": "on", "profile_name": "Авто"}
    assert wizard.needs_run({}, snapshot) is False


def test_unknown_step_in_next_is_refused():
    snapshot = _state()
    snapshot["wizard"]["step"] = "done"
    assert wizard.status(snapshot)["finished"] is True


def config_defaults() -> dict:
    from omavpn_core import config

    return config.default_settings()


# ---- делегирование ядру FSM (5G.2/D-058): дрейф и идентичность -------------

def _core_wizard():
    from bypass_manager.core.domain import wizard as core_wizard
    return core_wizard


def test_wizard_constants_match_core():
    # литералы приложения — побайтовые копии ядерных (DRIFT-пин)
    core = _core_wizard()
    assert wizard.STEPS == core.STEPS
    assert wizard.SKIPPABLE == core.SKIPPABLE
    assert wizard.SNOOZE_SECONDS == core.SNOOZE_SECONDS


def test_wizard_error_is_core_class():
    # идентичность класса: ``except`` в api.py ловит тот же класс, что
    # поднимает ядро (PEP 562 __getattr__ в модуле-обёртке)
    core = _core_wizard()
    assert wizard.WizardError is core.WizardError
    snapshot = _state()
    _advance_to(snapshot, "strategy")
    with pytest.raises(wizard.WizardError):
        wizard.skip(snapshot)  # стратегию пропустить нельзя


def test_delegation_wiring_matches_core():
    # проводка: прикладные функции равны ядерным атомам на том же входе
    core = _core_wizard()
    assert wizard.blank() == core.blank()
    assert wizard.status(_state()) == core.status(_state())
    assert wizard.next(_state()) == core.next(_state())
    assert wizard.reset() == core.reset()
